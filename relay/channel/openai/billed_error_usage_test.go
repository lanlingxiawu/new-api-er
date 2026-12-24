package openai

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func parseSSEFrames(body string) []struct {
	event string
	data  string
} {
	var out []struct {
		event string
		data  string
	}
	for _, raw := range strings.Split(body, "\n\n") {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		ev, data := relaycommon.StreamFramePayload([]byte(raw + "\n\n"))
		out = append(out, struct {
			event string
			data  string
		}{event: ev, data: string(data)})
	}
	return out
}

func TestBilledErrorUsageOpenAIChatMatrix(t *testing.T) {
	gin.SetMode(gin.TestMode)

	runChatError := func(t *testing.T, enabled bool, includeUsage bool, streamBody string, hideUpstream bool) (*relaycommon.RelayInfo, string, int, int) {
		t.Helper()
		withStreamUsageSetting(t, operation_setting.StreamUsageSetting{
			Enabled: enabled,
		})
		if hideUpstream {
			prevDisplay := operation_setting.GetRelayErrorDisplaySetting()
			operation_setting.ReplaceRelayErrorDisplaySetting(operation_setting.RelayErrorDisplaySetting{
				Enabled:            true,
				HideUpstreamErrors: true,
				DefaultMessage:     "masked_service_unavailable",
			})
			t.Cleanup(func() { operation_setting.ReplaceRelayErrorDisplaySetting(prevDisplay) })
		}
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		info := &relaycommon.RelayInfo{
			IsStream:           true,
			DisablePing:        true,
			ShouldIncludeUsage: includeUsage,
			RelayFormat:        types.RelayFormatOpenAI,
			OriginModelName:    "gpt-4o",
			ChannelMeta:        &relaycommon.ChannelMeta{ChannelType: constant.ChannelTypeOpenAI, UpstreamModelName: "gpt-4o"},
		}
		info.SetEstimatePromptTokens(250)
		service.BeginStreamAttempt(c, info)
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(streamBody)),
		}
		info.StreamSession.ObserveTransport(resp, nil)
		info.StreamDiagnostic.Observe(resp)
		info.StreamSession.ObserveHTTP(resp)

		rawUsage, _ := OaiStreamHandler(c, info, resp)
		settled := service.FinalizeStreamUsage(c, info, rawUsage)
		return info, rec.Body.String(), settled.PromptTokens, settled.CompletionTokens
	}

	deliveredThenError := "" +
		`data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"gpt-4o","choices":[{"index":0,"delta":{"role":"assistant","content":"partial answer"}}]}` + "\n\n" +
		`event: error` + "\n" +
		`data: {"error":{"type":"server_error","message":"secret_upstream_boom"}}` + "\n\n"

	refundNoDeliveryError := "" +
		`event: error` + "\n" +
		`data: {"error":{"type":"server_error","message":"failed before output"}}` + "\n\n"

	t.Run("off_keeps_legacy_behavior", func(t *testing.T) {
		info, body, pt, ct := runChatError(t, false, true, deliveredThenError, false)
		require.True(t, info.StreamResult.Failed)
		require.Greater(t, pt+ct, 0)
		assert.NotContains(t, body, `"usage"`)
		assert.NotContains(t, body, "[DONE]")
	})

	t.Run("enabled_respects_include_usage_false", func(t *testing.T) {
		info, body, pt, ct := runChatError(t, true, false, deliveredThenError, false)
		require.True(t, info.StreamResult.Failed)
		require.Greater(t, pt+ct, 0)
		assert.NotContains(t, body, `"usage"`, "must not emit empty-choices usage chunk when client opted out of include_usage")
	})

	t.Run("enabled_emits_standard_usage_chunk_before_error_no_done", func(t *testing.T) {
		info, body, pt, ct := runChatError(t, true, true, deliveredThenError, false)
		require.True(t, info.StreamResult.Failed)
		require.Equal(t, 250, pt)
		require.Positive(t, ct)
		assert.NotContains(t, body, "[DONE]")

		frames := parseSSEFrames(body)
		require.GreaterOrEqual(t, len(frames), 3)
		usageFrame := frames[len(frames)-2]
		errFrame := frames[len(frames)-1]
		assert.Equal(t, "", usageFrame.event)
		assert.Equal(t, int64(pt), gjson.Get(usageFrame.data, "usage.prompt_tokens").Int())
		assert.Equal(t, int64(ct), gjson.Get(usageFrame.data, "usage.completion_tokens").Int())
		assert.Equal(t, int64(pt+ct), gjson.Get(usageFrame.data, "usage.total_tokens").Int())
		assert.True(t, gjson.Get(usageFrame.data, "choices").IsArray())
		assert.Empty(t, gjson.Get(usageFrame.data, "choices").Array())
		assert.Equal(t, "error", errFrame.event)
	})

	t.Run("enabled_respects_admin_error_masking", func(t *testing.T) {
		info, body, pt, ct := runChatError(t, true, true, deliveredThenError, true)
		require.True(t, info.StreamResult.Failed)
		assert.NotContains(t, body, "secret_upstream_boom", "admin error masking must never leak upstream message")
		assert.Contains(t, body, "masked_service_unavailable")

		frames := parseSSEFrames(body)
		require.GreaterOrEqual(t, len(frames), 3)
		usageFrame := frames[len(frames)-2]
		last := frames[len(frames)-1]
		assert.Equal(t, int64(pt), gjson.Get(usageFrame.data, "usage.prompt_tokens").Int())
		assert.Equal(t, int64(ct), gjson.Get(usageFrame.data, "usage.completion_tokens").Int())
		assert.Equal(t, "error", last.event)
	})

	t.Run("refunded_stream_never_emits_usage", func(t *testing.T) {
		info, body, pt, ct := runChatError(t, true, true, refundNoDeliveryError, false)
		require.Equal(t, "none", info.StreamResult.UsageSource)
		require.Zero(t, pt+ct)
		assert.NotContains(t, body, `"usage"`)
	})
}

func TestBilledErrorUsageOpenAIResponsesProtocolChunkEmitsResponseFailedWithUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	withStreamUsageSetting(t, operation_setting.StreamUsageSetting{
		Enabled: true,
	})

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	info := &relaycommon.RelayInfo{
		IsStream:        true,
		DisablePing:     true,
		RelayFormat:     types.RelayFormatOpenAIResponses,
		OriginModelName: "gpt-5",
		ChannelMeta:     &relaycommon.ChannelMeta{ChannelType: constant.ChannelTypeOpenAI, UpstreamModelName: "gpt-5"},
	}
	info.SetEstimatePromptTokens(400)
	service.BeginStreamAttempt(c, info)

	// Delivered partial text, then upstream broke abruptly (EOF without response.completed).
	streamBody := "" +
		forkLateUsageCreated +
		`data: {"type":"response.output_text.delta","delta":"partial responses text"}` + "\n\n"
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(streamBody)),
	}
	info.StreamSession.ObserveTransport(resp, nil)
	info.StreamDiagnostic.Observe(resp)
	info.StreamSession.ObserveHTTP(resp)

	rawUsage, _ := OaiResponsesStreamHandler(c, info, resp)
	settled := service.FinalizeStreamUsage(c, info, rawUsage)
	require.True(t, info.StreamResult.Failed)
	require.Equal(t, 400, settled.PromptTokens)
	require.Positive(t, settled.CompletionTokens)

	frames := parseSSEFrames(rec.Body.String())
	last := frames[len(frames)-1]
	assert.Equal(t, "response.failed", last.event)
	assert.Equal(t, "response.failed", gjson.Get(last.data, "type").String())
	assert.Equal(t, "failed", gjson.Get(last.data, "response.status").String())
	assert.Equal(t, int64(settled.PromptTokens), gjson.Get(last.data, "response.usage.input_tokens").Int())
	assert.Equal(t, int64(settled.CompletionTokens), gjson.Get(last.data, "response.usage.output_tokens").Int())
	assert.Equal(t, int64(settled.TotalTokens), gjson.Get(last.data, "response.usage.total_tokens").Int())
	assert.NotContains(t, rec.Body.String(), "response.completed")
}
