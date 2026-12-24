package gemini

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

func TestGeminiResponsesStreamFailureIncludesUsageOnResponseFailed(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = oldTimeout })

	for _, enabled := range []bool{true, false} {
		name := "managed_upstream_error_enabled"
		if !enabled {
			name = "managed_upstream_error_disabled"
		}
		t.Run(name, func(t *testing.T) {
			prev := operation_setting.GetStreamUsageSetting()
			operation_setting.ReplaceStreamUsageSetting(operation_setting.StreamUsageSetting{Enabled: enabled})
			t.Cleanup(func() { operation_setting.ReplaceStreamUsageSetting(prev) })

			body := strings.Join([]string{
				`data: {"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"hello gemini"}]}}],"usageMetadata":{"promptTokenCount":90,"candidatesTokenCount":14,"totalTokenCount":104}}`,
				`data: {"error":{"code":500,"message":"internal upstream error","status":"INTERNAL"}}`,
				``,
			}, "\n\n")

			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			info := &relaycommon.RelayInfo{
				RelayFormat:             types.RelayFormatOpenAIResponses,
				FinalRequestRelayFormat: types.RelayFormatGemini,
				OriginModelName:         "gemini-2.5-flash",
				IsStream:                true,
				DisablePing:             true,
				ChannelMeta:             &relaycommon.ChannelMeta{ChannelType: constant.ChannelTypeGemini, UpstreamModelName: "gemini-2.5-flash"},
			}
			service.BeginStreamAttempt(c, info)
			resp := &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader(body)),
			}
			info.StreamSession.ObserveTransport(resp, nil)
			info.StreamDiagnostic.Observe(resp)
			info.StreamSession.ObserveHTTP(resp)

			usage, apiErr := GeminiResponsesStreamHandler(c, info, resp)
			require.Nil(t, apiErr)
			usage = service.FinalizeStreamUsage(c, info, usage)
			require.NotNil(t, usage)
			assert.Equal(t, 90, usage.PromptTokens)
			assert.Equal(t, 14, usage.CompletionTokens)

			var failedPayload gjson.Result
			var errorOnlyEvents, failedEvents, errorEvents int
			for _, frame := range strings.Split(rec.Body.String(), "\n\n") {
				event, data := relaycommon.StreamFramePayload([]byte(frame))
				if len(data) == 0 {
					continue
				}
				switch event {
				case "error":
					errorOnlyEvents++
				case "response.failed":
					failedEvents++
					failedPayload = gjson.ParseBytes(data)
				}
				if relaycommon.IsStreamErrorEvent(event, data) {
					errorEvents++
				}
			}
			assert.Equal(t, 1, errorOnlyEvents)
			assert.Equal(t, 1, failedEvents)
			assert.Equal(t, 2, errorEvents)
			require.True(t, failedPayload.Exists(), "expected event: response.failed")
			if enabled {
				require.True(t, failedPayload.Exists(), "expected event: response.failed when enabled")
				assert.Equal(t, int64(90), failedPayload.Get("response.usage.input_tokens").Int())
				assert.Equal(t, int64(14), failedPayload.Get("response.usage.output_tokens").Int())
			} else {
				assert.False(t, failedPayload.Get("response.usage").Exists())
			}
		})
	}

	for _, enabled := range []bool{true, false} {
		name := "unmanaged_malformed_json_enabled"
		if !enabled {
			name = "unmanaged_malformed_json_disabled"
		}
		t.Run(name, func(t *testing.T) {
			prev := operation_setting.GetStreamUsageSetting()
			operation_setting.ReplaceStreamUsageSetting(operation_setting.StreamUsageSetting{Enabled: enabled})
			t.Cleanup(func() { operation_setting.ReplaceStreamUsageSetting(prev) })

			// Chunk carries text without usageMetadata so relaykit state has nil usage,
			// while geminiStreamHandler falls back to estimated prompt/completion tokens.
			body := strings.Join([]string{
				`data: {"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"hello gemini"}]}}]}`,
				`data: {not-valid-json`,
				``,
			}, "\n\n")

			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			info := &relaycommon.RelayInfo{
				RelayFormat: types.RelayFormatOpenAIResponses,
				IsStream:    true,
				DisablePing: true,
				ChannelMeta: &relaycommon.ChannelMeta{ChannelType: constant.ChannelTypeGemini, UpstreamModelName: "gemini-2.5-flash"},
			}
			info.SetEstimatePromptTokens(90)
			resp := &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader(body)),
			}

			usage, apiErr := GeminiResponsesStreamHandler(c, info, resp)
			require.Nil(t, apiErr)
			require.NotNil(t, usage)
			assert.Equal(t, 90, usage.PromptTokens)
			assert.Greater(t, usage.CompletionTokens, 0)

			var failedPayload gjson.Result
			for _, frame := range strings.Split(rec.Body.String(), "\n\n") {
				event, data := relaycommon.StreamFramePayload([]byte(frame))
				if event == "response.failed" {
					failedPayload = gjson.ParseBytes(data)
				}
			}
			require.True(t, failedPayload.Exists(), "expected event: response.failed")
			if enabled {
				assert.Equal(t, int64(90), failedPayload.Get("response.usage.input_tokens").Int())
				assert.Equal(t, int64(usage.CompletionTokens), failedPayload.Get("response.usage.output_tokens").Int())
			} else {
				// Switch disabled keeps exact upstream/main FailResponsesStream output without overriding state:
				// output_tokens stays 0 instead of geminiStreamHandler's fallback completion count.
				assert.Equal(t, int64(90), failedPayload.Get("response.usage.input_tokens").Int())
				assert.Zero(t, failedPayload.Get("response.usage.output_tokens").Int())
			}
		})
	}
}
