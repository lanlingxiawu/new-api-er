package relay

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type streamUsageOuterResponseWriter struct {
	gin.ResponseWriter
}

func (w *streamUsageOuterResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// The stream_usage_setting online-error usage frame is written before the
// terminal error frame after the session is already failed. A pre-response
// deadline wrapper above the managed StreamWriter filters that usage tail as a
// post-failure success frame; keep the managed writer outermost so the
// terminal writer bypass reaches the client and still obeys include_usage.
func TestTextHelperStreamErrorEmitsSettledUsageBeforeError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	prevUsage := operation_setting.GetStreamUsageSetting()
	operation_setting.ReplaceStreamUsageSetting(operation_setting.StreamUsageSetting{Enabled: true})
	settings := operation_setting.GetGeneralSetting()
	prevPing, prevSeconds := settings.PingIntervalEnabled, settings.PingIntervalSeconds
	settings.PingIntervalEnabled, settings.PingIntervalSeconds = false, 60
	t.Cleanup(func() {
		operation_setting.ReplaceStreamUsageSetting(prevUsage)
		settings.PingIntervalEnabled, settings.PingIntervalSeconds = prevPing, prevSeconds
	})
	service.InitHttpClient()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `data: {"id":"chatcmpl-x","object":"chat.completion.chunk","created":1,"model":"gpt-4o","choices":[{"index":0,"delta":{"role":"assistant","content":"partial"},"finish_reason":null}]}`+"\n\n")
		_, _ = io.WriteString(w, `data: {"error":{"message":"mock upstream stream error","type":"server_error","code":"mock_error"}}`+"\n\n")
	}))
	defer upstream.Close()

	for _, tc := range []struct {
		name          string
		enabled       bool
		includeUsage  bool
		outerResponse bool
	}{
		{name: "switch_on_include_usage_true", enabled: true, includeUsage: true},
		{name: "switch_on_include_usage_false", enabled: true, includeUsage: false},
		{name: "switch_off_include_usage_true", enabled: false, includeUsage: true},
		{name: "switch_off_include_usage_false", enabled: false, includeUsage: false},
		{name: "switch_on_outer_wrapper_include_usage_true", enabled: true, includeUsage: true, outerResponse: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			operation_setting.ReplaceStreamUsageSetting(operation_setting.StreamUsageSetting{Enabled: tc.enabled})
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			common.SetContextKey(c, constant.ContextKeyChannelType, constant.ChannelTypeOpenAI)
			common.SetContextKey(c, constant.ContextKeyChannelBaseUrl, upstream.URL)
			common.SetContextKey(c, constant.ContextKeyOriginalModel, "gpt-4o")
			common.SetContextKey(c, constant.ContextKeyChannelId, 99)
			common.SetContextKey(c, constant.ContextKeyChannelName, "test")
			common.SetContextKey(c, constant.ContextKeyChannelSetting, dto.ChannelSettings{StreamProtocolValidation: common.GetPointer(true)})
			common.SetContextKey(c, constant.ContextKeyTokenGroup, "default")
			common.SetContextKey(c, constant.ContextKeyUserGroup, "default")

			request := &dto.GeneralOpenAIRequest{
				Model:         "gpt-4o",
				Messages:      []dto.Message{{Role: "user", Content: "hi"}},
				Stream:        common.GetPointer(true),
				StreamOptions: &dto.StreamOptions{IncludeUsage: tc.includeUsage},
				MaxTokens:     common.GetPointer(uint(32)),
			}
			info := &relaycommon.RelayInfo{
				RelayFormat:     types.RelayFormatOpenAI,
				RelayMode:       relayconstant.RelayModeChatCompletions,
				IsStream:        true,
				DisablePing:     true,
				Request:         request,
				OriginModelName: "gpt-4o",
				ChannelMeta: &relaycommon.ChannelMeta{
					ChannelType:          constant.ChannelTypeOpenAI,
					UpstreamModelName:    "gpt-4o",
					ChannelBaseUrl:       upstream.URL,
					SupportStreamOptions: true,
				},
				StartTime: time.Now(),
			}
			info.SetEstimatePromptTokens(9)
			service.BeginStreamAttempt(c, info)
			if tc.outerResponse {
				c.Writer = &streamUsageOuterResponseWriter{ResponseWriter: c.Writer}
			}

			require.Nil(t, TextHelper(c, info))
			body := recorder.Body.String()
			if tc.enabled && tc.includeUsage {
				require.Contains(t, body, `"choices":[]`)
				require.Contains(t, body, `"prompt_tokens":9`)
				require.Contains(t, body, `"total_tokens":11`)
				require.Less(t, strings.Index(body, `"usage"`), strings.Index(body, `"error"`), "usage frame must precede the terminal error")
			} else {
				require.NotContains(t, body, `"usage"`)
			}
			require.NotContains(t, body, "[DONE]")
		})
	}
}
