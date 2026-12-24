package openai

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestInitChannelMetaStreamOptionsWhitelistedOpenAICompatibleChannels(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name        string
		channelType int
		want        bool
	}{
		{"custom", constant.ChannelTypeCustom, true},
		{"mistral", constant.ChannelTypeMistral, true},
		{"xinference", constant.ChannelTypeXinference, true},
		{"third_party_sd2", constant.ChannelTypeThirdPartySD2, true},
		{"newapi", constant.ChannelTypeNewAPI, true},
		{"openrouter_uses_usage_field", constant.ChannelTypeOpenRouter, false},
		{"cohere_unsupported", constant.ChannelTypeCohere, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			common.SetContextKey(c, constant.ContextKeyChannelType, tc.channelType)
			info := &relaycommon.RelayInfo{IsStream: true, RelayFormat: types.RelayFormatOpenAI}
			info.InitChannelMeta(c)
			assert.Equal(t, tc.want, info.SupportStreamOptions)
		})
	}
}

func TestApplyUsagePostProcessingProxyCacheAliases(t *testing.T) {
	for _, tc := range []struct {
		name        string
		channelType int
		body        string
		wantCached  int
	}{
		{"newapi_deepseek_alias", constant.ChannelTypeNewAPI, `{"usage":{"prompt_tokens":1000,"prompt_cache_hit_tokens":720}}`, 720},
		{"sub2api_root_cached_tokens", constant.ChannelTypeSub2API, `{"usage":{"prompt_tokens":1000,"cached_tokens":410}}`, 410},
		{"custom_deepseek_alias", constant.ChannelTypeCustom, `{"usage":{"prompt_tokens":1000,"prompt_cache_hit_tokens":530}}`, 530},
		{"openai_deepseek_alias", constant.ChannelTypeOpenAI, `{"usage":{"prompt_tokens":1000,"prompt_cache_hit_tokens":280}}`, 280},
		{"standard_cached_tokens_takes_precedence", constant.ChannelTypeNewAPI, `{"usage":{"prompt_tokens":1000,"prompt_tokens_details":{"cached_tokens":150},"prompt_cache_hit_tokens":900}}`, 150},
		{"explicit_zero_beats_input_details_openai", constant.ChannelTypeOpenAI, `{"usage":{"prompt_tokens_details":{"cached_tokens":0},"input_tokens_details":{"cached_tokens":100}}}`, 0},
		{"explicit_zero_beats_input_details_newapi", constant.ChannelTypeNewAPI, `{"usage":{"prompt_tokens_details":{"cached_tokens":0},"input_tokens_details":{"cached_tokens":100}}}`, 0},
		{"explicit_zero_beats_cache_hit_openai", constant.ChannelTypeOpenAI, `{"usage":{"prompt_tokens_details":{"cached_tokens":0},"prompt_cache_hit_tokens":280}}`, 0},
		{"explicit_zero_beats_top_level_custom", constant.ChannelTypeCustom, `{"usage":{"prompt_tokens_details":{"cached_tokens":0},"cached_tokens":410}}`, 0},
		{"explicit_zero_beats_llama_openai", constant.ChannelTypeOpenAI, `{"usage":{"prompt_tokens_details":{"cached_tokens":0}},"timings":{"cache_n":50}}`, 0},
		{"missing_standard_uses_input_details_openai", constant.ChannelTypeOpenAI, `{"usage":{"input_tokens_details":{"cached_tokens":100}}}`, 100},
		{"missing_standard_uses_input_details_vllm", constant.ChannelTypeVLLM, `{"usage":{"input_tokens_details":{"cached_tokens":100}}}`, 100},
		{"missing_standard_llama_beats_input_details", constant.ChannelTypeOpenAI, `{"usage":{"input_tokens_details":{"cached_tokens":100}},"timings":{"cache_n":7}}`, 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{ChannelType: tc.channelType}}
			var resp struct {
				Usage dto.Usage `json:"usage"`
			}
			require.NoError(t, common.Unmarshal([]byte(tc.body), &resp))
			applyUsagePostProcessing(info, &resp.Usage, []byte(tc.body))
			assert.Equal(t, tc.wantCached, resp.Usage.PromptTokensDetails.CachedTokens)
		})
	}
}

func TestOaiChatToResponsesStreamHandlerFailureIncludesUsageOnlyWhenBilled(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = oldTimeout })

	t.Run("failure_after_output_sets_response_usage_when_enabled", func(t *testing.T) {
		prev := operation_setting.GetStreamUsageSetting()
		operation_setting.ReplaceStreamUsageSetting(operation_setting.StreamUsageSetting{Enabled: true})
		t.Cleanup(func() { operation_setting.ReplaceStreamUsageSetting(prev) })

		body := strings.Join([]string{
			`data: {"id":"chatcmpl_1","object":"chat.completion.chunk","created":1710000000,"model":"gpt-test","choices":[{"index":0,"delta":{"role":"assistant","content":"hello world"},"finish_reason":null}]}`,
			`data: {"error":{"type":"server_error","message":"upstream dropped"}}`,
			``,
		}, "\n\n")
		c, rec, resp, info := newResponsesChatTestContext(t, body, true)
		info.RelayFormat = types.RelayFormatOpenAIResponses
		info.SetEstimatePromptTokens(120)

		usage, apiErr := OaiChatToResponsesStreamHandler(c, info, resp)
		require.Nil(t, apiErr)
		require.NotNil(t, usage)
		require.Greater(t, usage.TotalTokens, 0)

		var failedPayload gjson.Result
		for _, frame := range strings.Split(rec.Body.String(), "\n\n") {
			event, data := relaycommon.StreamFramePayload([]byte(frame))
			if event == "response.failed" {
				failedPayload = gjson.ParseBytes(data)
			}
		}
		require.True(t, failedPayload.Exists(), "expected event: response.failed")
		assert.Equal(t, int64(120), failedPayload.Get("response.usage.input_tokens").Int())
		assert.Greater(t, failedPayload.Get("response.usage.output_tokens").Int(), int64(0))
	})

	t.Run("failure_after_output_omits_usage_when_disabled", func(t *testing.T) {
		prev := operation_setting.GetStreamUsageSetting()
		operation_setting.ReplaceStreamUsageSetting(operation_setting.StreamUsageSetting{Enabled: false})
		t.Cleanup(func() { operation_setting.ReplaceStreamUsageSetting(prev) })

		body := strings.Join([]string{
			`data: {"id":"chatcmpl_1","object":"chat.completion.chunk","created":1710000000,"model":"gpt-test","choices":[{"index":0,"delta":{"role":"assistant","content":"hello world"},"finish_reason":null}]}`,
			`data: {"error":{"type":"server_error","message":"upstream dropped"}}`,
			``,
		}, "\n\n")
		c, rec, resp, info := newResponsesChatTestContext(t, body, true)
		info.RelayFormat = types.RelayFormatOpenAIResponses
		info.SetEstimatePromptTokens(120)

		usage, apiErr := OaiChatToResponsesStreamHandler(c, info, resp)
		require.Nil(t, apiErr)
		require.NotNil(t, usage)
		for _, frame := range strings.Split(rec.Body.String(), "\n\n") {
			event, data := relaycommon.StreamFramePayload([]byte(frame))
			if event == "response.failed" {
				assert.Zero(t, gjson.ParseBytes(data).Get("response.usage.total_tokens").Int())
			}
		}
	})

	t.Run("failure_before_output_omits_positive_usage", func(t *testing.T) {
		body := strings.Join([]string{
			`data: {"id":"chatcmpl_1","object":"chat.completion.chunk","created":1710000000,"model":"gpt-test","choices":[{"index":0,"delta":{"role":"assistant"},"finish_reason":null}]}`,
			`data: {"error":{"type":"server_error","message":"upstream failed early"}}`,
			``,
		}, "\n\n")
		c, rec, resp, info := newResponsesChatTestContext(t, body, true)
		info.RelayFormat = types.RelayFormatOpenAIResponses
		info.SetEstimatePromptTokens(120)

		usage, apiErr := OaiChatToResponsesStreamHandler(c, info, resp)
		require.NotNil(t, apiErr)
		require.Nil(t, usage)

		for _, frame := range strings.Split(rec.Body.String(), "\n\n") {
			event, data := relaycommon.StreamFramePayload([]byte(frame))
			if event == "response.failed" {
				parsed := gjson.ParseBytes(data)
				assert.Zero(t, parsed.Get("response.usage.total_tokens").Int())
			}
		}
	})
}

func TestOaiResponsesToChatStreamHandlerFailureEmitsProtocolSSE(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = oldTimeout })

	body := strings.Join([]string{
		`data: {"type":"response.output_text.delta","delta":"partial answer"}`,
		`data: {"type":"response.failed","response":{"id":"resp_fail","status":"failed","error":{"code":"server_error","message":"upstream boom"},"usage":{"input_tokens":80,"output_tokens":12,"total_tokens":92}}}`,
		``,
	}, "\n\n")

	for _, tc := range []struct {
		name               string
		format             types.RelayFormat
		enabled            bool
		shouldIncludeUsage bool
		wantUsageMarker    string
		wantErrorMarker    string
	}{
		{
			name:               "openai_chat_enabled_emits_usage_chunk_and_sse_error",
			format:             types.RelayFormatOpenAI,
			enabled:            true,
			shouldIncludeUsage: true,
			wantUsageMarker:    `"prompt_tokens":80`,
			wantErrorMarker:    `data: {"error":`,
		},
		{
			name:               "openai_chat_include_usage_false_skips_usage_chunk",
			format:             types.RelayFormatOpenAI,
			enabled:            true,
			shouldIncludeUsage: false,
			wantErrorMarker:    `data: {"error":`,
		},
		{
			name:            "claude_emits_event_error_sse",
			format:          types.RelayFormatClaude,
			enabled:         true,
			wantErrorMarker: "event: error\ndata: ",
		},
		{
			name:            "gemini_enabled_emits_usage_metadata_and_rpc_error_sse",
			format:          types.RelayFormatGemini,
			enabled:         true,
			wantUsageMarker: `"usageMetadata"`,
			wantErrorMarker: `data: {"error":`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withStreamUsageSetting(t, operation_setting.StreamUsageSetting{Enabled: tc.enabled})
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			info := &relaycommon.RelayInfo{
				IsStream:           true,
				DisablePing:        true,
				ShouldIncludeUsage: tc.shouldIncludeUsage,
				RelayFormat:        tc.format,
				OriginModelName:    "gpt-test",
				ChannelMeta:        &relaycommon.ChannelMeta{UpstreamModelName: "gpt-test"},
			}
			resp := &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader(body)),
			}

			usage, apiErr := OaiResponsesToChatStreamHandler(c, info, resp)
			require.Nil(t, apiErr)
			require.NotNil(t, usage)
			assert.Equal(t, 80, usage.PromptTokens)
			assert.Equal(t, 12, usage.CompletionTokens)

			raw := rec.Body.String()
			assert.Contains(t, raw, tc.wantErrorMarker)
			assert.NotContains(t, raw, "data: [DONE]")
			if tc.wantUsageMarker != "" {
				assert.Contains(t, raw, tc.wantUsageMarker)
			} else if tc.format == types.RelayFormatOpenAI {
				assert.NotContains(t, raw, `"prompt_tokens":80`)
			}
		})
	}
}
