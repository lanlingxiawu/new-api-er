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
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestClaudeResponsesStreamFailureIncludesUsageOnlyWhenBilled(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = oldTimeout })

	t.Run("failure_after_output_sets_response_usage_when_enabled", func(t *testing.T) {
		prev := operation_setting.GetStreamUsageSetting()
		operation_setting.ReplaceStreamUsageSetting(operation_setting.StreamUsageSetting{Enabled: true})
		t.Cleanup(func() { operation_setting.ReplaceStreamUsageSetting(prev) })

		body := strings.Join([]string{
			`data: {"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4","content":[],"usage":{"input_tokens":150,"cache_read_input_tokens":90,"output_tokens":1}}}`,
			`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":"hello world"}}`,
			`data: {"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`,
			``,
		}, "\n\n")
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		info := &relaycommon.RelayInfo{
			RelayFormat: types.RelayFormatOpenAIResponses,
			IsStream:    true,
			DisablePing: true,
			ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "claude-sonnet-4"},
		}
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(body)),
		}

		usage, apiErr := ClaudeResponsesStreamHandler(c, resp, info)
		require.Nil(t, apiErr)
		require.NotNil(t, usage)
		// Returned usage keeps Anthropic semantics (input_tokens excludes cache_read_input_tokens).
		assert.Equal(t, 150, usage.PromptTokens)
		assert.Equal(t, 90, usage.PromptTokensDetails.CachedTokens)
		assert.Greater(t, usage.CompletionTokens, 0)

		var failedPayload gjson.Result
		for _, frame := range strings.Split(rec.Body.String(), "\n\n") {
			event, data := relaycommon.StreamFramePayload([]byte(frame))
			if event == "response.failed" {
				failedPayload = gjson.ParseBytes(data)
			}
		}
		require.True(t, failedPayload.Exists(), "expected event: response.failed")
		// Downstream OpenAI Responses usage merges input + cache_read into input_tokens
		// and reflects the completed fallback completion count.
		assert.Equal(t, int64(240), failedPayload.Get("response.usage.input_tokens").Int())
		assert.Equal(t, int64(usage.CompletionTokens), failedPayload.Get("response.usage.output_tokens").Int())
		assert.Greater(t, usage.CompletionTokens, 1)
	})

	t.Run("failure_after_output_matches_main_when_disabled", func(t *testing.T) {
		prev := operation_setting.GetStreamUsageSetting()
		operation_setting.ReplaceStreamUsageSetting(operation_setting.StreamUsageSetting{Enabled: false})
		t.Cleanup(func() { operation_setting.ReplaceStreamUsageSetting(prev) })

		body := strings.Join([]string{
			`data: {"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4","content":[],"usage":{"input_tokens":150,"cache_read_input_tokens":90,"output_tokens":1}}}`,
			`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":"hello world"}}`,
			`data: {"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`,
			``,
		}, "\n\n")
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		info := &relaycommon.RelayInfo{
			RelayFormat: types.RelayFormatOpenAIResponses,
			IsStream:    true,
			DisablePing: true,
			ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "claude-sonnet-4"},
		}
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(body)),
		}

		usage, apiErr := ClaudeResponsesStreamHandler(c, resp, info)
		require.Nil(t, apiErr)
		require.NotNil(t, usage)
		assert.Equal(t, 150, usage.PromptTokens)
		assert.Equal(t, 90, usage.PromptTokensDetails.CachedTokens)
		assert.Greater(t, usage.CompletionTokens, 1)

		var failedPayload gjson.Result
		for _, frame := range strings.Split(rec.Body.String(), "\n\n") {
			event, data := relaycommon.StreamFramePayload([]byte(frame))
			if event == "response.failed" {
				failedPayload = gjson.ParseBytes(data)
			}
		}
		require.True(t, failedPayload.Exists(), "expected event: response.failed")
		// With the switch disabled, handler does not override relaykit's upstream/main state usage:
		// output_tokens stays at message_start's 1 instead of completeClaudeStreamUsage's fallback count.
		assert.Equal(t, int64(240), failedPayload.Get("response.usage.input_tokens").Int())
		assert.Equal(t, int64(1), failedPayload.Get("response.usage.output_tokens").Int())
	})

	t.Run("failure_before_output_omits_positive_usage_when_enabled", func(t *testing.T) {
		prev := operation_setting.GetStreamUsageSetting()
		operation_setting.ReplaceStreamUsageSetting(operation_setting.StreamUsageSetting{Enabled: true})
		t.Cleanup(func() { operation_setting.ReplaceStreamUsageSetting(prev) })

		body := strings.Join([]string{
			`data: {"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4","content":[],"usage":{"input_tokens":150,"output_tokens":0}}}`,
			`data: {"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`,
			``,
		}, "\n\n")
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		info := &relaycommon.RelayInfo{
			RelayFormat: types.RelayFormatOpenAIResponses,
			IsStream:    true,
			DisablePing: true,
			ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "claude-sonnet-4"},
		}
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(body)),
		}

		usage, apiErr := ClaudeResponsesStreamHandler(c, resp, info)
		require.NotNil(t, apiErr)
		require.Nil(t, usage)

		var failedPayload gjson.Result
		for _, frame := range strings.Split(rec.Body.String(), "\n\n") {
			event, data := relaycommon.StreamFramePayload([]byte(frame))
			if event == "response.failed" {
				failedPayload = gjson.ParseBytes(data)
			}
		}
		require.True(t, failedPayload.Exists(), "expected event: response.failed")
		assert.Equal(t, gjson.Null, failedPayload.Get("response.usage").Type)
		assert.Zero(t, failedPayload.Get("response.usage.total_tokens").Int())
	})
}
