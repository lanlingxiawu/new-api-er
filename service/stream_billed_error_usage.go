package service

import (
	"strings"

	"github.com/QuantumNous/new-api/common"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// FormatBilledErrorOpenAIChatUsage builds a standard OpenAI Chat Completions usage object.
func FormatBilledErrorOpenAIChatUsage(u *dto.Usage) map[string]any {
	if u == nil {
		return nil
	}
	total := u.TotalTokens
	if total <= 0 {
		total = u.PromptTokens + u.CompletionTokens
	}
	out := map[string]any{
		"prompt_tokens":     u.PromptTokens,
		"completion_tokens": u.CompletionTokens,
		"total_tokens":      total,
	}
	promptDetails := map[string]any{}
	if u.PromptTokensDetails.CachedTokens > 0 {
		promptDetails["cached_tokens"] = u.PromptTokensDetails.CachedTokens
	}
	if u.PromptTokensDetails.AudioTokens > 0 {
		promptDetails["audio_tokens"] = u.PromptTokensDetails.AudioTokens
	}
	if u.PromptTokensDetails.TextTokens > 0 {
		promptDetails["text_tokens"] = u.PromptTokensDetails.TextTokens
	}
	if u.PromptTokensDetails.ImageTokens > 0 {
		promptDetails["image_tokens"] = u.PromptTokensDetails.ImageTokens
	}
	if len(promptDetails) > 0 {
		out["prompt_tokens_details"] = promptDetails
	}
	completionDetails := map[string]any{}
	if u.CompletionTokenDetails.ReasoningTokens > 0 {
		completionDetails["reasoning_tokens"] = u.CompletionTokenDetails.ReasoningTokens
	}
	if u.CompletionTokenDetails.AudioTokens > 0 {
		completionDetails["audio_tokens"] = u.CompletionTokenDetails.AudioTokens
	}
	if u.CompletionTokenDetails.TextTokens > 0 {
		completionDetails["text_tokens"] = u.CompletionTokenDetails.TextTokens
	}
	if u.CompletionTokenDetails.ImageTokens > 0 {
		completionDetails["image_tokens"] = u.CompletionTokenDetails.ImageTokens
	}
	if len(completionDetails) > 0 {
		out["completion_tokens_details"] = completionDetails
	}
	return out
}

// FormatBilledErrorOpenAIResponsesUsage builds a standard OpenAI Responses API usage object.
func FormatBilledErrorOpenAIResponsesUsage(u *dto.Usage) map[string]any {
	if u == nil {
		return nil
	}
	total := u.TotalTokens
	if total <= 0 {
		total = u.PromptTokens + u.CompletionTokens
	}
	out := map[string]any{
		"input_tokens":  u.PromptTokens,
		"output_tokens": u.CompletionTokens,
		"total_tokens":  total,
	}
	if u.PromptTokensDetails.CachedTokens > 0 {
		out["input_tokens_details"] = map[string]any{
			"cached_tokens": u.PromptTokensDetails.CachedTokens,
		}
	}
	if u.CompletionTokenDetails.ReasoningTokens > 0 {
		out["output_tokens_details"] = map[string]any{
			"reasoning_tokens": u.CompletionTokenDetails.ReasoningTokens,
		}
	}
	return out
}

// FormatBilledErrorClaudeUsage builds a standard Anthropic Messages API usage object.
func FormatBilledErrorClaudeUsage(u *dto.Usage) map[string]any {
	if u == nil {
		return nil
	}
	out := map[string]any{
		"input_tokens":  u.PromptTokens,
		"output_tokens": u.CompletionTokens,
	}
	if u.PromptTokensDetails.CachedTokens > 0 {
		out["cache_read_input_tokens"] = u.PromptTokensDetails.CachedTokens
	}
	if u.PromptTokensDetails.CachedCreationTokens > 0 {
		out["cache_creation_input_tokens"] = u.PromptTokensDetails.CachedCreationTokens
	}
	c5m, c1h := NormalizeCacheCreationSplit(
		u.PromptTokensDetails.CachedCreationTokens,
		u.ClaudeCacheCreation5mTokens,
		u.ClaudeCacheCreation1hTokens,
	)
	if c5m > 0 || c1h > 0 {
		out["cache_creation"] = map[string]any{
			"ephemeral_5m_input_tokens": c5m,
			"ephemeral_1h_input_tokens": c1h,
		}
	}
	return out
}

// FormatBilledErrorGeminiUsageMetadata builds a standard Google Gemini usageMetadata object,
// separating thoughtsTokenCount from candidatesTokenCount per the official Gemini API schema.
func FormatBilledErrorGeminiUsageMetadata(u *dto.Usage) map[string]any {
	if u == nil {
		return nil
	}
	reasoning := u.CompletionTokenDetails.ReasoningTokens
	candidates := u.CompletionTokens
	if reasoning > 0 && reasoning <= candidates {
		candidates -= reasoning
	}
	total := u.TotalTokens
	if total <= 0 {
		total = u.PromptTokens + u.CompletionTokens
	}
	out := map[string]any{
		"promptTokenCount":     u.PromptTokens,
		"candidatesTokenCount": candidates,
		"totalTokenCount":      total,
	}
	if u.PromptTokensDetails.CachedTokens > 0 {
		out["cachedContentTokenCount"] = u.PromptTokensDetails.CachedTokens
	}
	if reasoning > 0 {
		out["thoughtsTokenCount"] = reasoning
	}
	return out
}

// BuildBilledErrorClaudeMessageDeltaFrame builds a standard Anthropic message_delta SSE frame
// without fabricating stop_reason. Callers must only emit it when message_start has been sent
// and no content block is currently open.
func BuildBilledErrorClaudeMessageDeltaFrame(settledUsage *dto.Usage) ([]byte, bool) {
	if settledUsage == nil || settledUsage.TotalTokens <= 0 {
		return nil, false
	}
	encoded, err := common.Marshal(map[string]any{
		"type":  "message_delta",
		"delta": map[string]any{},
		"usage": FormatBilledErrorClaudeUsage(settledUsage),
	})
	if err != nil {
		return nil, false
	}
	return []byte("event: message_delta\ndata: " + string(encoded) + "\n\n"), true
}

func buildResponsesErrorPrefixFrame(c *gin.Context, errorCode, errorMessage string) []byte {
	code := strings.TrimSpace(errorCode)
	if code == "" {
		code = operation_setting.RelayStreamErrorCode
	}
	payload, err := common.Marshal(map[string]any{
		"type":    "error",
		"code":    code,
		"message": errorMessage,
		"param":   "",
	})
	if err != nil {
		return nil
	}
	return []byte("event: error\ndata: " + string(payload) + "\n\n")
}

func buildResponsesFailedTerminalFrame(
	c *gin.Context,
	info *relaycommon.RelayInfo,
	settledUsage *dto.Usage,
	modelName string,
	errorCode string,
	errorMessage string,
) []byte {
	respID := "resp_" + c.GetString(common.RequestIdKey)
	if strings.HasSuffix(respID, "_") {
		respID = "resp_stream"
	}
	respObj := map[string]any{
		"id":     respID,
		"object": "response",
		"status": "failed",
		"model":  modelName,
		"error": map[string]any{
			"code":    errorCode,
			"message": errorMessage,
		},
	}
	if settledUsage != nil && settledUsage.TotalTokens > 0 {
		respObj["usage"] = FormatBilledErrorOpenAIResponsesUsage(settledUsage)
	}
	failedPayload := map[string]any{
		"type":     "response.failed",
		"response": respObj,
	}
	encoded, err := common.Marshal(failedPayload)
	if err != nil {
		return nil
	}
	return []byte("event: response.failed\ndata: " + string(encoded) + "\n\n")
}

// stripUsageFromUnbilledErrorFrame removes leaked provider usage fields when a
// failed stream was waived/refunded (non-billable) under stream_usage_setting.
func stripUsageFromUnbilledErrorFrame(originalFrame, originalPayload []byte) ([]byte, bool) {
	if len(originalPayload) == 0 {
		return nil, false
	}
	parsed := gjson.ParseBytes(originalPayload)
	if !parsed.Get("response.usage").Exists() && !parsed.Get("usage").Exists() && !parsed.Get("usageMetadata").Exists() {
		return nil, false
	}
	var obj map[string]any
	if err := common.Unmarshal(originalPayload, &obj); err != nil || obj == nil {
		return nil, false
	}
	changed := false
	if respObj, ok := obj["response"].(map[string]any); ok && respObj != nil {
		if _, exists := respObj["usage"]; exists {
			delete(respObj, "usage")
			obj["response"] = respObj
			changed = true
		}
	}
	if _, exists := obj["usage"]; exists {
		delete(obj, "usage")
		changed = true
	}
	if _, exists := obj["usageMetadata"]; exists {
		delete(obj, "usageMetadata")
		changed = true
	}
	if !changed {
		return nil, false
	}
	encoded, err := common.Marshal(obj)
	if err != nil {
		return nil, false
	}
	eventName := "error"
	if len(originalFrame) > 0 {
		if parsedEvent, _ := relaycommon.StreamFramePayload(originalFrame); parsedEvent != "" {
			eventName = parsedEvent
		}
	} else if kind, ok := obj["type"].(string); ok && strings.HasPrefix(kind, "response.") {
		eventName = kind
	}
	return []byte("event: " + eventName + "\ndata: " + string(encoded) + "\n\n"), true
}

// BuildBilledErrorTerminalFrames emits only protocol-standard SSE frames when
// stream_usage_setting.enabled is true and the failed stream actually incurred billing.
// Never injects non-standard fields onto protocol error objects.
func BuildBilledErrorTerminalFrames(
	c *gin.Context,
	info *relaycommon.RelayInfo,
	settledUsage *dto.Usage,
	usageSource string,
	defaultFrame []byte,
	originalFrame []byte,
	originalPayload []byte,
	forwardUpstream bool,
	timedOut bool,
	errorCode string,
	errorMessage string,
) (prefixFrame []byte, terminalFrame []byte, useSDKPayload bool) {
	defaultTerminal := func() ([]byte, []byte, bool) {
		if len(originalFrame) > 0 {
			return nil, originalFrame, false
		}
		if len(originalPayload) > 0 {
			return nil, nil, true
		}
		return nil, defaultFrame, false
	}

	modelName := ""
	if info != nil {
		modelName = info.OriginModelName
		if modelName == "" && info.ChannelMeta != nil {
			modelName = info.UpstreamModelName
		}
	}
	crossProtocolResponses := info != nil &&
		info.RelayFormat == types.RelayFormatOpenAIResponses &&
		info.GetFinalRequestRelayFormat() != types.RelayFormatOpenAIResponses

	billable := operation_setting.StreamUsageRecoveryEnabled() &&
		settledUsage != nil && settledUsage.TotalTokens > 0 && usageSource != "none" &&
		info.RelayFormat != types.RelayFormatOpenAIRealtime
	if !billable {
		if crossProtocolResponses {
			errPrefix := defaultFrame
			if built := buildResponsesErrorPrefixFrame(c, errorCode, errorMessage); len(built) > 0 {
				errPrefix = built
			}
			if failed := buildResponsesFailedTerminalFrame(c, info, nil, modelName, errorCode, errorMessage); len(failed) > 0 {
				return errPrefix, failed, false
			}
		}
		if operation_setting.StreamUsageRecoveryEnabled() && forwardUpstream && !timedOut {
			if stripped, ok := stripUsageFromUnbilledErrorFrame(originalFrame, originalPayload); ok {
				return nil, stripped, false
			}
		}
		return defaultTerminal()
	}

	responseID := "chatcmpl-" + c.GetString(common.RequestIdKey)
	if strings.HasSuffix(responseID, "-") {
		responseID = "chatcmpl-stream"
	}

	switch info.RelayFormat {
	case types.RelayFormatOpenAI:
		// OpenAI Chat Completions spec: only emit the empty-choices usage chunk
		// when the client opted into usage chunks (stream_options.include_usage).
		if !info.ShouldIncludeUsage {
			return defaultTerminal()
		}
		chunkBytes, err := common.Marshal(map[string]any{
			"id":      responseID,
			"object":  "chat.completion.chunk",
			"created": common.GetTimestamp(),
			"model":   modelName,
			"choices": []any{},
			"usage":   FormatBilledErrorOpenAIChatUsage(settledUsage),
		})
		if err == nil {
			prefixFrame = []byte("data: " + string(chunkBytes) + "\n\n")
		}
		if len(originalFrame) > 0 {
			return prefixFrame, originalFrame, false
		}
		if len(originalPayload) > 0 {
			return prefixFrame, nil, true
		}
		return prefixFrame, defaultFrame, false

	case types.RelayFormatOpenAIResponses:
		// OpenAI Responses API spec: terminal failure event is event: response.failed
		// with response.status="failed", response.error, and response.usage.
		if !crossProtocolResponses && forwardUpstream && !timedOut && len(originalPayload) > 0 {
			var obj map[string]any
			if common.Unmarshal(originalPayload, &obj) == nil && obj["type"] == "response.failed" {
				respObj, _ := obj["response"].(map[string]any)
				if respObj == nil {
					respObj = map[string]any{"status": "failed"}
				}
				respObj["usage"] = FormatBilledErrorOpenAIResponsesUsage(settledUsage)
				obj["response"] = respObj
				if encoded, err := common.Marshal(obj); err == nil {
					return nil, []byte("event: response.failed\ndata: " + string(encoded) + "\n\n"), false
				}
			}
		}
		if crossProtocolResponses {
			prefixFrame = defaultFrame
			if built := buildResponsesErrorPrefixFrame(c, errorCode, errorMessage); len(built) > 0 {
				prefixFrame = built
			}
		}
		if failed := buildResponsesFailedTerminalFrame(c, info, settledUsage, modelName, errorCode, errorMessage); len(failed) > 0 {
			return prefixFrame, failed, false
		}
		return prefixFrame, defaultFrame, false

	case types.RelayFormatClaude:
		// Anthropic Messages API spec: message_delta is only valid after message_start
		// and when no content block is open; event: error never carries custom fields.
		if info.StreamSession != nil && info.StreamSession.CanEmitClaudeMessageDelta() {
			if deltaFrame, ok := BuildBilledErrorClaudeMessageDeltaFrame(settledUsage); ok {
				if len(originalFrame) > 0 {
					return deltaFrame, originalFrame, false
				}
				if len(originalPayload) > 0 {
					return deltaFrame, nil, true
				}
				return deltaFrame, defaultFrame, false
			}
		}
		return defaultTerminal()

	case types.RelayFormatGemini:
		// Google Gemini GenerateContentResponse spec: candidates is optional,
		// so a chunk carrying usageMetadata followed by standard RPC error is valid.
		chunkBytes, err := common.Marshal(map[string]any{
			"usageMetadata": FormatBilledErrorGeminiUsageMetadata(settledUsage),
		})
		if err == nil {
			prefixFrame = []byte("data: " + string(chunkBytes) + "\n\n")
		}
		if len(originalFrame) > 0 {
			return prefixFrame, originalFrame, false
		}
		if len(originalPayload) > 0 {
			return prefixFrame, nil, true
		}
		return prefixFrame, defaultFrame, false
	}

	return defaultTerminal()
}
