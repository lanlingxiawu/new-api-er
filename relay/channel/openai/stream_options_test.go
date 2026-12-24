package openai

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestConvertOpenAIRequestPreservesStreamOptionsBySupportFlag(t *testing.T) {
	gin.SetMode(gin.TestMode)

	for _, tc := range []struct {
		name                 string
		channelType          int
		supportStreamOptions bool
		wantStreamOptions    bool
		wantOpenRouterUsage  bool
	}{
		{
			name:                 "openai_supported",
			channelType:          constant.ChannelTypeOpenAI,
			supportStreamOptions: true,
			wantStreamOptions:    true,
		},
		{
			name:                 "azure_supported",
			channelType:          constant.ChannelTypeAzure,
			supportStreamOptions: true,
			wantStreamOptions:    true,
		},
		{
			name:                 "deepseek_supported",
			channelType:          constant.ChannelTypeDeepSeek,
			supportStreamOptions: true,
			wantStreamOptions:    true,
		},
		{
			name:                 "vllm_supported",
			channelType:          constant.ChannelTypeVLLM,
			supportStreamOptions: true,
			wantStreamOptions:    true,
		},
		{
			name:                 "openrouter_unsupported_uses_usage_field",
			channelType:          constant.ChannelTypeOpenRouter,
			supportStreamOptions: false,
			wantStreamOptions:    false,
			wantOpenRouterUsage:  true,
		},
		{
			name:                 "unsupported_channel_clears_stream_options",
			channelType:          constant.ChannelTypeCohere,
			supportStreamOptions: false,
			wantStreamOptions:    false,
		},
		{
			name:                 "custom_channel_supported_preserves_stream_options",
			channelType:          constant.ChannelTypeCustom,
			supportStreamOptions: true,
			wantStreamOptions:    true,
		},
		{
			name:                 "mistral_channel_supported_preserves_stream_options",
			channelType:          constant.ChannelTypeMistral,
			supportStreamOptions: true,
			wantStreamOptions:    true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			info := &relaycommon.RelayInfo{
				IsStream:        true,
				RelayFormat:     types.RelayFormatOpenAI,
				OriginModelName: "gpt-4o",
				ChannelMeta: &relaycommon.ChannelMeta{
					ChannelType:          tc.channelType,
					UpstreamModelName:    "gpt-4o",
					SupportStreamOptions: tc.supportStreamOptions,
				},
			}
			req := &dto.GeneralOpenAIRequest{
				Model:         "gpt-4o",
				Stream:        common.GetPointer(true),
				StreamOptions: &dto.StreamOptions{IncludeUsage: true},
				Messages:      []dto.Message{{Role: "user", Content: []byte(`"hi"`)}},
			}

			out, err := (&Adaptor{}).ConvertOpenAIRequest(c, info, req)
			require.NoError(t, err)
			converted, ok := out.(*dto.GeneralOpenAIRequest)
			require.True(t, ok)

			if tc.wantStreamOptions {
				require.NotNil(t, converted.StreamOptions)
				require.True(t, converted.StreamOptions.IncludeUsage)
			} else {
				require.Nil(t, converted.StreamOptions)
			}
			if tc.wantOpenRouterUsage {
				require.JSONEq(t, `{"include":true}`, string(converted.Usage))
			}
		})
	}
}

func TestConvertCrossProtocolToOpenAIPreservesStreamOptionsForSupportedChannel(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("claude_to_openai_supported_channel", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		info := &relaycommon.RelayInfo{
			IsStream:        true,
			RelayFormat:     types.RelayFormatClaude,
			OriginModelName: "claude-sonnet-4",
			ChannelMeta: &relaycommon.ChannelMeta{
				ChannelType:          constant.ChannelTypeDeepSeek,
				UpstreamModelName:    "claude-sonnet-4",
				SupportStreamOptions: true,
			},
		}
		req := &dto.ClaudeRequest{
			Model:    "claude-sonnet-4",
			Stream:   common.GetPointer(true),
			Messages: []dto.ClaudeMessage{{Role: "user", Content: "hi"}},
		}
		out, err := (&Adaptor{}).ConvertClaudeRequest(c, info, req)
		require.NoError(t, err)
		converted, ok := out.(*dto.GeneralOpenAIRequest)
		require.True(t, ok)
		require.NotNil(t, converted.StreamOptions)
		require.True(t, converted.StreamOptions.IncludeUsage)
	})

	t.Run("gemini_to_openai_supported_channel", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-pro:streamGenerateContent", nil)
		info := &relaycommon.RelayInfo{
			IsStream:        true,
			RelayFormat:     types.RelayFormatGemini,
			OriginModelName: "gemini-2.5-pro",
			ChannelMeta: &relaycommon.ChannelMeta{
				ChannelType:          constant.ChannelTypeDeepSeek,
				UpstreamModelName:    "gemini-2.5-pro",
				SupportStreamOptions: true,
			},
		}
		req := &dto.GeminiChatRequest{
			Contents: []dto.GeminiChatContent{{Role: "user", Parts: []dto.GeminiPart{{Text: "hi"}}}},
		}
		out, err := (&Adaptor{}).ConvertGeminiRequest(c, info, req)
		require.NoError(t, err)
		converted, ok := out.(*dto.GeneralOpenAIRequest)
		require.True(t, ok)
		require.NotNil(t, converted.StreamOptions)
		require.True(t, converted.StreamOptions.IncludeUsage)
	})
}
