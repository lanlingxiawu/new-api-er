package claude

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

func runStrictClaudeErrorCase(t *testing.T, enabled bool, streamBody string) (*relaycommon.RelayInfo, string, int, int) {
	t.Helper()
	prev := operation_setting.GetStreamUsageSetting()
	t.Cleanup(func() { operation_setting.ReplaceStreamUsageSetting(prev) })
	operation_setting.ReplaceStreamUsageSetting(operation_setting.StreamUsageSetting{
		Enabled: enabled,
	})

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	info := &relaycommon.RelayInfo{
		IsStream:        true,
		DisablePing:     true,
		RelayFormat:     types.RelayFormatClaude,
		OriginModelName: "claude-sonnet-4-6",
		ChannelMeta:     &relaycommon.ChannelMeta{ChannelType: constant.ChannelTypeAnthropic, UpstreamModelName: "claude-sonnet-4-6"},
	}
	info.SetEstimatePromptTokens(300)
	service.BeginStreamAttempt(c, info)
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(streamBody)),
	}
	info.StreamSession.ObserveTransport(resp, nil)
	info.StreamDiagnostic.Observe(resp)
	info.StreamSession.ObserveHTTP(resp)

	usage, apiErr := strictClaudeStream(c, resp, info)
	require.Nil(t, apiErr)
	require.NotNil(t, usage)
	return info, rec.Body.String(), usage.PromptTokens, usage.CompletionTokens
}

func TestStrictClaudeBilledErrorUsageModes(t *testing.T) {
	gin.SetMode(gin.TestMode)

	// Block closed cleanly before error -> message_delta prefix is protocol-valid.
	closedBlockThenError := "" +
		"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-sonnet-4-6\",\"content\":[],\"usage\":{\"input_tokens\":600,\"cache_read_input_tokens\":400,\"output_tokens\":1}}}\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hello world\"}}\n\n" +
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
		"event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"upstream overloaded\"}}\n\n"

	// Block STILL OPEN when error arrives -> protocol_chunk MUST NOT emit message_delta; must degrade to error_field.
	openBlockThenError := "" +
		"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m2\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-sonnet-4-6\",\"content\":[],\"usage\":{\"input_tokens\":600,\"output_tokens\":1}}}\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"still open block\"}}\n\n" +
		"event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"upstream overloaded\"}}\n\n"

	// Error before any effective delivery -> refunded (UsageSource == "none"), must NEVER emit usage.
	refundThenError := "" +
		"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m3\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-sonnet-4-6\",\"content\":[],\"usage\":{\"input_tokens\":600,\"output_tokens\":0}}}\n\n" +
		"event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"early error\"}}\n\n"

	t.Run("disabled_keeps_legacy_behavior", func(t *testing.T) {
		info, body, pt, ct := runStrictClaudeErrorCase(t, false, closedBlockThenError)
		require.True(t, info.StreamResult.Failed)
		require.Equal(t, 600, pt)
		require.Positive(t, ct)
		assert.NotContains(t, body, "event: message_delta")
	})

	t.Run("enabled_with_closed_block_emits_message_delta_before_error", func(t *testing.T) {
		info, body, pt, ct := runStrictClaudeErrorCase(t, true, closedBlockThenError)
		require.True(t, info.StreamResult.Failed)
		require.Equal(t, 600, pt)
		require.Positive(t, ct)
		assert.NotContains(t, body, "event: message_stop")

		events := claudeEventTypesFromBody(body)
		require.GreaterOrEqual(t, len(events), 2)
		assert.Equal(t, "message_delta", events[len(events)-2])
		assert.Equal(t, "error", events[len(events)-1])

		frames := strings.Split(strings.TrimSpace(body), "\n\n")
		_, deltaData := relaycommon.StreamFramePayload([]byte(frames[len(frames)-2] + "\n\n"))
		assert.False(t, gjson.GetBytes(deltaData, "delta.stop_reason").Exists(), "must not fabricate stop_reason")
		assert.Equal(t, int64(600), gjson.GetBytes(deltaData, "usage.input_tokens").Int())
		assert.Equal(t, int64(ct), gjson.GetBytes(deltaData, "usage.output_tokens").Int())
		assert.Equal(t, int64(400), gjson.GetBytes(deltaData, "usage.cache_read_input_tokens").Int())
	})

	t.Run("enabled_with_open_block_emits_pure_standard_error_without_custom_fields", func(t *testing.T) {
		info, body, _, _ := runStrictClaudeErrorCase(t, true, openBlockThenError)
		require.True(t, info.StreamResult.Failed)
		assert.NotContains(t, body, "event: message_delta", "must not emit message_delta while content block is open")

		frames := strings.Split(strings.TrimSpace(body), "\n\n")
		ev, errData := relaycommon.StreamFramePayload([]byte(frames[len(frames)-1] + "\n\n"))
		assert.Equal(t, "error", ev)
		assert.False(t, gjson.GetBytes(errData, "usage").Exists(), "must not inject non-standard usage field on Anthropic event: error")
		assert.False(t, gjson.GetBytes(errData, "usage_source").Exists(), "must not inject non-standard usage_source field on Anthropic event: error")
	})

	t.Run("refunded_stream_never_emits_usage", func(t *testing.T) {
		info, body, pt, ct := runStrictClaudeErrorCase(t, true, refundThenError)
		require.Equal(t, "none", info.StreamResult.UsageSource)
		require.Zero(t, pt+ct)
		assert.NotContains(t, body, "event: message_delta")
		frames := strings.Split(strings.TrimSpace(body), "\n\n")
		_, errData := relaycommon.StreamFramePayload([]byte(frames[len(frames)-1] + "\n\n"))
		assert.False(t, gjson.GetBytes(errData, "usage").Exists())
	})
}
