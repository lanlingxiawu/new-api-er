package claude

import (
	"cmp"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/logger"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/relayconvert"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/model_setting"

	"github.com/gin-gonic/gin"
)

func stopReasonClaude2OpenAI(reason string) string {
	return relayconvert.StopReasonClaudeToOpenAI(reason)
}

func maybeMarkClaudeRefusal(c *gin.Context, info *relaycommon.RelayInfo, stopReason string) {
	if c == nil {
		return
	}
	if strings.EqualFold(stopReason, "refusal") {
		info.PerformanceBusinessRejection = true
		common.SetContextKey(c, constant.ContextKeyAdminRejectReason, "claude_stop_reason=refusal")
	}
}

func StreamResponseClaude2OpenAI(claudeResponse *dto.ClaudeResponse) *dto.ChatCompletionsStreamResponse {
	return relayconvert.StreamResponseClaude2OpenAI(claudeResponse)
}

func ResponseClaude2OpenAI(claudeResponse *dto.ClaudeResponse) *dto.OpenAITextResponse {
	return relayconvert.ResponseClaude2OpenAI(claudeResponse)
}

type ClaudeResponseInfo = relayconvert.ClaudeResponseInfo

func cacheCreationTokensForOpenAIUsage(usage *dto.Usage) int {
	if usage == nil {
		return 0
	}
	openAIUsage := relayconvert.UsageFromClaudeUsage(usage)
	if openAIUsage == nil {
		return 0
	}
	return openAIUsage.PromptTokens - usage.PromptTokens - usage.PromptTokensDetails.CachedTokens
}

func buildOpenAIStyleUsageFromClaudeUsage(usage *dto.Usage) dto.Usage {
	mapped := relayconvert.UsageFromClaudeUsage(usage)
	if mapped == nil {
		return dto.Usage{}
	}
	return *mapped
}

func buildMessageDeltaPatchUsage(claudeResponse *dto.ClaudeResponse, claudeInfo *ClaudeResponseInfo) *dto.ClaudeUsage {
	return relayconvert.BuildMessageDeltaPatchUsage(claudeResponse, claudeInfo)
}

func shouldSkipClaudeMessageDeltaUsagePatch(info *relaycommon.RelayInfo) bool {
	if model_setting.GetGlobalSettings().PassThroughRequestEnabled {
		return true
	}
	if info == nil {
		return false
	}
	return info.ChannelSetting.PassThroughBodyEnabled
}

func patchClaudeMessageDeltaUsageData(data string, usage *dto.ClaudeUsage) string {
	return relayconvert.PatchClaudeMessageDeltaUsageData(data, usage)
}

func FormatClaudeResponseInfo(claudeResponse *dto.ClaudeResponse, oaiResponse *dto.ChatCompletionsStreamResponse, claudeInfo *ClaudeResponseInfo) bool {
	return relayconvert.FormatClaudeResponseInfo(claudeResponse, oaiResponse, claudeInfo)
}

// Stream tracks what reached the client separately from the upstream usage
// estimate. A converter can buffer or drop a whole Claude content block.
type Stream struct {
	*ClaudeResponseInfo
	started   bool
	hasOutput bool
}

func NewStream(c *gin.Context, info *relaycommon.RelayInfo) *Stream {
	return &Stream{ClaudeResponseInfo: &ClaudeResponseInfo{
		ResponseId: helper.GetResponseID(c),
		Created:    common.GetTimestamp(),
		Model:      info.UpstreamModelName,
		Usage:      &dto.Usage{},
	}}
}

// HandleData 解析并转换一条 Claude data；data 是上游 JSON，info/c 保存本次诊断与输出。
// DTO 解析失败直接登记上游 JSON 原因，避免 SDK 返回错误后被统一兜底误归为本地转换问题。
func (s *Stream) HandleData(c *gin.Context, info *relaycommon.RelayInfo, data string) *types.NewAPIError {
	var claudeResponse dto.ClaudeResponse
	err := common.UnmarshalJsonStr(data, &claudeResponse)
	if err != nil {
		info.StreamSession.Fail("upstream_json_error", err)
		logger.LogLegacyStreamError(c, "error unmarshalling stream response: "+err.Error())
		return types.NewError(err, types.ErrorCodeBadResponseBody)
	}
	if claudeError := claudeResponse.GetClaudeError(); claudeError != nil && claudeError.Type != "" {
		return types.WithClaudeError(*claudeError, http.StatusInternalServerError)
	}
	if claudeResponse.Type == "message_start" && claudeResponse.Message != nil {
		info.ObserveResponseModel(claudeResponse.Message.Model)
	}
	if claudeResponse.StopReason != "" {
		maybeMarkClaudeRefusal(c, info, claudeResponse.StopReason)
	}
	if claudeResponse.Delta != nil && claudeResponse.Delta.StopReason != nil {
		maybeMarkClaudeRefusal(c, info, *claudeResponse.Delta.StopReason)
	}
	if claudeResponse.Type == "message_stop" {
		info.StreamStatus.MarkCompleted()
	}
	if info.RelayFormat == types.RelayFormatClaude {
		FormatClaudeResponseInfo(&claudeResponse, nil, s.ClaudeResponseInfo)

		switch claudeResponse.Type {
		case "message_start":
			s.HasMessageStart = true
			// message_start, 获取usage
			if claudeResponse.Message != nil {
				info.UpstreamModelName = claudeResponse.Message.Model
			}
		case "content_block_start":
			// 记录当前打开的块，供截断兜底时补发 content_block_stop
			if claudeResponse.Index != nil {
				idx := *claudeResponse.Index
				s.OpenBlockIndex = &idx
			}
		case "content_block_stop":
			s.OpenBlockIndex = nil
		case "message_delta":
			// 确保 message_delta 的 usage 包含完整的 input_tokens 和 cache 相关字段
			// 解决 AWS Bedrock 等上游返回的 message_delta 缺少这些字段的问题
			if !shouldSkipClaudeMessageDeltaUsagePatch(info) {
				data = patchClaudeMessageDeltaUsageData(data, buildMessageDeltaPatchUsage(&claudeResponse, s.ClaudeResponseInfo))
			}
		case "message_stop":
			s.MessageStopSent = true
		}
		countClaudeStreamBillableTools(info, &claudeResponse)
		if err := helper.ClaudeChunkData(c, claudeResponse, data); err != nil {
			return types.NewError(err, types.ErrorCodeBadResponse, types.ErrOptionWithSkipRetry())
		}
		s.started = true
		// In the native format the entire block is forwarded, including
		// server-side tool calls that are hidden in Chat Completions.
		s.hasOutput = s.hasOutput || s.ResponseText.Len() > 0
		if block := claudeResponse.ContentBlock; block != nil {
			switch block.Type {
			case "tool_use", "server_tool_use", "mcp_tool_use":
				s.hasOutput = s.hasOutput || block.Name != ""
			case "redacted_thinking":
				s.hasOutput = s.hasOutput || block.Data != ""
			}
		}
	} else if info.RelayFormat == types.RelayFormatOpenAI {
		state, err := claudeToChatStreamState(info)
		if err != nil {
			return types.NewError(err, types.ErrorCodeBadResponseBody)
		}
		response, err := state.ConvertChunk(&claudeResponse)
		if err != nil {
			return types.NewError(err, types.ErrorCodeBadResponseBody)
		}

		if !FormatClaudeResponseInfo(&claudeResponse, response, s.ClaudeResponseInfo) {
			return nil
		}

		countClaudeStreamBillableTools(info, &claudeResponse)

		if response == nil {
			return nil
		}
		if err := helper.ObjectData(c, response); err != nil {
			return types.NewError(err, types.ErrorCodeBadResponse, types.ErrOptionWithSkipRetry())
		}
		s.started = true
		for _, choice := range response.Choices {
			delta := choice.Delta
			if delta.GetContentString() != "" || delta.GetReasoningContent() != "" || len(delta.ToolCalls) > 0 {
				s.hasOutput = true
			}
		}
	} else if info.RelayFormat == types.RelayFormatGemini {
		state, err := claudeToGeminiStreamState(info)
		if err != nil {
			return types.NewError(err, types.ErrorCodeBadResponseBody)
		}
		results, err := service.ConvertStreamResponseChunk(c, info, state, &claudeResponse)
		if err != nil {
			return types.NewError(err, types.ErrorCodeBadResponseBody)
		}
		if !FormatClaudeResponseInfo(&claudeResponse, nil, s.ClaudeResponseInfo) {
			return nil
		}
		countClaudeStreamBillableTools(info, &claudeResponse)
		return s.sendGeminiStreamResults(c, results)
	}
	return nil
}

func claudeToChatStreamState(info *relaycommon.RelayInfo) (*relayconvert.ClaudeToChatStreamState, error) {
	if info != nil && info.ClaudeToChatStreamState != nil {
		state, ok := info.ClaudeToChatStreamState.(*relayconvert.ClaudeToChatStreamState)
		if !ok || state == nil {
			return nil, fmt.Errorf("invalid Claude-to-Chat stream state %T", info.ClaudeToChatStreamState)
		}
		return state, nil
	}

	state := relayconvert.NewClaudeToChatStreamState()
	if info != nil {
		info.ClaudeToChatStreamState = state
	}
	return state, nil
}

func claudeToGeminiStreamState(info *relaycommon.RelayInfo) (*relayconvert.ResponseStreamState, error) {
	if info != nil && info.ChatToGeminiStreamState != nil {
		state, ok := info.ChatToGeminiStreamState.(*relayconvert.ResponseStreamState)
		if !ok || state == nil {
			return nil, fmt.Errorf("invalid Claude-to-Gemini stream state %T", info.ChatToGeminiStreamState)
		}
		return state, nil
	}

	state, err := relayconvert.NewResponseStreamState(types.RelayFormatClaude, types.RelayFormatGemini, relayconvert.ResponseStreamOptions{})
	if err != nil {
		return nil, err
	}
	if info != nil {
		info.ChatToGeminiStreamState = state
	}
	return state, nil
}

func (s *Stream) sendGeminiStreamResults(c *gin.Context, results []relayconvert.ResponseResult) *types.NewAPIError {
	for _, result := range results {
		geminiResponse, ok := result.Value.(*dto.GeminiChatResponse)
		if !ok {
			return types.NewError(fmt.Errorf("expected Gemini stream response, got %T", result.Value), types.ErrorCodeBadResponseBody)
		}
		if geminiResponse == nil {
			continue
		}
		data, err := common.Marshal(geminiResponse)
		if err != nil {
			return types.NewError(err, types.ErrorCodeBadResponseBody)
		}
		if err := helper.StringData(c, string(data)); err != nil {
			return types.NewError(err, types.ErrorCodeBadResponse, types.ErrOptionWithSkipRetry())
		}
		s.started = true
		for _, candidate := range geminiResponse.Candidates {
			if len(candidate.Content.Parts) > 0 {
				s.hasOutput = true
			}
		}
	}
	return nil
}

func countClaudeStreamBillableTools(info *relaycommon.RelayInfo, claudeResponse *dto.ClaudeResponse) {
	if claudeResponse == nil {
		return
	}
	if claudeResponse.Type == "content_block_start" && claudeResponse.ContentBlock != nil {
		countClaudeContentBlockTools(info, claudeResponse.ContentBlock)
	}
	if claudeResponse.Type == "message_delta" && claudeResponse.Usage != nil {
		// message_delta usage is cumulative, so the last report wins.
		recordClaudeServerToolUse(info, claudeResponse.Usage.ServerToolUse)
	}
}

// countClaudeContentBlockTools counts the billable tool calls of one content
// block. On a channel whose upstream prices search itself
// (WebSearchBillingKey), every web_search_tool_result that carries results
// bills one search: usage.server_tool_use replaces that count when reported,
// and it stands when a stream ends before message_delta.
func countClaudeContentBlockTools(info *relaycommon.RelayInfo, block *dto.ClaudeMediaMessage) {
	switch block.Type {
	case "tool_use":
		info.CountBillableToolCall(dto.BuildInCallToolUse, block.Name)
	case "web_search_tool_result":
		if _, delivered := block.Content.([]any); delivered && info.WebSearchBillingKey != "" {
			info.CountBillableToolCall(dto.BuildInCallWebSearchCall, "")
		}
	}
}

// recordClaudeServerToolUse bills the server tool requests Anthropic reports
// in usage.server_tool_use. Searches and fetches use the channel's own keys
// when its adaptor sets them; otherwise web_fetch, code_execution, and
// tool_search have no built-in price and bill only once an operator prices
// them.
func recordClaudeServerToolUse(info *relaycommon.RelayInfo, serverToolUse *dto.ClaudeServerToolUse) {
	if info == nil || serverToolUse == nil {
		return
	}
	for name, count := range map[string]int{
		cmp.Or(info.WebSearchBillingKey, dto.BuildInToolWebSearch): serverToolUse.WebSearchRequests,
		cmp.Or(info.WebFetchBillingKey, "web_fetch"):               serverToolUse.WebFetchRequests,
		"code_execution": serverToolUse.CodeExecutionRequests,
		"tool_search":    serverToolUse.ToolSearchRequests,
	} {
		if count > 0 {
			info.SetBillableToolCount(name, count)
		}
	}
}

// Finish handles a Claude or Bedrock stream exactly once. Once an event
// reaches the client, retrying would splice a second message into the first.
func (s *Stream) Finish(c *gin.Context, info *relaycommon.RelayInfo, streamErr *types.NewAPIError) (*dto.Usage, *types.NewAPIError) {
	if streamErr != nil {
		if info.StreamDiagnostic != nil {
			info.StreamDiagnostic.SetError(streamErr)
		}
		if info.StreamSession.Active() {
			completeClaudeStreamUsage(c, info, s.ClaudeResponseInfo)
			return nil, streamErr
		}
		if !s.started {
			return nil, streamErr
		}
		if !s.hasOutput {
			types.ErrOptionWithSkipRetry()(streamErr)
			return nil, streamErr
		}
		common.SetContextKey(c, constant.ContextKeyResponseStreamStatus, info.StreamStatus)
		if info.MainStreamMode() && info.RelayFormat == types.RelayFormatGemini {
			if info.StreamStatus != nil {
				info.StreamStatus.MarkFailed(string(streamErr.GetErrorCode()), string(streamErr.GetErrorType()), streamErr.StatusCode)
			}
			_ = helper.ObjectData(c, gin.H{"error": streamErr.ToOpenAIError(common.UpstreamAddresses(c)...)})
			helper.Done(c)
		} else {
			helper.StreamErrorData(c, info.RelayFormat, streamErr)
		}
		completeClaudeStreamUsage(c, info, s.ClaudeResponseInfo)
		return s.Usage, nil
	}
	completeClaudeStreamUsage(c, info, s.ClaudeResponseInfo)

	switch info.RelayFormat {
	case types.RelayFormatOpenAI:
		// 受管流未完成时不补发用量尾帧（与 OpenAI 路径一致，见 openai.HandleFinalResponse）。
		if info.ShouldIncludeUsage && !(info.StreamSession.Active() && !info.StreamSession.ProtocolComplete()) {
			openAIUsage := buildOpenAIStyleUsageFromClaudeUsage(s.Usage)
			response := helper.GenerateFinalUsageResponse(s.ResponseId, s.Created, info.UpstreamModelName, openAIUsage)
			err := helper.ObjectData(c, response)
			if err != nil {
				info.StreamSession.Fail("response_conversion_error", err)
				logger.LogLegacyStreamError(c, "send final response failed: "+err.Error())
			}
		}
		helper.Done(c)
	case types.RelayFormatGemini:
		state, err := claudeToGeminiStreamState(info)
		if err != nil {
			common.SysLog(common.LogText("error creating Gemini stream state: %s", err.Error()))
			break
		}
		results, err := service.FinalizeStreamResponse(c, info, state)
		if err != nil {
			common.SysLog(common.LogText("error finalizing Gemini stream response: %s", err.Error()))
			break
		}
		if sendErr := s.sendGeminiStreamResults(c, results); sendErr != nil {
			common.SysLog(common.LogText("send final Gemini stream response failed: %s", sendErr.Error()))
		}
	}
	return s.Usage, nil
}

// completeClaudeStreamUsage fills the usage a stream left unreported from the
// streamed content and finalizes its billing usage.
func completeClaudeStreamUsage(c *gin.Context, info *relaycommon.RelayInfo, claudeInfo *ClaudeResponseInfo) {
	// Claude input_tokens excludes cache reads and writes, so a fully cached
	// prompt reports zero input; the prompt is uncounted only when the total
	// with cache is zero as well. Zero output is uncounted only when content
	// was streamed, so a refusal before any output keeps its zeros.
	missingInputUsage := buildOpenAIStyleUsageFromClaudeUsage(claudeInfo.Usage).PromptTokens == 0
	missingOutputUsage := claudeInfo.Usage.CompletionTokens == 0 && claudeInfo.ResponseText.Len() > 0
	if !info.ClaudeStreamMainMode && info.ReceivedResponseCount == 0 {
		// 上游零响应：HTTP 200 进入了流式分支，但整段流一条 SSE 数据都没发过来
		// （连接挂起后断开 / 首字超时）。此时既没有 message_start 也没有任何输出，
		// 绝不能用请求体估算的输入 token 兜底计费——否则会对一个零输出的失败请求
		// 收取数百万 token 的费用。归零 usage，交由上层按失败/退款处理，
		// 与 Gemini 通道 (relay-gemini.go: ReceivedResponseCount>0 才估算) 行为对齐。
		claudeInfo.Usage.PromptTokens = 0
		claudeInfo.Usage.CompletionTokens = 0
		claudeInfo.Usage.TotalTokens = 0
	} else if missingInputUsage || missingOutputUsage || !claudeInfo.Done {
		if common.DebugEnabled {
			common.SysLog(common.LogText("claude response usage is not complete, maybe upstream error"))
		}
		// 只补缺失字段，不整份覆盖——保留 message_start 已拿到的 cache 字段
		var fallback *dto.Usage
		if info.ClaudeStreamMainMode {
			fallback = service.ResponseText2Usage(c, claudeInfo.ResponseText.String(), info.UpstreamModelName, info.GetEstimatePromptTokens())
		} else {
			fallback = service.ResponseText2UsageFromStream(c, claudeInfo.ResponseText.String(), info.UpstreamModelName, info.GetEstimatePromptTokens(), info.ReceivedResponseCount)
		}
		// Each tool_use block costs about 40 output tokens beyond its name and JSON
		// input (measured on Claude Haiku 4.5 and Sonnet 5 agent turns).
		fallback.CompletionTokens += claudeInfo.ToolUseCount * 40
		if missingOutputUsage ||
			(!claudeInfo.Done && fallback.CompletionTokens > claudeInfo.Usage.CompletionTokens) {
			claudeInfo.Usage.CompletionTokens = fallback.CompletionTokens
		}
		if missingInputUsage {
			claudeInfo.Usage.PromptTokens = fallback.PromptTokens
		}
		claudeInfo.Usage.TotalTokens = claudeInfo.Usage.PromptTokens + claudeInfo.Usage.CompletionTokens
	}
	if claudeInfo.Usage != nil {
		claudeInfo.Usage.UsageSemantic = "anthropic"
	}
	relayconvert.FinalizeClaudeStreamBillingUsage(claudeInfo)
	if info.ClaudeStreamMainMode {
		info.StreamFinalUsage = claudeInfo.Usage
	}
}

// buildFinalClaudeUsage 由内部累计的 dto.Usage 构造下游 message_delta 所需的 ClaudeUsage。
func buildFinalClaudeUsage(usage *dto.Usage) *dto.ClaudeUsage {
	if usage == nil {
		return &dto.ClaudeUsage{}
	}
	cacheCreation5m, cacheCreation1h := service.NormalizeCacheCreationSplit(
		usage.PromptTokensDetails.CachedCreationTokens,
		usage.ClaudeCacheCreation5mTokens,
		usage.ClaudeCacheCreation1hTokens,
	)
	claudeUsage := &dto.ClaudeUsage{
		InputTokens:                 usage.PromptTokens,
		OutputTokens:                usage.CompletionTokens,
		CacheReadInputTokens:        usage.PromptTokensDetails.CachedTokens,
		CacheCreationInputTokens:    usage.PromptTokensDetails.CachedCreationTokens,
		ClaudeCacheCreation5mTokens: cacheCreation5m,
		ClaudeCacheCreation1hTokens: cacheCreation1h,
	}
	if cacheCreation5m > 0 || cacheCreation1h > 0 {
		claudeUsage.CacheCreation = &dto.ClaudeCacheCreationUsage{
			Ephemeral5mInputTokens: cacheCreation5m,
			Ephemeral1hInputTokens: cacheCreation1h,
		}
	}
	return claudeUsage
}

// ClaudeStreamHandler 根据原生协议和请求内开关选择严格流式处理，否则走既有兼容解析路径。
// 参数 c：请求和下游响应上下文；resp：上游流式 HTTP 响应；info：渠道、输出格式及计费状态。
// 返回解析后的用量及中转错误；严格路径通过 outcome 记录已在流内发送的异常。
func ClaudeStreamHandler(c *gin.Context, resp *http.Response, info *relaycommon.RelayInfo) (*dto.Usage, *types.NewAPIError) {
	prepareClaudeMainStream(resp, info)
	if !info.ClaudeStreamMainMode && info.RelayFormat == types.RelayFormatClaude && info.UseStrictClaudeStream() {
		return strictClaudeStream(c, resp, info)
	}
	stream := NewStream(c, info)
	var err *types.NewAPIError
	helper.StreamScannerHandler(c, resp, info, func(data string, sr *helper.StreamResult) {
		err = stream.HandleData(c, info, data)
		if err != nil {
			sr.Stop(err)
		}
	})
	info.StreamStatus.RequireTerminal()
	return stream.Finish(c, info, err)
}

func HandleClaudeResponseData(c *gin.Context, info *relaycommon.RelayInfo, claudeInfo *ClaudeResponseInfo, httpResp *http.Response, data []byte) *types.NewAPIError {
	var claudeResponse dto.ClaudeResponse
	err := common.Unmarshal(data, &claudeResponse)
	if err != nil {
		return types.NewError(err, types.ErrorCodeBadResponseBody)
	}
	if claudeError := claudeResponse.GetClaudeError(); claudeError != nil && claudeError.Type != "" {
		return types.WithClaudeError(*claudeError, http.StatusInternalServerError)
	}
	info.ObserveResponseModel(claudeResponse.Model)
	maybeMarkClaudeRefusal(c, info, claudeResponse.StopReason)
	if claudeInfo.Usage == nil {
		claudeInfo.Usage = &dto.Usage{}
	}
	if claudeResponse.Usage != nil {
		claudeInfo.Usage.PromptTokens = claudeResponse.Usage.InputTokens
		claudeInfo.Usage.CompletionTokens = claudeResponse.Usage.OutputTokens
		claudeInfo.Usage.TotalTokens = claudeResponse.Usage.InputTokens + claudeResponse.Usage.OutputTokens
		claudeInfo.Usage.UsageSemantic = "anthropic"
		claudeInfo.Usage.BillingUsage = dto.CloneBillingUsage(claudeResponse.Usage.BillingUsage)
		if claudeInfo.Usage.BillingUsage == nil {
			claudeInfo.Usage.BillingUsage = dto.NewClaudeMessagesBillingUsage(claudeResponse.Usage)
		}
		claudeInfo.Usage.PromptTokensDetails.CachedTokens = claudeResponse.Usage.CacheReadInputTokens
		claudeInfo.Usage.PromptTokensDetails.CachedCreationTokens = claudeResponse.Usage.CacheCreationInputTokens
		claudeInfo.Usage.ClaudeCacheCreation5mTokens = claudeResponse.Usage.GetCacheCreation5mTokens()
		claudeInfo.Usage.ClaudeCacheCreation1hTokens = claudeResponse.Usage.GetCacheCreation1hTokens()
		claudeInfo.Usage.CompletionTokenDetails.ReasoningTokens = claudeResponse.Usage.GetThinkingTokens()
	}
	var responseData []byte
	switch info.RelayFormat {
	case types.RelayFormatOpenAI:
		openaiResponse := ResponseClaude2OpenAI(&claudeResponse)
		openaiResponse.Usage = buildOpenAIStyleUsageFromClaudeUsage(claudeInfo.Usage)
		responseData, err = common.Marshal(openaiResponse)
		if err != nil {
			return types.NewError(err, types.ErrorCodeBadResponseBody)
		}
	case types.RelayFormatOpenAIResponses:
		convertResult, err := service.ConvertResponse(c, info, types.RelayFormatOpenAIResponses, &claudeResponse)
		if err != nil {
			return types.NewError(err, types.ErrorCodeBadResponseBody)
		}
		responsesResponse, ok := convertResult.Value.(*dto.OpenAIResponsesResponse)
		if !ok {
			return types.NewError(fmt.Errorf("expected OpenAI Responses response, got %T", convertResult.Value), types.ErrorCodeBadResponseBody)
		}
		if responseID := helper.GetResponseID(c); responseID != "" {
			responsesResponse.ID = responseID
		}
		responseData, err = common.Marshal(responsesResponse)
		if err != nil {
			return types.NewError(err, types.ErrorCodeBadResponseBody)
		}
	case types.RelayFormatClaude:
		responseData = data
	case types.RelayFormatGemini:
		{
			convertResult, convertErr := service.ConvertResponse(c, info, types.RelayFormatGemini, &claudeResponse)
			if convertErr != nil {
				return types.NewError(convertErr, types.ErrorCodeBadResponseBody)
			}
			geminiResponse, ok := convertResult.Value.(*dto.GeminiChatResponse)
			if !ok {
				return types.NewError(fmt.Errorf("expected Gemini generateContent response, got %T", convertResult.Value), types.ErrorCodeBadResponseBody)
			}
			responseData, err = common.Marshal(geminiResponse)
			if err != nil {
				return types.NewError(err, types.ErrorCodeBadResponseBody)
			}
		}
	}

	for i := range claudeResponse.Content {
		countClaudeContentBlockTools(info, &claudeResponse.Content[i])
	}
	if claudeResponse.Usage != nil {
		recordClaudeServerToolUse(info, claudeResponse.Usage.ServerToolUse)
	}

	service.IOCopyBytesGracefully(c, httpResp, responseData)
	return nil
}

func ClaudeHandler(c *gin.Context, resp *http.Response, info *relaycommon.RelayInfo) (*dto.Usage, *types.NewAPIError) {
	defer service.CloseResponseBodyGracefully(resp)

	claudeInfo := &ClaudeResponseInfo{
		ResponseId:   helper.GetResponseID(c),
		Created:      common.GetTimestamp(),
		Model:        info.UpstreamModelName,
		ResponseText: strings.Builder{},
		Usage:        &dto.Usage{},
	}
	responseBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, types.NewError(err, types.ErrorCodeBadResponseBody)
	}
	logger.LogDebug(c, "responseBody: %s", responseBody)
	handleErr := HandleClaudeResponseData(c, info, claudeInfo, resp, responseBody)
	if handleErr != nil {
		return nil, handleErr
	}
	return claudeInfo.Usage, nil
}
