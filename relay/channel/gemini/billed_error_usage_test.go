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

func TestGeminiBilledErrorUsageModes(t *testing.T) {
	gin.SetMode(gin.TestMode)

	runGeminiErr := func(t *testing.T, enabled bool, streamBody string) (*relaycommon.RelayInfo, string, int, int) {
		t.Helper()
		prev := operation_setting.GetStreamUsageSetting()
		t.Cleanup(func() { operation_setting.ReplaceStreamUsageSetting(prev) })
		operation_setting.ReplaceStreamUsageSetting(operation_setting.StreamUsageSetting{
			Enabled: enabled,
		})

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-pro:streamGenerateContent", nil)
		info := &relaycommon.RelayInfo{
			IsStream:        true,
			DisablePing:     true,
			RelayFormat:     types.RelayFormatGemini,
			OriginModelName: "gemini-2.5-pro",
			ChannelMeta:     &relaycommon.ChannelMeta{ChannelType: constant.ChannelTypeGemini, UpstreamModelName: "gemini-2.5-pro"},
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

		rawUsage, _ := GeminiChatStreamHandler(c, info, resp)
		settled := service.FinalizeStreamUsage(c, info, rawUsage)
		return info, rec.Body.String(), settled.PromptTokens, settled.CompletionTokens
	}

	partialWithUsageThenAbruptEOF := "" +
		`data: {"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"partial gemini output"}]}}],"usageMetadata":{"promptTokenCount":1000,"candidatesTokenCount":30,"thoughtsTokenCount":20,"cachedContentTokenCount":700,"totalTokenCount":1050}}` + "\n\n"

	t.Run("disabled_keeps_legacy_behavior", func(t *testing.T) {
		info, body, pt, ct := runGeminiErr(t, false, partialWithUsageThenAbruptEOF)
		require.True(t, info.StreamResult.Failed)
		require.Equal(t, 1000, pt)
		require.Equal(t, 50, ct)
		rawFrames := strings.Split(strings.TrimSpace(body), "\n\n")
		require.Len(t, rawFrames, 3)
		_, prevData := relaycommon.StreamFramePayload([]byte(rawFrames[len(rawFrames)-2] + "\n\n"))
		assert.True(t, gjson.GetBytes(prevData, "candidates").Exists(), "disabled mode must not inject extra usageMetadata prefix frame")
	})

	t.Run("enabled_emits_usageMetadata_frame_before_error_without_double_counting_thoughts", func(t *testing.T) {
		info, body, pt, ct := runGeminiErr(t, true, partialWithUsageThenAbruptEOF)
		require.True(t, info.StreamResult.Failed)
		require.Equal(t, 1000, pt)
		require.Equal(t, 50, ct) // 30 candidates + 20 thoughts

		rawFrames := strings.Split(strings.TrimSpace(body), "\n\n")
		require.Len(t, rawFrames, 4)
		_, usageData := relaycommon.StreamFramePayload([]byte(rawFrames[len(rawFrames)-2] + "\n\n"))
		errEvent, _ := relaycommon.StreamFramePayload([]byte(rawFrames[len(rawFrames)-1] + "\n\n"))
		assert.Equal(t, "error", errEvent)
		assert.False(t, gjson.GetBytes(usageData, "candidates").Exists())
		assert.Equal(t, int64(1000), gjson.GetBytes(usageData, "usageMetadata.promptTokenCount").Int())
		assert.Equal(t, int64(30), gjson.GetBytes(usageData, "usageMetadata.candidatesTokenCount").Int())
		assert.Equal(t, int64(20), gjson.GetBytes(usageData, "usageMetadata.thoughtsTokenCount").Int())
		assert.Equal(t, int64(700), gjson.GetBytes(usageData, "usageMetadata.cachedContentTokenCount").Int())
	})
}
