package openai

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/relayconvert"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"

	"github.com/samber/lo"

	"github.com/gin-gonic/gin"
)

type openAIStreamOutputProbe struct {
	Choices []struct {
		Text  json.RawMessage `json:"text"`
		Delta struct {
			Content          json.RawMessage `json:"content"`
			ReasoningContent json.RawMessage `json:"reasoning_content"`
			Reasoning        json.RawMessage `json:"reasoning"`
			ReasoningDetails json.RawMessage `json:"reasoning_details"`
			Refusal          json.RawMessage `json:"refusal"`
			ToolCalls        json.RawMessage `json:"tool_calls"`
			FunctionCall     json.RawMessage `json:"function_call"`
			Audio            json.RawMessage `json:"audio"`
			Annotations      json.RawMessage `json:"annotations"`
			Images           json.RawMessage `json:"images"`
		} `json:"delta"`
	} `json:"choices"`
}

func hasNonEmptyJSONValue(raw json.RawMessage) bool {
	b := bytes.TrimSpace(raw)
	if len(b) == 0 || bytes.Equal(b, []byte("null")) || bytes.Equal(b, []byte(`""`)) {
		return false
	}
	if len(b) >= 2 && ((b[0] == '[' && b[len(b)-1] == ']') || (b[0] == '{' && b[len(b)-1] == '}')) {
		return len(bytes.TrimSpace(b[1:len(b)-1])) > 0
	}
	return true
}

// hasOpenAIStreamOutput reports whether an OpenAI Chat Completions or
// Completions SSE data payload carries generated output rather than role-only,
// empty-content, keepalive, or usage-only metadata.
func hasOpenAIStreamOutput(data string) bool {
	var chunk openAIStreamOutputProbe
	if err := common.UnmarshalJsonStr(data, &chunk); err != nil {
		return false
	}
	for _, choice := range chunk.Choices {
		if hasNonEmptyJSONValue(choice.Text) ||
			hasNonEmptyJSONValue(choice.Delta.Content) ||
			hasNonEmptyJSONValue(choice.Delta.ReasoningContent) ||
			hasNonEmptyJSONValue(choice.Delta.Reasoning) ||
			hasNonEmptyJSONValue(choice.Delta.ReasoningDetails) ||
			hasNonEmptyJSONValue(choice.Delta.Refusal) ||
			hasNonEmptyJSONValue(choice.Delta.ToolCalls) ||
			hasNonEmptyJSONValue(choice.Delta.FunctionCall) ||
			hasNonEmptyJSONValue(choice.Delta.Audio) ||
			hasNonEmptyJSONValue(choice.Delta.Annotations) ||
			hasNonEmptyJSONValue(choice.Delta.Images) {
			return true
		}
	}
	return false
}

// HandleStreamFormat 按 info 的下游协议转换 data；forceFormat/thinkToContent 沿用 OpenAI 格式选项。
// 受管 Claude 的计数由实际转换分支推进，跳过的前置事件不占用 message_start 的首帧位置。
func HandleStreamFormat(c *gin.Context, info *relaycommon.RelayInfo, data string, forceFormat bool, thinkToContent bool) error {
	switch info.RelayFormat {
	case types.RelayFormatOpenAI:
		info.SendResponseCount++
		return sendStreamData(c, info, data, forceFormat, thinkToContent)
	case types.RelayFormatClaude:
		if !info.StreamSession.Active() {
			info.SendResponseCount++
		}
		return handleClaudeFormat(c, data, info)
	case types.RelayFormatGemini:
		// The stateful relaykit path owns its chunk counter so multi-hop and
		// direct conversions observe the same stream state semantics.
		return handleGeminiFormat(c, data, info)
	}
	return nil
}

// handleClaudeFormat 将当前 data 转换为 Claude 事件；c 为输出上下文，info 保存首帧及终态，返回转换错误。
func handleClaudeFormat(c *gin.Context, data string, info *relaycommon.RelayInfo) error {
	var streamResponse dto.ChatCompletionsStreamResponse
	if err := common.Unmarshal(common.StringToByteSlice(data), &streamResponse); err != nil {
		return err
	}
	if info.StreamSession.Active() && info.ClaudeConvertInfo == nil {
		info.ClaudeConvertInfo = &relaycommon.ClaudeConvertInfo{} // 首帧也可能携带 finish/usage，先建立请求局部转换状态。
	}

	if streamResponse.Usage != nil {
		info.EnsureClaudeConvertInfo().Usage = streamResponse.Usage
	}
	if info.StreamSession.Active() {
		// 旧转换器在无 usage 的 finish 帧会直接返回，连同尾部正文一起丢弃。
		// 受管模式先交付当前内容，实际 stop_reason 留给确认完成后的 usage/收尾；不提前改变 Done。
		complete := info.StreamSession.ProtocolComplete()
		if len(streamResponse.Choices) == 0 && !complete {
			return nil
		}
		for i := range streamResponse.Choices {
			choice := &streamResponse.Choices[i]
			if choice.FinishReason != nil && *choice.FinishReason != "" {
				info.ClaudeConvertInfo.FinishReason = *choice.FinishReason
				if streamResponse.Usage == nil || !complete {
					choice.FinishReason = nil
				}
			}
		}
		// 以实际 message_start 状态初始化，而不是把上游 ping/空事件数当成已发送帧数。
		if !info.ClaudeConvertInfo.MessageStartSent {
			info.SendResponseCount = 1
		} else {
			info.SendResponseCount++
		}
	}
	result, err := service.ConvertStreamResponse(c, info, types.RelayFormatClaude, &streamResponse)
	if err != nil {
		return err
	}
	claudeResponses, ok := result.Value.([]*dto.ClaudeResponse)
	if !ok {
		return fmt.Errorf("expected Claude stream responses, got %T", result.Value)
	}
	for _, resp := range claudeResponses {
		helper.ClaudeData(c, *resp)
	}
	return nil
}

func handleGeminiFormat(c *gin.Context, data string, info *relaycommon.RelayInfo) error {
	var streamResponse dto.ChatCompletionsStreamResponse
	if err := common.Unmarshal(common.StringToByteSlice(data), &streamResponse); err != nil {
		logger.LogError(c, common.LogText("failed to unmarshal stream response: %s", err.Error()))
		return err
	}

	state, err := chatToGeminiStreamState(info, &streamResponse)
	if err != nil {
		return err
	}
	results, err := service.ConvertStreamResponseChunk(c, info, state, &streamResponse)
	if err != nil {
		return err
	}
	return sendGeminiStreamResults(c, results)
}

func chatToGeminiStreamState(info *relaycommon.RelayInfo, streamResponse *dto.ChatCompletionsStreamResponse) (*relayconvert.ResponseStreamState, error) {
	if info != nil && info.ChatToGeminiStreamState != nil {
		state, ok := info.ChatToGeminiStreamState.(*relayconvert.ResponseStreamState)
		if !ok || state == nil {
			return nil, fmt.Errorf("invalid Chat-to-Gemini stream state %T", info.ChatToGeminiStreamState)
		}
		return state, nil
	}

	state, err := relayconvert.NewResponseStreamState(types.RelayFormatOpenAI, types.RelayFormatGemini, relayconvert.ResponseStreamOptions{
		ID:      streamResponse.Id,
		Model:   streamResponse.Model,
		Created: streamResponse.Created,
	})
	if err != nil {
		return nil, err
	}
	if info != nil {
		info.ChatToGeminiStreamState = state
	}
	return state, nil
}

func sendGeminiStreamResults(c *gin.Context, results []relayconvert.ResponseResult) error {
	for _, result := range results {
		geminiResponse, ok := result.Value.(*dto.GeminiChatResponse)
		if !ok {
			return fmt.Errorf("expected Gemini stream response, got %T", result.Value)
		}
		if geminiResponse == nil {
			continue
		}
		data, err := common.Marshal(geminiResponse)
		if err != nil {
			logger.LogError(c, common.LogText("failed to marshal gemini response: %s", err.Error()))
			return err
		}
		c.Render(-1, common.CustomEvent{Data: "data: " + string(data)})
		_ = helper.FlushWriter(c)
	}
	return nil
}

func ProcessStreamResponse(streamResponse dto.ChatCompletionsStreamResponse, responseTextBuilder *strings.Builder, toolCount *int) error {
	for _, choice := range streamResponse.Choices {
		responseTextBuilder.WriteString(choice.Delta.GetContentString())
		responseTextBuilder.WriteString(choice.Delta.GetReasoningContent())
		if choice.Delta.ToolCalls != nil {
			if len(choice.Delta.ToolCalls) > *toolCount {
				*toolCount = len(choice.Delta.ToolCalls)
			}
			for _, tool := range choice.Delta.ToolCalls {
				responseTextBuilder.WriteString(tool.Function.Name)
				responseTextBuilder.WriteString(tool.Function.Arguments)
			}
		}
	}
	return nil
}

func processTokenData(info *relaycommon.RelayInfo, data string, responseTextBuilder *strings.Builder, toolCount *int) error {
	switch info.RelayMode {
	case relayconstant.RelayModeChatCompletions:
		var streamResponse dto.ChatCompletionsStreamResponse
		if err := common.UnmarshalJsonStr(data, &streamResponse); err != nil {
			return err
		}
		info.ObserveResponseModel(streamResponse.Model)
		return ProcessStreamResponse(streamResponse, responseTextBuilder, toolCount)
	case relayconstant.RelayModeCompletions:
		var streamResponse dto.CompletionsStreamResponse
		if err := common.UnmarshalJsonStr(data, &streamResponse); err != nil {
			return err
		}
		processCompletionsStreamResponse(streamResponse, responseTextBuilder)
	}
	return nil
}

func processCompletionsStreamResponse(streamResponse dto.CompletionsStreamResponse, responseTextBuilder *strings.Builder) {
	for _, choice := range streamResponse.Choices {
		responseTextBuilder.WriteString(choice.Text)
	}
}

func handleLastResponse(lastStreamData string, responseId *string, createAt *int64,
	systemFingerprint *string, model *string, usage **dto.Usage,
	containStreamUsage *bool, info *relaycommon.RelayInfo,
	shouldSendLastResp *bool) error {

	var lastStreamResponse dto.ChatCompletionsStreamResponse
	if err := common.Unmarshal(common.StringToByteSlice(lastStreamData), &lastStreamResponse); err != nil {
		return err
	}

	*responseId = lastStreamResponse.Id
	*createAt = lastStreamResponse.Created
	*systemFingerprint = lastStreamResponse.GetSystemFingerprint()
	*model = lastStreamResponse.Model

	if service.ValidUsage(lastStreamResponse.Usage) {
		*containStreamUsage = true
		*usage = dto.MergeUsageNonZero(*usage, lastStreamResponse.Usage)
		if !info.ShouldIncludeUsage {
			*shouldSendLastResp = lo.SomeBy(lastStreamResponse.Choices, func(choice dto.ChatCompletionsStreamResponseChoice) bool {
				return choice.Delta.GetContentString() != "" || choice.Delta.GetReasoningContent() != ""
			})
		}
	}

	return nil
}

// HandleFinalResponse 按下游协议完成正常转换；受管写入器会过滤异常情况下的成功尾帧。
// 参数 c/info 为本请求；lastStreamData 为最后上游 JSON，responseId/createAt/model/systemFingerprint 为响应元数据，usage/containStreamUsage 为计量及来源标记。
// 最后上游 JSON 的解析失败与本地转换/序列化错误分别登记来源，不通过日志函数设置终态。
func HandleFinalResponse(c *gin.Context, info *relaycommon.RelayInfo, lastStreamData string,
	responseId string, createAt int64, model string, systemFingerprint string,
	usage *dto.Usage, containStreamUsage bool) {

	switch info.RelayFormat {
	case types.RelayFormatOpenAI:
		// 受管流未完成（上游失败、我方超时、客户端断开）时不补发用量尾帧：其用量与随后另行结算的
		// 确认/估算值不一致，终止错误帧应是最后一帧。未受管的旧路径保持原样。
		if info.ShouldIncludeUsage && !containStreamUsage && !streamEndedIncomplete(info) {
			response := helper.GenerateFinalUsageResponse(responseId, createAt, model, *usage)
			response.SetSystemFingerprint(systemFingerprint)
			helper.ObjectData(c, response)
		}
		helper.Done(c)

	case types.RelayFormatClaude:
		if info.ClaudeConvertInfo == nil {
			info.ClaudeConvertInfo = &relaycommon.ClaudeConvertInfo{LastMessagesType: relaycommon.LastMessageTypeNone}
		}

		var streamResponse dto.ChatCompletionsStreamResponse
		if err := common.Unmarshal(common.StringToByteSlice(lastStreamData), &streamResponse); err != nil {
			info.StreamSession.Fail("upstream_json_error", err)
			logger.LogLegacyStreamError(c, "error unmarshalling stream response: "+err.Error())
			if info.MainStreamMode() {
				return
			}
		} else {
			info.ClaudeConvertInfo.Usage = usage
			sendClaudeFinalStreamResponse(c, info, &streamResponse)
		}

		// If the upstream stream ends without a finish_reason, close the Claude
		// stream with the converter's normal stop sequence.
		if info.StreamValidationEnabled() && info.ClaudeConvertInfo != nil && info.ClaudeConvertInfo.MessageStartSent && !info.ClaudeConvertInfo.Done {
			info.ClaudeConvertInfo.Usage = usage
			finishReason := info.FinishReason
			if finishReason == "" {
				finishReason = "stop"
			}
			synthetic := helper.GenerateStopResponse(responseId, createAt, model, finishReason)
			synthetic.Usage = usage
			sendClaudeFinalStreamResponse(c, info, synthetic)
		}
		info.ClaudeConvertInfo.Done = true

	case types.RelayFormatGemini:
		var streamResponse dto.ChatCompletionsStreamResponse
		if err := common.Unmarshal(common.StringToByteSlice(lastStreamData), &streamResponse); err != nil {
			info.StreamSession.Fail("upstream_json_error", err)
			logger.LogLegacyStreamError(c, "error unmarshalling stream response: "+err.Error())
			return
		}

		state, err := chatToGeminiStreamState(info, &streamResponse)
		if err != nil {
			info.StreamSession.Fail("response_conversion_error", err)
			logger.LogLegacyStreamError(c, "error creating Gemini stream state: "+err.Error())
			return
		}
		state.SetUsage(usage)

		results, err := service.ConvertStreamResponseChunk(c, info, state, &streamResponse)
		if err != nil {
			info.StreamSession.Fail("response_conversion_error", err)
			logger.LogLegacyStreamError(c, "error converting final Gemini stream response: "+err.Error())
			return
		}
		if err := sendGeminiStreamResults(c, results); err != nil {
			info.StreamSession.Fail("response_conversion_error", err)
			logger.LogLegacyStreamError(c, "error sending final Gemini stream response: "+err.Error())
			return
		}

		results, err = service.FinalizeStreamResponse(c, info, state)
		if err != nil {
			info.StreamSession.Fail("response_conversion_error", err)
			logger.LogLegacyStreamError(c, "error finalizing Gemini stream response: "+err.Error())
			return
		}
		if err := sendGeminiStreamResults(c, results); err != nil {
			info.StreamSession.Fail("response_conversion_error", err)
			logger.LogLegacyStreamError(c, "error sending finalized Gemini stream response: "+err.Error())
		}
	}
}

// sendClaudeFinalStreamResponse 转换收尾阶段的 OpenAI 流帧并写出 Claude 事件；转换失败登记为本地转换异常。
func sendClaudeFinalStreamResponse(c *gin.Context, info *relaycommon.RelayInfo, streamResponse *dto.ChatCompletionsStreamResponse) {
	result, err := service.ConvertStreamResponse(c, info, types.RelayFormatClaude, streamResponse)
	if err != nil {
		info.StreamSession.Fail("response_conversion_error", err)
		logger.LogLegacyStreamError(c, "error converting Claude stream response: "+err.Error())
		return
	}
	claudeResponses, ok := result.Value.([]*dto.ClaudeResponse)
	if !ok {
		err := fmt.Errorf("expected Claude stream responses, got %T", result.Value)
		info.StreamSession.Fail("response_conversion_error", err)
		logger.LogLegacyStreamError(c, err.Error())
		return
	}
	for _, resp := range claudeResponses {
		_ = helper.ClaudeData(c, *resp)
	}
}

// streamEndedIncomplete 报告受管流式会话在收尾时尚未确认协议完成；未受管（旧路径）恒为 false。
func streamEndedIncomplete(info *relaycommon.RelayInfo) bool {
	return info.StreamSession.Active() && !info.StreamSession.ProtocolComplete()
}
