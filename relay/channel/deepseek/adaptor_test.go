package deepseek

import (
	"fmt"
	"github.com/QuantumNous/new-api/common"
	"strings"
	"testing"

	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newInfo(baseURL string) *relaycommon.RelayInfo {
	return &relaycommon.RelayInfo{
		ChannelMeta: &relaycommon.ChannelMeta{ChannelBaseUrl: baseURL},
	}
}

func TestGetRequestURL_ClaudeFormat(t *testing.T) {
	info := newInfo("https://api.deepseek.com")
	info.RelayFormat = types.RelayFormatClaude
	url, err := (&Adaptor{}).GetRequestURL(info)
	require.NoError(t, err)
	assert.Equal(t, "https://api.deepseek.com/anthropic/v1/messages", url)
}

func TestGetRequestURL_CompletionsAppendsBeta(t *testing.T) {
	info := newInfo("https://api.deepseek.com")
	info.RelayMode = constant.RelayModeCompletions
	url, err := (&Adaptor{}).GetRequestURL(info)
	require.NoError(t, err)
	assert.Equal(t, "https://api.deepseek.com/beta/completions", url)
}

func TestGetRequestURL_CompletionsWithExistingBetaSuffix(t *testing.T) {
	info := newInfo("https://api.deepseek.com/beta")
	info.RelayMode = constant.RelayModeCompletions
	url, err := (&Adaptor{}).GetRequestURL(info)
	require.NoError(t, err)
	// base already ends with /beta, so it is not doubled
	assert.Equal(t, "https://api.deepseek.com/beta/completions", url)
}

func TestGetRequestURL_DefaultChatCompletions(t *testing.T) {
	info := newInfo("https://api.deepseek.com")
	info.RelayMode = constant.RelayModeChatCompletions
	url, err := (&Adaptor{}).GetRequestURL(info)
	require.NoError(t, err)
	assert.Equal(t, "https://api.deepseek.com/v1/chat/completions", url)
}

func TestConvertOpenAIRequest_Nil(t *testing.T) {
	_, err := (&Adaptor{}).ConvertOpenAIRequest(nil, newInfo("x"), nil)
	require.Error(t, err)
}

func TestConvertOpenAIRequest_ThinkingSuffixApplied(t *testing.T) {
	req := &dto.GeneralOpenAIRequest{Model: "deepseek-v4-flash-max"}
	info := newInfo("x")
	info.UpstreamModelName = "deepseek-v4-flash-max"

	out, err := (&Adaptor{}).ConvertOpenAIRequest(nil, info, req)
	require.NoError(t, err)
	converted, ok := out.(*dto.GeneralOpenAIRequest)
	require.True(t, ok)
	assert.Equal(t, "deepseek-v4-flash", converted.Model)
	assert.Equal(t, "max", converted.ReasoningEffort)
	assert.NotNil(t, converted.THINKING)
	// info is updated too
	assert.Equal(t, "deepseek-v4-flash", info.UpstreamModelName)
	assert.Equal(t, "max", info.ReasoningEffort)
}

func TestConvertOpenAIRequest_NoSuffixUnchanged(t *testing.T) {
	req := &dto.GeneralOpenAIRequest{Model: "deepseek-chat"}
	out, err := (&Adaptor{}).ConvertOpenAIRequest(nil, newInfo("x"), req)
	require.NoError(t, err)
	converted := out.(*dto.GeneralOpenAIRequest)
	assert.Equal(t, "deepseek-chat", converted.Model)
	assert.Empty(t, converted.ReasoningEffort)
	assert.Nil(t, converted.THINKING)
}

func TestApplyClaudeThinkingSuffix_MaxEnabled(t *testing.T) {
	req := &dto.ClaudeRequest{Model: "deepseek-v4-pro-max"}
	err := applyDeepSeekV4ClaudeThinkingSuffix(nil, req)
	require.NoError(t, err)
	assert.Equal(t, "deepseek-v4-pro", req.Model)
	require.NotNil(t, req.Thinking)
	assert.Equal(t, "enabled", req.Thinking.Type)
	assert.NotNil(t, req.OutputConfig)
}

func TestApplyClaudeThinkingSuffix_NoneDisabledNoOutputConfig(t *testing.T) {
	req := &dto.ClaudeRequest{Model: "deepseek-v4-pro-none"}
	err := applyDeepSeekV4ClaudeThinkingSuffix(nil, req)
	require.NoError(t, err)
	assert.Equal(t, "deepseek-v4-pro", req.Model)
	require.NotNil(t, req.Thinking)
	assert.Equal(t, "disabled", req.Thinking.Type)
	assert.Nil(t, req.OutputConfig)
}

func TestApplyClaudeThinkingSuffix_NoMatchUnchanged(t *testing.T) {
	req := &dto.ClaudeRequest{Model: "claude-3-5-sonnet"}
	err := applyDeepSeekV4ClaudeThinkingSuffix(nil, req)
	require.NoError(t, err)
	assert.Equal(t, "claude-3-5-sonnet", req.Model)
	assert.Nil(t, req.Thinking)
}

func TestApplyClaudeThinkingSuffix_UsesUpstreamModelName(t *testing.T) {
	req := &dto.ClaudeRequest{Model: "alias"}
	info := newInfo("x")
	info.UpstreamModelName = "deepseek-v4-pro-max"
	err := applyDeepSeekV4ClaudeThinkingSuffix(info, req)
	require.NoError(t, err)
	assert.Equal(t, "deepseek-v4-pro", req.Model)
	assert.Equal(t, "deepseek-v4-pro", info.UpstreamModelName)
	assert.Equal(t, "max", info.ReasoningEffort)
}

func TestUnimplementedReturnErrors(t *testing.T) {
	a := &Adaptor{}
	_, err := a.ConvertGeminiRequest(nil, nil, nil)
	assert.Error(t, err)
	_, err = a.ConvertAudioRequest(nil, nil, dto.AudioRequest{})
	assert.Error(t, err)
	_, err = a.ConvertImageRequest(nil, nil, dto.ImageRequest{})
	assert.Error(t, err)
	_, err = a.ConvertEmbeddingRequest(nil, nil, dto.EmbeddingRequest{})
	assert.Error(t, err)
	// ConvertOpenAIResponsesRequest is implemented and passes the request through.
	converted, err := a.ConvertOpenAIResponsesRequest(
		nil,
		nil,
		dto.OpenAIResponsesRequest{Model: "deepseek-chat"},
	)
	assert.NoError(t, err)
	assert.NotNil(t, converted)
	// ConvertRerankRequest returns nil,nil (no-op)
	out, err := a.ConvertRerankRequest(nil, 0, dto.RerankRequest{})
	assert.NoError(t, err)
	assert.Nil(t, out)
}

func TestModelListAndChannelName(t *testing.T) {
	a := &Adaptor{}
	assert.Equal(t, ChannelName, a.GetChannelName())
	assert.Equal(t, "deepseek", a.GetChannelName())
	assert.NotEmpty(t, a.GetModelList())
}

// Synthetic shapes reproduced against DeepSeek's native Responses endpoint on
// 2026-10-28; see also https://github.com/yetone/magpie/issues/1822.
// An empty string fails while a space before the assistant step succeeds.
func TestResponsesReasoningReplay(t *testing.T) {
	// Exercise the final wire-body hook without dropping unknown JSON fields.
	finalize := func(info *relaycommon.RelayInfo, req dto.OpenAIResponsesRequest) (any, error) {
		data, err := common.Marshal(req)
		if err != nil {
			return nil, err
		}
		data, err = (&Adaptor{}).FinalizeResponsesRequest(info, data)
		if err != nil {
			return nil, err
		}
		var out dto.OpenAIResponsesRequest
		err = common.Unmarshal(data, &out)
		return out, err
	}
	const r = `{"type":"reasoning","summary":[],"content":[{"type":"reasoning_text","text":" "}]}`
	const note = `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Checking."}]}`
	const call = `{"type":"function_call","call_id":"c1","name":"probe","arguments":"{}"}`
	const output = `{"type":"function_call_output","call_id":"c1","output":"7"}`
	const call2 = `{"type":"function_call","call_id":"c2","name":"probe","arguments":"{}"}`
	const output2 = `{"type":"function_call_output","call_id":"c2","output":"8"}`
	const customCall = `{"type":"custom_tool_call","call_id":"custom1","name":"apply_patch","input":"synthetic"}`
	const customOutput = `{"type":"custom_tool_call_output","call_id":"custom1","output":"ok"}`
	const actual = `{"type":"reasoning","id":"r1","summary":[],"encrypted_content":"opaque","content":[{"type":"reasoning_text","text":"Existing reasoning"}],"extra":9007199254740993}`
	tests := []struct{ name, input, want string }{
		{"missing", "[" + note + "," + call + "," + output + "]", "[" + r + "," + note + "," + call + "," + output + "]"},
		{"empty", `[{"type":"reasoning","summary":[],"content":[{"type":"reasoning_text","text":""}]},` + call + "]", "[" + r + "," + call + "]"},
		{"null content", `[{"type":"reasoning","summary":[],"content":null},` + call + "]", "[" + r + "," + call + "]"},
		{"missing content", `[{"type":"reasoning","summary":[]},` + call + "]", "[" + r + "," + call + "]"},
		{"empty content", `[{"type":"reasoning","summary":[],"content":[]},` + call + "]", "[" + r + "," + call + "]"},
		{"move existing", "[" + note + "," + actual + "," + call + "," + output + "]", "[" + actual + "," + note + "," + call + "," + output + "]"},
		{"preserve", "[" + actual + "," + note + "," + call + "," + output + "]", "[" + actual + "," + note + "," + call + "," + output + "]"},
		{"interleaved", "[" + call + "," + output + "," + call2 + "," + output2 + "]", "[" + r + "," + call + "," + output + "," + r + "," + call2 + "," + output2 + "]"},
		{"after tool", "[" + call + "," + output + "," + note + "]", "[" + r + "," + call + "," + output + "," + r + "," + note + "]"},
		{"new user boundary", "[" + call + "," + output + `,{"role":"user","content":"Next"},` + note + "]", "[" + r + "," + call + "," + output + `,{"role":"user","content":"Next"},` + note + "]"},
		{"parallel", "[" + note + "," + call + "," + call2 + "," + output + "," + output2 + "]", "[" + r + "," + note + "," + call + "," + call2 + "," + output + "," + output2 + "]"},
		{"missing text", `[{"type":"reasoning","summary":[],"content":[{"type":"reasoning_text"}]},` + call + "]", "[" + r + "," + call + "]"},
		{"null text", `[{"type":"reasoning","summary":[],"content":[{"type":"reasoning_text","text":null}]},` + call + "]", "[" + r + "," + call + "]"},
		{"preserve whitespace", "[" + r + "," + call + "]", "[" + r + "," + call + "]"},
		{"unknown boundary", "[" + call + "," + output + `,{"type":"future_item"},` + note + "]", "[" + r + "," + call + "," + output + `,{"type":"future_item"},` + note + "]"},
		{"custom tool", "[" + note + "," + customCall + "," + customOutput + "," + note + "]", "[" + r + "," + note + "," + customCall + "," + customOutput + "," + r + "," + note + "]"},
		{"message only", "[" + note + "]", "[" + note + "]"},
		{"string input", `"hello"`, `"hello"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var req dto.OpenAIResponsesRequest
			require.NoError(t, common.Unmarshal([]byte(`{"model":"deepseek-flash","input":`+tt.input+`}`), &req))
			info := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{ChannelBaseUrl: "https://api.deepseek.com"}}
			converted, err := finalize(info, req)
			require.NoError(t, err)
			out := converted.(dto.OpenAIResponsesRequest)
			assert.JSONEq(t, tt.want, string(out.Input))
			if strings.Contains(tt.input, `"extra":9007199254740993`) {
				assert.Contains(t, string(out.Input), `"extra":9007199254740993`)
			}
			assert.Equal(t, tt.input, string(req.Input), "input belongs to the caller")
			again, err := finalize(info, out)
			require.NoError(t, err)
			assert.Equal(t, string(out.Input), string(again.(dto.OpenAIResponsesRequest).Input))
		})
	}
	for _, endpoint := range []string{
		"", "https://api.deepseek.com/v1", "https://api.deepseek.com:443",
		"https://API.DEEPSEEK.COM", "https://Api.DeepSeek.Com:443/v1",
	} {
		t.Run("official "+endpoint, func(t *testing.T) {
			var req dto.OpenAIResponsesRequest
			require.NoError(t, common.Unmarshal([]byte(`{"model":"deepseek-flash","input":[`+call+`]}`), &req))
			info := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{ChannelBaseUrl: endpoint}}
			converted, err := finalize(info, req)
			require.NoError(t, err)
			assert.JSONEq(t, "["+r+","+call+"]", string(converted.(dto.OpenAIResponsesRequest).Input))
		})
	}
	for _, endpoint := range []string{
		"https://other.example", "https://api.deepseek.com.example", "http://api.deepseek.com",
		"https://API.DEEPSEEK.COM:8443", "https://api.deepseek.com:invalid",
	} {
		t.Run(endpoint, func(t *testing.T) {
			var req dto.OpenAIResponsesRequest
			require.NoError(t, common.Unmarshal([]byte(`{"model":"deepseek-flash","input":[`+call+`]}`), &req))
			info := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{ChannelBaseUrl: endpoint}}
			converted, err := finalize(info, req)
			require.NoError(t, err)
			assert.Equal(t, req.Input, converted.(dto.OpenAIResponsesRequest).Input)
		})
	}
	t.Run("thinking disabled", func(t *testing.T) {
		var req dto.OpenAIResponsesRequest
		require.NoError(t, common.Unmarshal([]byte(`{"model":"deepseek-flash","reasoning":{"effort":"none"},"input":[`+call+`]}`), &req))
		converted, err := finalize(nil, req)
		require.NoError(t, err)
		assert.Equal(t, req.Input, converted.(dto.OpenAIResponsesRequest).Input)
	})
}

// Long tool sessions are dominated by tool-result payloads, not item count.
// Keep their bodies opaque while measuring clean and repair paths.
func BenchmarkResponsesReasoningReplay(b *testing.B) {
	for _, rounds := range []int{4, 256} {
		for _, repair := range []bool{false, true} {
			b.Run(fmt.Sprintf("rounds=%d/repair=%t", rounds, repair), func(b *testing.B) {
				var input strings.Builder
				input.WriteByte('[')
				for i := range rounds {
					if i > 0 {
						input.WriteByte(',')
					}
					fmt.Fprintf(&input, `{"role":"user","content":"Inspect result %d"},`, i)
					if !repair || i != rounds-1 {
						input.WriteString(`{"type":"reasoning","summary":[],"content":[{"type":"reasoning_text","text":"Check the result."}]},`)
					}
					fmt.Fprintf(&input, `{"type":"function_call","name":"probe","call_id":"c%d","arguments":"{}"},{"type":"function_call_output","call_id":"c%d","output":"%s"}`, i, i, strings.Repeat("synthetic result ", 256))
				}
				input.WriteByte(']')
				data := []byte(input.String())
				b.ReportAllocs()
				b.SetBytes(int64(len(data)))
				b.ResetTimer()
				for b.Loop() {
					_, err := normalizeResponsesReasoningReplay(data)
					if err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}
