package claude

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/i18n"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// maxClaudeFrameBytes 与公共受管流共享 200 MiB 上限，覆盖单个 SSE 帧及累计工具参数。
const maxClaudeFrameBytes = relaycommon.MaxStreamFrameBytes

// errClaudeIncompleteFrame 表示读到 EOF 时仍残留没有空行结束的非空 SSE 帧。
var errClaudeIncompleteFrame = errors.New("incomplete SSE frame at end of response")

// errClaudeReplyStopped 表示回复插件已在严格流中拦停后续下游写出并发送终止错误帧。
var errClaudeReplyStopped = errors.New("stream stopped by reply plugin")

// claudeFrameRead 是读取工作者交给响应处理者的一帧数据或终止信号。
type claudeFrameRead struct {
	raw []byte // 包含原始分隔符的完整 SSE 帧副本；读取失败时为空。
	err error  // 读取/扫描异常或 EOF；为 nil 时处理 raw。
}

// claudeOpenBlock 保存当前尚未结束的内容块，工具参数在 block_stop 时才按完整 JSON 校验。
type claudeOpenBlock struct {
	kind, id, name, input string          // kind 为块类型；id/name 为工具标识；input 为起始块中的原始参数 JSON。
	arguments             strings.Builder // 逐段累积 partial_json，上限为 maxClaudeFrameBytes。
}

// claudeProtocol 是单个响应拥有的协议状态机，按消息与内容块顺序校验，不产生补齐成功事件。
type claudeProtocol struct {
	allowTruncatedTool bool
	truncatedTool      bool                     // A partial client tool requires a real max_tokens terminal.
	started, stop      bool                     // started 表示已接收合法 message_start；stop 表示已接收非空 stop_reason。
	stopReason         string                   // 上游已确认的停止原因，后续上游原因应与其一致。
	nextIndex          int                      // 下一内容块应使用的索引，从 0 递增。
	blocks             map[int]*claudeOpenBlock // 当前打开的内容块；正常结束时必须为空。
}

// claudeErrorDetail 提取上游 error.message 供私有诊断使用，缺失时使用通用原因。
// 参数 data：error 事件的原始 JSON 文本；返回有界原因，超过 2048 字节时保留前后各 1024 字节并加省略标记。
func claudeErrorDetail(data string) string {
	message := gjson.Get(data, "error.message").String()
	if message == "" {
		message = "upstream error event"
	}
	if len(message) > 2048 {
		message = message[:1024] + " ... " + message[len(message)-1024:]
	}
	return message
}

// claudeEOFReader distinguishes a real transport EOF from other errors: Scanner
// passes atEOF=true for both, so that flag alone cannot authorize a final frame.
type claudeEOFReader struct {
	io.Reader
	terminalErr error
}

// Read preserves the transport result and records its actual terminal error.
func (r *claudeEOFReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if err != nil {
		r.terminalErr = err
	}
	return n, err
}

// claudeFrameSplitter preserves complete frames; the optional EOF reader allows
// only an existing message_stop without its final blank separator at clean EOF.
type claudeFrameSplitter struct {
	framing       relaycommon.StreamFrameScanner // 当前未消费缓冲的行游标，支持混合换行及跨读取的 CRLF。
	eofReader     *claudeEOFReader
	terminalAtEOF bool
}

// Preserve SSE frames byte-for-byte, including CRLF and unknown SSE fields.
// Split 按空行切出完整 SSE 帧，并保留 CRLF、未知字段等原始字节。
// 接收者 s：增量扫描游标；参数 data：Scanner 当前未消费缓冲；atEOF：Scanner 不会再读取数据（也可能是读取错误）。
// 依次返回消费字节数、帧字节和错误；CR 后延续 LF 可单独返回且没有事件载荷。
// 实际 EOF 的完整 message_stop 可按开关接纳，其他非空残片仍报错，普通短读继续等待。
func (s *claudeFrameSplitter) Split(data []byte, atEOF bool) (int, []byte, error) {
	if end := s.framing.End(data); end > 0 {
		return end, data[:end], nil
	}
	if atEOF && len(bytes.TrimSpace(data)) > 0 {
		if s.eofReader != nil {
			if err := s.eofReader.terminalErr; err != nil && !errors.Is(err, io.EOF) {
				return 0, nil, err
			}
			if errors.Is(s.eofReader.terminalErr, io.EOF) {
				event, payload := relaycommon.StreamFramePayload(data)
				if (event == "" || event == "message_stop") && gjson.ValidBytes(payload) && gjson.GetBytes(payload, "type").String() == "message_stop" {
					s.terminalAtEOF = true
					return len(data), data, nil
				}
			}
		}
		return 0, nil, errClaudeIncompleteFrame
	}
	return 0, nil, nil
}

// claudeFramePayload 从原始 SSE 帧提取事件名与 data，多个 data 行以换行连接。
// 参数 raw：含分隔符的完整帧；返回 event、data 两个字符串，不修改 raw，透传仍使用原始字节。
func claudeFramePayload(raw []byte) (string, string) {
	event, data := relaycommon.StreamFramePayload(raw)
	return event, string(data)
}

// 返回值只是候选有效内容；调用方应在对应帧完整写出并刷新成功后才计入已交付内容。
// accept 校验已解析的 Claude 事件并推进消息/内容块状态，提取可供交付计量的候选内容。
// 接收者 s：本响应协议状态；参数 v：已解析的单个事件 JSON。
// 返回文本/思考/完整工具调用候选字符串及协议错误；ping、signature、元数据返回空串；未知扩展事件按兼容路径通过。
func (s *claudeProtocol) accept(v gjson.Result) (string, error) {
	kind := v.Get("type").String()
	switch kind {
	case "ping":
		return "", nil
	case "message_start":
		message := v.Get("message")
		if s.started || !message.IsObject() {
			return "", errors.New("invalid or duplicate message_start")
		}
		for _, key := range []string{"id", "model"} {
			value := message.Get(key)
			if value.Type != gjson.String || strings.TrimSpace(value.String()) == "" {
				return "", fmt.Errorf("invalid message_start message.%s", key)
			}
		}
		if message.Get("type").String() != "message" || message.Get("role").String() != "assistant" {
			return "", errors.New("invalid message_start message type or role")
		}
		// 内容由后续带索引的块事件承载；起始 content 应为空，避免绕过块校验及成功写出统计。
		content := message.Get("content")
		if !content.IsArray() || content.Get("#").Int() != 0 {
			return "", errors.New("message_start content must be an empty array")
		}
		s.started = true
	case "content_block_start":
		index := v.Get("index")
		if !s.started || s.stop || s.truncatedTool || index.Type != gjson.Number || index.Int() != int64(s.nextIndex) || index.Float() != float64(index.Int()) || !v.Get("content_block").IsObject() || len(s.blocks) > 0 {
			return "", errors.New("invalid content_block_start sequence")
		}
		b := v.Get("content_block")
		if b.Get("type").Type != gjson.String || b.Get("type").String() == "" {
			return "", errors.New("missing content block type")
		}
		block := &claudeOpenBlock{kind: b.Get("type").String(), id: b.Get("id").String(), name: b.Get("name").String(), input: b.Get("input").Raw}
		if (block.kind == "tool_use" || block.kind == "server_tool_use") && (block.id == "" || block.name == "") {
			return "", errors.New("missing tool identity")
		}
		s.blocks[s.nextIndex] = block
		s.nextIndex++
		if block.kind == "text" {
			if b.Get("text").Type != gjson.String {
				return "", errors.New("missing text block content")
			}
			return b.Get("text").String(), nil
		}
		if block.kind == "thinking" {
			if b.Get("thinking").Type != gjson.String {
				return "", errors.New("missing thinking block content")
			}
			return b.Get("thinking").String(), nil
		}
	case "content_block_delta", "content_block_stop":
		index := v.Get("index")
		if index.Type != gjson.Number || index.Float() != float64(index.Int()) {
			return "", errors.New("missing content block index")
		}
		b := s.blocks[int(index.Int())]
		if b == nil || s.stop {
			return "", errors.New("content event without matching open block")
		}
		if kind == "content_block_stop" {
			delete(s.blocks, int(index.Int()))
			if b.kind == "tool_use" || b.kind == "server_tool_use" {
				args := b.input
				if b.arguments.Len() > 0 {
					args = b.arguments.String()
				}
				if !gjson.Valid(args) || !gjson.Parse(args).IsObject() {
					if s.allowTruncatedTool && b.kind == "tool_use" && b.arguments.Len() > 0 && !gjson.Valid(args) {
						s.truncatedTool = true
						return "", nil
					}
					return "", errors.New("incomplete tool input JSON")
				}
				if b.id != "" && b.name != "" {
					return b.name + args, nil
				}
			}
			return "", nil
		}
		d := v.Get("delta")
		if !d.IsObject() || d.Get("type").Type != gjson.String || d.Get("type").String() == "" {
			return "", errors.New("missing block delta type")
		}
		switch d.Get("type").String() {
		case "text_delta":
			if b.kind != "text" || d.Get("text").Type != gjson.String {
				return "", errors.New("invalid text delta")
			}
			return d.Get("text").String(), nil
		case "thinking_delta":
			if b.kind != "thinking" || d.Get("thinking").Type != gjson.String {
				return "", errors.New("invalid thinking delta")
			}
			return d.Get("thinking").String(), nil
		case "input_json_delta":
			if (b.kind != "tool_use" && b.kind != "server_tool_use") || d.Get("partial_json").Type != gjson.String {
				return "", errors.New("invalid tool delta")
			}
			fragment := d.Get("partial_json").String()
			if b.arguments.Len()+len(fragment) > maxClaudeFrameBytes {
				return "", errors.New("tool input exceeds stream limit")
			}
			b.arguments.WriteString(fragment)
		case "signature_delta":
			if b.kind != "thinking" || d.Get("signature").Type != gjson.String {
				return "", errors.New("invalid signature delta")
			}
		}
	case "message_delta":
		if !s.started || len(s.blocks) > 0 || !v.Get("delta").IsObject() {
			return "", errors.New("invalid message_delta sequence")
		}
		reason := v.Get("delta.stop_reason")
		if reason.Exists() && reason.Type != gjson.Null && reason.Type != gjson.String {
			return "", errors.New("invalid stop reason")
		}
		if reason.Type == gjson.String && reason.String() != "" {
			if s.truncatedTool && reason.String() != "max_tokens" {
				return "", errors.New("incomplete tool input without max_tokens")
			}
			if s.stop && reason.String() != s.stopReason {
				return "", errors.New("conflicting stop reasons")
			}
			s.stop = true
			s.stopReason = reason.String()
		}
	case "message_stop":
		if !s.started || !s.stop || len(s.blocks) > 0 || (s.truncatedTool && s.stopReason != "max_tokens") {
			return "", errors.New("message_stop without complete message")
		}
	case "":
		return "", errors.New("event type is missing")
	}
	return "", nil
}

// mergeClaudeUsage 校验后合并上游累计用量，已出现字段覆盖旧值而非相加，缺失字段保持原值。
// 参数 evidence：已初始化的用量证据映射，成功时原地更新；usage：本事件用量节点，缺失/null 时跳过。
// 返回校验错误；各计数必须是 0 至 10 亿的整数，显式 0 保留，任一字段无效则本批字段均不写入。
func mergeClaudeUsage(evidence map[string]int, usage gjson.Result) error {
	if !usage.Exists() || usage.Type == gjson.Null {
		return nil
	}
	if !usage.IsObject() {
		return errors.New("usage must be an object")
	}
	updates := make(map[string]int, 8)
	for _, key := range []string{"input_tokens", "output_tokens", "output_tokens_details.thinking_tokens", "cache_read_input_tokens", "cache_creation_input_tokens", "cache_creation.ephemeral_5m_input_tokens", "cache_creation.ephemeral_1h_input_tokens", "server_tool_use.web_search_requests"} {
		value := usage.Get(key)
		if !value.Exists() {
			continue
		}
		var count int
		if err := common.UnmarshalJsonStr(value.Raw, &count); err != nil || value.Type != gjson.Number || count < 0 || count > 1_000_000_000 {
			return fmt.Errorf("invalid usage field %s", key)
		}
		updates[key] = count
	}
	for key, value := range updates {
		evidence[key] = value
	}
	return nil
}

// confirmedClaudeUsage 将已确认的 Anthropic 用量转换为统一 Usage 和 BillingUsage，保持两套计费口径一致。
// 参数 e：上游累计证据映射，缺失计数字段按 0 构造；返回新的用量对象。
// 缓存写入总量缺失但分时字段存在时，由 5 分钟和 1 小时字段合计，不额外估算正文。
func confirmedClaudeUsage(e map[string]int) *dto.Usage {
	cu := &dto.ClaudeUsage{InputTokens: e["input_tokens"], OutputTokens: e["output_tokens"], CacheReadInputTokens: e["cache_read_input_tokens"], CacheCreationInputTokens: e["cache_creation_input_tokens"]}
	five, fiveOK := e["cache_creation.ephemeral_5m_input_tokens"]
	hour, hourOK := e["cache_creation.ephemeral_1h_input_tokens"]
	if fiveOK || hourOK {
		cu.CacheCreation = &dto.ClaudeCacheCreationUsage{Ephemeral5mInputTokens: five, Ephemeral1hInputTokens: hour}
		cu.ClaudeCacheCreation5mTokens = five
		cu.ClaudeCacheCreation1hTokens = hour
		if _, ok := e["cache_creation_input_tokens"]; !ok {
			cu.CacheCreationInputTokens = five + hour
		}
	}
	if thinking, ok := e["output_tokens_details.thinking_tokens"]; ok {
		cu.OutputTokensDetails = &dto.ClaudeOutputTokensDetails{ThinkingTokens: thinking}
	}
	usage := &dto.Usage{PromptTokens: cu.InputTokens, CompletionTokens: cu.OutputTokens, TotalTokens: cu.InputTokens + cu.OutputTokens, UsageSemantic: "anthropic", BillingUsage: dto.NewClaudeMessagesBillingUsage(cu), ClaudeCacheCreation5mTokens: five, ClaudeCacheCreation1hTokens: hour}
	usage.PromptTokensDetails.CachedTokens = cu.CacheReadInputTokens
	usage.PromptTokensDetails.CachedCreationTokens = cu.CacheCreationInputTokens
	if thinking := cu.GetThinkingTokens(); thinking > 0 {
		usage.CompletionTokenDetails.ReasoningTokens = thinking
	}
	return usage
}

// validClaudeBillingSnapshot accepts only a supported original usage dialect
// with bounded counters. Invalid sidecars remain on the wire but never override
// the independently validated Claude counters used for settlement.
func validClaudeBillingSnapshot(node gjson.Result, billing *dto.BillingUsage) bool {
	if billing == nil || billing.Estimated || !node.IsObject() {
		return false
	}
	payloads := 0
	for _, present := range []bool{billing.OpenAIUsage != nil, billing.ClaudeUsage != nil, billing.GeminiUsageMetadata != nil} {
		if present {
			payloads++
		}
	}
	if payloads != 1 {
		return false
	}
	var payload, semantic string
	switch strings.ToLower(strings.TrimSpace(billing.Source)) {
	case dto.BillingUsageSourceOAIChat, dto.BillingUsageSourceOAIResponses:
		payload, semantic = "openai_usage", dto.BillingUsageSemanticOpenAI
	case dto.BillingUsageSourceClaudeMessages:
		payload, semantic = "claude_usage", dto.BillingUsageSemanticAnthropic
	case dto.BillingUsageSourceGeminiChat:
		payload, semantic = "gemini_usage_metadata", dto.BillingUsageSemanticGemini
	default:
		return false
	}
	if billing.Semantic != "" && !strings.EqualFold(strings.TrimSpace(billing.Semantic), semantic) {
		return false
	}
	remaining := 512
	if !node.Get(payload).IsObject() || !validClaudeBillingCounters(node.Get(payload), 0, &remaining) {
		return false
	}
	canonical, ok := billing.CanonicalUsage()
	return ok && canonical.UsageSemantic == semantic
}

// Original usage objects contain integer token/tool counters, with cost kept as
// provider metadata. Traversal is capped at 512 nodes, 128 entries per array and
// eight levels before canonicalization or cloning can amplify a large sidecar.
func validClaudeBillingCounters(node gjson.Result, depth int, remaining *int) bool {
	*remaining -= 1
	if depth > 8 || *remaining < 0 {
		return false
	}
	if node.Type == gjson.Number {
		return node.Float() >= 0 && node.Float() <= 1_000_000_000 && node.Float() == float64(node.Int())
	}
	valid := true
	if node.IsObject() || node.IsArray() {
		entries := 0
		node.ForEach(func(key, value gjson.Result) bool {
			entries++
			if node.IsArray() && entries > 128 {
				valid = false
				return false
			}
			if key.Str == "cost" || key.Str == "billing_usage" {
				*remaining -= 1
				valid = *remaining >= 0
				return valid
			}
			valid = validClaudeBillingCounters(value, depth+1, remaining)
			return valid
		})
	}
	return valid
}

// writeClaudeFrame 完整写入一帧并刷新下游，识别短写、刷新失败及取消，写入 panic 转为错误。
// 参数 c：下游请求及响应写入器；session：当前尝试的流式会话（可为空）；raw：待原样写出的完整帧；terminal：是否为允许在受管超时后写出的终止错误。
// 返回 err：写出结果；nil 仅表示服务器写入/刷新检查通过，不证明客户端应用已经读取。
func writeClaudeFrame(c *gin.Context, session *relaycommon.StreamSession, raw []byte, terminal bool) (err error) {
	var observer *relaycommon.StreamTerminationRecorder
	if value, ok := c.Get(relaycommon.StreamResponseCaptureKey); ok {
		if capture, ok := value.(*relaycommon.StreamResponseCapture); ok && capture != nil {
			observer = capture.Termination
		}
	}
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("downstream write panic: %v", r)
			observer.Observe("gateway", "panic", err)
		}
	}()
	if !terminal && session != nil && session.ReplyStopError() != nil {
		return errClaudeReplyStopped
	}
	if err = c.Request.Context().Err(); err != nil && !(terminal && service.IsRelayRequestTimeout(c)) {
		observer.ObserveContext()
		return err
	}
	helper.ExtendWriteDeadline(c)
	n, err := c.Writer.Write(raw)
	if !terminal && session != nil && session.ReplyStopError() != nil {
		return errClaudeReplyStopped
	}
	if err != nil {
		observer.Observe("downstream", "write", err)
		return err
	}
	if n != len(raw) {
		observer.Observe("downstream", "write", io.ErrShortWrite)
		return io.ErrShortWrite
	}
	// 优先通过 FlushError 获取刷新错误；只有普通 Flush 的写入器不提供传输确认，采集到字节不等于发送成功。
	var writer http.ResponseWriter = c.Writer
	// Gin 的 Flush 丢弃底层错误；逐层解除透明包装以调用 FlushError，但帧 Write 仍经过原写入器。
	for depth := 0; depth < 16; depth++ {
		if _, ok := writer.(interface{ FlushError() error }); ok {
			break
		}
		u, ok := writer.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			break
		}
		writer = u.Unwrap()
	}
	err = http.NewResponseController(writer).Flush()
	if !terminal && session != nil && session.ReplyStopError() != nil {
		return errClaudeReplyStopped
	}
	if err != nil && !errors.Is(err, http.ErrNotSupported) {
		observer.Observe("downstream", "flush", err)
		return err
	}
	if terminal && service.IsRelayRequestTimeout(c) {
		return nil
	}
	err = c.Request.Context().Err()
	if err != nil {
		observer.ObserveContext()
	}
	return err
}

// strictClaudeStream 统一负责原生 Claude SSE 读取、协议校验、下游交付、终止分类和用量选择，不补造成功结束事件。
// 参数 c：下游请求上下文；resp：交给专用解析器的上游响应；info：本请求状态、用量与采集器，新流程调用前已通过真实成功响应门控。
// 返回选定用量及 nil 中转错误；可写且非客户端断开的异常才尝试流内补发，调用者依 outcome 结算，控制器跳过重复处理。
func strictClaudeStream(c *gin.Context, resp *http.Response, info *relaycommon.RelayInfo) (*dto.Usage, *types.NewAPIError) {
	upstreamCompatibility := operation_setting.ClaudeStreamUpstreamCompatibilityEnabled()
	// 原生协议由本处理器唯一管理；禁用通用观察，解除透明读取包装，避免重复采集和终止。
	info.StreamSession.Disable()
	info.StreamProcessingOwner = relaycommon.StreamOwnerClaude
	if resp != nil {
		if body, ok := resp.Body.(interface{ UnwrapStream() io.ReadCloser }); ok {
			resp.Body = body.UnwrapStream()
		}
	}
	result := &relaycommon.StreamOutcome{SettlementState: "pending"} // 本请求唯一终止结果，随后交给结算阶段更新。
	result.Diagnostic.UsageEvidence = make(map[string]int)
	result.Diagnostic.UsagePhases = make(map[string]string)
	info.StreamResult = result
	info.StreamStatus = relaycommon.NewStreamStatus()
	common.SetContextKey(c, constant.ContextKeyResponseStreamStatus, info.StreamStatus)
	c.Set(relaycommon.StreamHandledKey, true)
	helper.SetEventStreamHeaders(c)
	if info.CaptureClaudeResponse() {
		if info.StreamDiagnostic == nil {
			info.StreamDiagnostic = relaycommon.NewStreamResponseCapture(1)
		}
		if resp != nil {
			info.StreamDiagnostic.Observe(resp)
		}
	}
	var observer *relaycommon.StreamTerminationRecorder
	if info.StreamDiagnostic != nil {
		observer = info.StreamDiagnostic.Termination
	}
	frames := make(chan claudeFrameRead, 1)                        // 单帧有界交接，避免慢下游使响应帧无限堆积。
	readerDone := make(chan struct{})                              // 读取工作者退出信号，返回 Gin 上下文前必须完成等待。
	stopReader, cancel := context.WithCancel(context.Background()) // 仅控制读取工作者，不改变下游取消原因。
	if resp == nil || resp.Body == nil {
		close(readerDone)
		frames <- claudeFrameRead{err: errors.New("missing upstream response body")}
		close(frames)
	} else {
		common.RelayCtxGo(stopReader, func() {
			defer close(readerDone)
			defer close(frames)
			defer func() {
				if r := recover(); r != nil {
					observer.Observe("gateway", "panic", fmt.Errorf("upstream reader panic: %v", r))
					select {
					case frames <- claudeFrameRead{err: fmt.Errorf("upstream reader panic: %v", r)}:
					case <-stopReader.Done():
					}
				}
			}()
			splitter := &claudeFrameSplitter{}
			var reader io.Reader = resp.Body
			if upstreamCompatibility {
				splitter.eofReader = &claudeEOFReader{Reader: reader}
				reader = splitter.eofReader
			}
			scanner := bufio.NewScanner(reader)
			scanner.Buffer(make([]byte, 4096), maxClaudeFrameBytes)
			scanner.Split(splitter.Split)
			for scanner.Scan() {
				raw := append([]byte(nil), scanner.Bytes()...)
				if splitter.terminalAtEOF {
					// The upstream supplied this terminal event. Complete only its SSE
					// delimiter so clients dispatch it; protocol.accept still validates
					// message_start, closed content blocks and a real stop_reason.
					if !bytes.HasSuffix(raw, []byte("\n")) {
						raw = append(raw, '\n')
					}
					raw = append(raw, '\n')
				}
				select {
				case frames <- claudeFrameRead{raw: raw}:
				case <-stopReader.Done():
					return
				}
			}
			err := scanner.Err()
			if err == nil {
				err = io.EOF
			}
			select {
			case frames <- claudeFrameRead{err: err}:
			case <-stopReader.Done():
			}
		})
	}
	// cleanup 取消读取、幂等关闭上游并等待工作者退出；无参数，快照和上下文归还前均可调用。
	bodyClosed := false // 避免显式清理与 defer 重复关闭上游响应体。
	cleanup := func() {
		cancel()
		if !bodyClosed && resp != nil && resp.Body != nil {
			bodyClosed = true
			captured, ok := resp.Body.(interface{ ObservesStreamTerminationClose() bool })
			if !ok || !captured.ObservesStreamTerminationClose() {
				observer.ObserveUpstreamClose("strict_cleanup")
			}
			_ = resp.Body.Close()
		}
		<-readerDone
	}
	defer cleanup()
	var idle *time.Timer
	var idleC <-chan time.Time
	idleDuration := time.Duration(constant.StreamingTimeout) * time.Second // 未由中间件管理超时时，使用既有秒级空闲超时。
	if !service.IsRelayTimeoutManaged(c) && idleDuration > 0 {
		idle = time.NewTimer(idleDuration)
		idleC = idle.C
		defer idle.Stop()
	}
	var ping *time.Ticker
	var pingC <-chan time.Time
	settings := operation_setting.GetGeneralSetting()
	if settings.PingIntervalEnabled && !info.DisablePing {
		interval := time.Duration(settings.PingIntervalSeconds) * time.Second
		if interval <= 0 {
			interval = helper.DefaultPingInterval
		}
		ping = time.NewTicker(interval)
		pingC = ping.C
		defer ping.Stop()
	}
	protocol := claudeProtocol{blocks: make(map[int]*claudeOpenBlock), allowTruncatedTool: true} // 仅由本响应处理循环推进。
	var originalBilling *dto.BillingUsage
	var originalBillingEvidence map[string]int
	reason := relaycommon.StreamEndReasonDone        // 首个确定的终止原因；清理取消不应覆盖已确认的上游错误。
	var endErr error                                 // 底层终止错误，只写入私有诊断。
	upstreamError := false                           // 上游已给出 error 时只透传，不另生成本地错误事件。
	errorDelivered := false                          // Only a complete downstream terminal write counts as delivered.
	protocolComplete := false                        // Upstream completion is independent of the downstream write result.
	var upstreamErrorFrame []byte                    // 保存上游 error 帧原始字节，供结束读取后原样写出。
	var errorLogFrame []byte                         // DTO 解码失败时独立保留明确错误帧，仅用于日志，不参与下游透传。
	outputUsageCurrent := false                      // 最近 message_delta 输出报告后尚无新内容块；显式 0 也算报告。
	estimatedOutput := 0                             // 已成功交付内容的估算输出 token 累计值。
	var outputEstimator service.StreamTokenEstimator // 仅消费成功写出并刷新后的内容；跨帧保留词类和权重，避免分批取整。
	var receivedEstimator service.StreamTokenEstimator
	receivedOutput := 0
	var deliveredTracker *relaycommon.StreamSession
	if info.FinishReply != nil {
		// 安装回复插件时，严格流不能按上游原文累计已交付估算；改为在底层刷新成功时按实际放行内容计量。
		deliveredTracker = relaycommon.NewStreamSession(types.RelayFormatClaude)
		var deliveredScanner relaycommon.StreamFrameScanner
		var deliveredBuf []byte
		info.OnReplyDelivered = func(chunk []byte) {
			if len(chunk) == 0 {
				return
			}
			deliveredBuf = append(deliveredBuf, chunk...)
			for {
				end := deliveredScanner.End(deliveredBuf)
				if end == 0 {
					break
				}
				frame := deliveredBuf[:end]
				deliveredBuf = deliveredBuf[end:]
				eventName, payload := relaycommon.StreamFramePayload(frame)
				if len(payload) == 0 || string(payload) == "[DONE]" || relaycommon.IsStreamErrorEvent(eventName, payload) {
					continue
				}
				deliveredTracker.CommitDelivery(payload)
				text := deliveredTracker.TakeDeliveredText()
				if strings.TrimSpace(text) != "" {
					result.EffectiveContent = true
				}
				if text != "" {
					estimatedOutput += outputEstimator.Add(info.UpstreamModelName, text)
				}
				if deliveredTracker.Snapshot().Effective {
					result.EffectiveContent = true
				}
			}
		}
		defer func() {
			info.OnReplyDelivered = nil
		}()
	}
loop:
	for {
		if stopErr := info.StreamSession.ReplyStopError(); stopErr != nil {
			endErr = stopErr
			reason = relaycommon.StreamEndReasonReplyStopped
			errorDelivered = info.StreamSession.ReplyErrorDelivered()
			break
		}
		// 已观察到的下游取消优先于队列中的后续帧，避免继续采用取消后的用量。
		if c.Request.Context().Err() != nil {
			observer.ObserveContext()
			endErr = c.Request.Context().Err()
			reason = relaycommon.StreamEndReasonClientGone
			if service.IsRelayRequestTimeout(c) {
				reason = relaycommon.StreamEndReasonTimeout
			}
			break
		}
		select {
		case <-c.Request.Context().Done():
			continue
		case <-idleC:
			observer.ObserveTimeout("idle_timeout", constant.StreamingTimeout)
			reason = relaycommon.StreamEndReasonTimeout
			endErr = context.DeadlineExceeded
			break loop
		case <-pingC:
			if err := writeClaudeFrame(c, info.StreamSession, []byte(": PING\n\n"), false); err != nil {
				if errors.Is(err, errClaudeReplyStopped) {
					reason = relaycommon.StreamEndReasonReplyStopped
					errorDelivered = info.StreamSession.ReplyErrorDelivered()
				} else {
					reason = relaycommon.StreamEndReasonClientGone
				}
				endErr = err
				break loop
			}
		case frame, ok := <-frames:
			if !ok {
				reason = "upstream_read_error"
				endErr = errors.New("upstream reader stopped unexpectedly")
				break loop
			}
			if frame.err != nil {
				observer.Observe("upstream", "read", frame.err)
				endErr = frame.err
				reason = "upstream_read_error"
				if errors.Is(frame.err, context.Canceled) && c.Request.Context().Err() != nil {
					reason = relaycommon.StreamEndReasonClientGone
				}
				if errors.Is(frame.err, io.EOF) || errors.Is(frame.err, errClaudeIncompleteFrame) {
					result.Diagnostic.ReadEOF = true
					reason = "upstream_incomplete"
					endErr = errors.New("upstream ended without a complete message_stop")
				}
				break loop
			}
			if idle != nil {
				if !idle.Stop() {
					select {
					case <-idle.C:
					default:
					}
				}
				idle.Reset(idleDuration)
			}
			event, data := claudeFramePayload(frame.raw)
			if event == "error" {
				upstreamError = true
				reason = "upstream_error"
				endErr = errors.New(claudeErrorDetail(data))
				upstreamErrorFrame = frame.raw
				break loop
			}
			if strings.TrimSpace(data) == "" {
				switch event {
				case "message_start", "content_block_start", "content_block_delta", "content_block_stop", "message_delta", "message_stop", "ping":
					reason = "upstream_protocol_error"
					endErr = errors.New("known SSE event has no JSON data")
					break loop
				}
				if err := writeClaudeFrame(c, info.StreamSession, frame.raw, false); err != nil {
					if errors.Is(err, errClaudeReplyStopped) {
						reason = relaycommon.StreamEndReasonReplyStopped
						errorDelivered = info.StreamSession.ReplyErrorDelivered()
					} else {
						reason = relaycommon.StreamEndReasonClientGone
					}
					endErr = err
					break loop
				}
				continue
			}
			var response dto.ClaudeResponse
			if err := common.UnmarshalJsonStr(data, &response); err != nil {
				reason = "upstream_json_error"
				endErr = err
				// 无关字段类型冲突不遮挡明确错误消息；保留原解析错误和终止响应。
				if gjson.Valid(data) && gjson.Get(data, "type").Str == "error" {
					errorLogFrame = frame.raw
				}
				break loop
			}
			v := gjson.Parse(data)
			if response.Type == "error" {
				upstreamError = true
				reason = "upstream_error"
				endErr = errors.New(claudeErrorDetail(data))
				upstreamErrorFrame = frame.raw
				break loop
			}
			if event != "" && event != response.Type {
				reason = "upstream_protocol_error"
				endErr = errors.New("SSE event and JSON type disagree")
				break loop
			}
			content, err := protocol.accept(v)
			if err != nil {
				reason = "upstream_protocol_error"
				endErr = err
				break loop
			}
			switch response.Type {
			case "content_block_start", "content_block_delta", "content_block_stop":
				// 用量报告只覆盖此前内容；后续内容块使它失去最终报告资格。
				outputUsageCurrent = false
			}
			usageNode := v.Get("usage")
			if response.Type == "message_start" {
				usageNode = v.Get("message.usage")
			}
			if response.Type == "message_start" || response.Type == "message_delta" {
				if err = mergeClaudeUsage(result.Diagnostic.UsageEvidence, usageNode); err != nil {
					reason = "upstream_json_error"
					endErr = err
					break loop
				}
				if response.Type == "message_delta" && usageNode.Get("output_tokens").Exists() {
					// 用量和 stop_reason 可分属不同 delta 且先后不限；显式 0 是报告，message_start 用量不是最终报告。
					outputUsageCurrent = true
				}
				for key := range result.Diagnostic.UsageEvidence {
					if usageNode.Get(key).Exists() {
						result.Diagnostic.UsagePhases[key] = response.Type
					}
				}
				if originalBilling != nil {
					for key, value := range result.Diagnostic.UsageEvidence {
						previous, exists := originalBillingEvidence[key]
						if usageNode.Get(key).Exists() && (!exists || previous != value) {
							// A later flat report supersedes a stale snapshot, including
							// an explicit zero. Do not guess cross-provider mappings.
							originalBilling = nil
							break
						}
					}
				}
				if usageNode.Get("billing_usage").Exists() {
					upstreamUsage := response.Usage
					if response.Type == "message_start" && response.Message != nil {
						upstreamUsage = response.Message.Usage
					}
					if upstreamUsage != nil && validClaudeBillingSnapshot(usageNode.Get("billing_usage"), upstreamUsage.BillingUsage) {
						// Reuse upstream's clone/selection without accumulating response
						// text or replacing strict explicit-zero evidence with >0 merges.
						billingInfo := &ClaudeResponseInfo{Usage: &dto.Usage{}}
						FormatClaudeResponseInfo(&response, nil, billingInfo)
						originalBilling = billingInfo.Usage.BillingUsage
						originalBillingEvidence = make(map[string]int, len(result.Diagnostic.UsageEvidence))
						for key, value := range result.Diagnostic.UsageEvidence {
							originalBillingEvidence[key] = value
						}
					}
				}
			}
			if response.StopReason != "" {
				maybeMarkClaudeRefusal(c, info, response.StopReason)
			}
			if response.Delta != nil && response.Delta.StopReason != nil {
				maybeMarkClaudeRefusal(c, info, *response.Delta.StopReason)
			}
			if response.Type == "message_stop" {
				protocolComplete = true
				result.Diagnostic.UsageFinal = outputUsageCurrent
			}
			info.ReceivedResponseCount++
			if response.Type != "ping" {
				info.SetFirstResponseTime()
			}
			if response.Type == "message_start" && response.Message != nil && response.Message.Model != "" {
				info.ObserveResponseModel(response.Message.Model)
				info.UpstreamModelName = response.Message.Model
			}
			if response.Type != "ping" {
				result.ReceivedResponse = true
				receivedContent := content
				switch response.Type {
				case "content_block_start":
					block := v.Get("content_block")
					if block.Get("type").String() == "tool_use" || block.Get("type").String() == "server_tool_use" {
						receivedContent = block.Get("name").String()
						if args := block.Get("input").Raw; args != "{}" {
							receivedContent += args
						}
					}
				case "content_block_delta":
					if v.Get("delta.type").String() == "input_json_delta" {
						receivedContent = v.Get("delta.partial_json").String()
					}
				case "content_block_stop":
					receivedContent = "" // 工具接收片段已逐次计入，不再累计完整参数。
				}
				receivedOutput += receivedEstimator.Add(info.UpstreamModelName, receivedContent)
			}
			raw := frame.raw
			if response.Type == "message_delta" && !shouldSkipClaudeMessageDeltaUsagePatch(info) {
				patched := patchClaudeMessageDeltaUsageData(data, buildFinalClaudeUsage(confirmedClaudeUsage(result.Diagnostic.UsageEvidence)))
				raw = []byte("event: message_delta\ndata: " + patched + "\n\n")
			}
			if err = writeClaudeFrame(c, info.StreamSession, raw, false); err != nil {
				if errors.Is(err, errClaudeReplyStopped) {
					reason = relaycommon.StreamEndReasonReplyStopped
					errorDelivered = info.StreamSession.ReplyErrorDelivered()
				} else {
					reason = relaycommon.StreamEndReasonClientGone
				}
				endErr = err
				break loop
			}
			countClaudeStreamBillableTools(info, &response)
			if info.FinishReply == nil {
				if strings.TrimSpace(content) != "" {
					result.EffectiveContent = true
				}
				if content != "" {
					estimatedOutput += outputEstimator.Add(info.UpstreamModelName, content)
				}
			}
			if response.Type == "message_stop" {
				break loop
			}
		}
	}
	if reason != relaycommon.StreamEndReasonClientGone && info.FinishReply != nil {
		// 先结束回复插件，释放尾帧或捕获 endStream 拦停/写错误，再固定终止状态与用量结算。
		info.FinishReply()
	}
	if stopErr := info.StreamSession.ReplyStopError(); stopErr != nil {
		reason = relaycommon.StreamEndReasonReplyStopped
		endErr = stopErr
		errorDelivered = info.StreamSession.ReplyErrorDelivered()
	} else if writeErr := info.StreamSession.ReplyWriteError(); writeErr != nil && reason == relaycommon.StreamEndReasonDone {
		reason = relaycommon.StreamEndReasonClientGone
		endErr = writeErr
	}
	// 中间件超时按上游超时处理，与用户取消区分；清理资源前先固定异常分类。
	switch reason {
	case "upstream_error":
		observer.Observe("upstream", "provider_error", endErr)
	case "upstream_json_error", "upstream_protocol_error":
		observer.Observe("upstream", "protocol", endErr)
	case "upstream_incomplete", "upstream_read_error":
		observer.Observe("upstream", "read", endErr)
	}
	if reason == relaycommon.StreamEndReasonClientGone && service.IsRelayRequestTimeout(c) {
		reason = relaycommon.StreamEndReasonTimeout
	}
	result.Failed = reason != relaycommon.StreamEndReasonDone
	result.ClientGone = reason == relaycommon.StreamEndReasonClientGone
	// 专用解析器已停用通用会话；上游异常和策略拒绝均保留诊断，不改变计费分类。
	rejectReason := common.GetContextKeyString(c, constant.ContextKeyAdminRejectReason)
	result.DiagnosticAvailable = info.UseStreamErrors() && (relaycommon.IsUpstreamStreamFailure(reason) || rejectReason != "")
	if endErr != nil {
		result.Diagnostic.Error = relaycommon.BoundedStreamDiagnosticError(endErr)
	}
	info.StreamStatus.SetEndReason(reason, nil)
	if result.Failed {
		info.StreamStatus.MarkFailed("", "", 0)
		if endErr != nil && !info.StreamStatus.HasErrors() {
			info.StreamStatus.RecordError(endErr.Error())
		}
	}
	var postDisconnectDrained bool
	var postDisconnectDrainCapturedUsage bool
	var postDisconnectDrainDurationMs int64
	if result.ClientGone && !service.IsRelayRequestTimeout(c) && (!outputUsageCurrent || len(result.Diagnostic.UsageEvidence) == 0) {
		nearTerminal := (len(protocol.blocks) == 0 && protocol.nextIndex > 0) || protocol.stop
		eligible := operation_setting.StreamUsageRecoveryEnabled() && (nearTerminal || protocol.started)
		if eligible {
			budget := time.Duration(operation_setting.DefaultPostDisconnectDrainShortTimeoutMs) * time.Millisecond
			if nearTerminal {
				budget = time.Duration(operation_setting.DefaultPostDisconnectDrainTimeoutMs) * time.Millisecond
			}
			if timeoutObs, ok := service.RelayTimeoutObserverFromContext(c); ok {
				if deadline, hasDeadline := timeoutObs.RelayTimeoutDeadline(); hasDeadline {
					remaining := time.Until(deadline)
					if remaining <= 0 {
						budget = 0
					} else if remaining < budget {
						budget = remaining
					}
				}
			}
			if budget > 0 && relaycommon.AcquirePostDisconnectDrainSlot(operation_setting.DefaultPostDisconnectDrainMaxConcurrent) {
				func() {
					defer relaycommon.ReleasePostDisconnectDrainSlot()
					defer func() {
						if r := recover(); r != nil {
							observer.Observe("gateway", "panic", fmt.Errorf("post-disconnect drain panic: %v", r))
						}
					}()
					drainStart := time.Now()
					timer := time.NewTimer(budget)
					defer timer.Stop()
					postDisconnectDrained = true
					totalBytes := 0
					for frameCount := 0; frameCount < relaycommon.MaxPostDisconnectDrainFrames; frameCount++ {
						if service.IsRelayRequestTimeout(c) {
							break
						}
						select {
						case <-timer.C:
							postDisconnectDrainDurationMs = time.Since(drainStart).Milliseconds()
							return
						case frame, ok := <-frames:
							if !ok || frame.err != nil {
								postDisconnectDrainDurationMs = time.Since(drainStart).Milliseconds()
								return
							}
							totalBytes += len(frame.raw)
							if totalBytes > relaycommon.MaxPostDisconnectDrainBytes {
								postDisconnectDrainDurationMs = time.Since(drainStart).Milliseconds()
								return
							}
							eventName, payload := relaycommon.StreamFramePayload(frame.raw)
							payload = bytes.TrimSpace(payload)
							if len(payload) == 0 {
								continue
							}
							if relaycommon.IsStreamErrorEvent(eventName, payload) || !gjson.ValidBytes(payload) {
								postDisconnectDrainDurationMs = time.Since(drainStart).Milliseconds()
								return
							}
							v := gjson.ParseBytes(payload)
							if !v.IsObject() {
								postDisconnectDrainDurationMs = time.Since(drainStart).Milliseconds()
								return
							}
							kind := v.Get("type").String()
							if kind == "message_delta" {
								usageNode := v.Get("usage")
								if mergeClaudeUsage(result.Diagnostic.UsageEvidence, usageNode) != nil {
									postDisconnectDrainDurationMs = time.Since(drainStart).Milliseconds()
									return
								}
								for key := range result.Diagnostic.UsageEvidence {
									if usageNode.Get(key).Exists() {
										result.Diagnostic.UsagePhases[key] = kind
									}
								}
								if originalBilling != nil {
									for key, value := range result.Diagnostic.UsageEvidence {
										previous, exists := originalBillingEvidence[key]
										if usageNode.Get(key).Exists() && (!exists || previous != value) {
											originalBilling = nil
											break
										}
									}
								}
								if usageNode.Get("output_tokens").Exists() {
									outputUsageCurrent = true
									postDisconnectDrainCapturedUsage = true
									postDisconnectDrainDurationMs = time.Since(drainStart).Milliseconds()
									return
								}
							} else if kind == "message_stop" {
								postDisconnectDrainDurationMs = time.Since(drainStart).Milliseconds()
								return
							}
						}
					}
					postDisconnectDrainDurationMs = time.Since(drainStart).Milliseconds()
				}()
			}
		}
	}
	// 先关闭上游再写终止错误，避免下游慢写继续拖延上游生成。
	cleanup()
	if result.Failed && !result.ClientGone {
		if len(upstreamErrorFrame) > 0 {
			errorLogFrame = upstreamErrorFrame
		}
		result.ErrorMessage = service.StreamFailureLogMessage(relaycommon.StreamSnapshot{ErrorFrame: errorLogFrame, Err: endErr}, common.UpstreamAddresses(c)...)
	}
	if info.StreamDiagnostic != nil {
		snapshot := info.StreamDiagnostic.Snapshot()
		result.Diagnostic.StreamResponseSnapshot = snapshot.StreamResponseSnapshot
		result.Diagnostic.Attempt = snapshot.Attempt
		result.Diagnostic.PreviousResponses = snapshot.PreviousResponses
		result.Diagnostic.OmittedResponses = snapshot.OmittedResponses
		result.Diagnostic.Termination = snapshot.Termination
	}
	result.Diagnostic.RejectReason = rejectReason
	result.Diagnostic.DeliveryEvidence = &relaycommon.StreamDeliveryEvidence{
		Accepted:                         info.StreamResponseGate.AllowsStream(),
		ReceivedResponse:                 result.ReceivedResponse,
		ProtocolComplete:                 protocolComplete,
		Effective:                        result.EffectiveContent,
		ErrorDelivered:                   errorDelivered,
		ReceivedOutputEstimate:           receivedOutput,
		DeliveredOutputEstimate:          estimatedOutput,
		PostDisconnectDrained:            postDisconnectDrained,
		PostDisconnectDrainCapturedUsage: postDisconnectDrainCapturedUsage,
		PostDisconnectDrainDurationMs:    postDisconnectDrainDurationMs,
	}
	if attempt := c.GetInt(relaycommon.StreamDiagnosticAttemptKey); attempt > 0 {
		result.Diagnostic.Attempt = attempt
	}
	result.ConfirmedUsage = len(result.Diagnostic.UsageEvidence) > 0
	result.UsageSource = result.SelectUsageSource()
	// 我方时限切断且没有有效交付：按用户的超时计费方式（service.StreamTimeoutSettlement）——charge 至少按主分支
	// 口径收（确认用量，否则估算输入与已接收输出），input 只收确认输入（否则估算输入）、输出 0，refund 不收。
	timedOutWithoutDelivery := result.UsageSource == "none" && reason == relaycommon.StreamEndReasonTimeout
	chargedTimeout, inputOnlyTimeout := false, false
	if timedOutWithoutDelivery {
		if source, inputOnly := service.StreamTimeoutSettlement(c, info, result.ConfirmedUsage); source != "" {
			result.UsageSource, chargedTimeout, inputOnlyTimeout = source, true, inputOnly
		}
	}
	evidence := result.Diagnostic.UsageEvidence
	if inputOnlyTimeout {
		evidence = service.StreamInputOnlyEvidence(evidence)
	}
	_, inputConfirmed := result.Diagnostic.UsageEvidence["input_tokens"]
	usage := &dto.Usage{UsageSemantic: "anthropic"}
	switch result.UsageSource {
	case "upstream":
		usage = confirmedClaudeUsage(evidence)
		keepOriginal := originalBilling != nil && !inputOnlyTimeout
		if keepOriginal {
			usage.BillingUsage = originalBilling
		}
		c.Set("claude_web_search_requests", result.Diagnostic.UsageEvidence["server_tool_use.web_search_requests"])
		if result.Failed && !keepOriginal && !inputConfirmed && !info.PriceData.UsePrice {
			// 中途结束时上游可能没报输入；缺字段不等于输入为 0，按估算输入补齐（显式 0 仍保留），与通用流一致。
			fillStrictEstimatedInput(usage, estimateStrictClaudePrompt(info))
			common.SetContextKey(c, constant.ContextKeyLocalCountTokens, true)
		}
	case "estimated":
		usage.PromptTokens = estimateStrictClaudePrompt(info)
		usage.CompletionTokens = estimatedOutput
		if result.ClientGone || chargedTimeout {
			usage.CompletionTokens = receivedOutput
		}
		if inputOnlyTimeout {
			usage.CompletionTokens = 0
		}
		usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
		usage.BillingUsage = dto.NewClaudeMessagesBillingUsage(buildFinalClaudeUsage(usage))
		usage.BillingUsage.Estimated = true
		result.Diagnostic.EstimatedUsage = map[string]int{"input_tokens": usage.PromptTokens, "output_tokens": usage.CompletionTokens}
		common.SetContextKey(c, constant.ContextKeyLocalCountTokens, true)
	}
	output := estimatedOutput
	if result.ClientGone || chargedTimeout {
		output = receivedOutput
	}
	if inputOnlyTimeout {
		output = 0
	}
	if result.Failed && !outputUsageCurrent {
		// 中途报错/断开/超时，且最近的输出报告不覆盖此后的内容（通常只有 message_start 的 1）：
		// 取确认值与已交付（断开时为已接收）估算的较大者。最后一段内容之后的 message_delta 用量
		// 是上游对全部内容的计数，流随后中断也照收。
		usage = service.SupplementStreamPartialOutput(c, info, usage, output, 0)
	} else {
		usage = service.SupplementStreamZeroOutput(c, info, usage, output, 0)
	}
	if timedOutWithoutDelivery && service.RelayTimeoutBillingMode(c) != service.NonStreamTimeoutBillingCharge {
		// 平台承担记录：refund 为输入＋已接收输出，input 为已接收输出（charge 由用户承担，不记）。
		input, inputEstimated := usage, !result.ConfirmedUsage || !inputConfirmed
		if !inputOnlyTimeout {
			input, inputEstimated = strictTimeoutInputUsage(info, result.Diagnostic.UsageEvidence, result.ConfirmedUsage)
		}
		if searches, ok := result.Diagnostic.UsageEvidence["server_tool_use.web_search_requests"]; ok {
			// 上游报告的搜索次数计入平台承担（不向只收输入或退款的用户收取附加费）。
			c.Set("claude_web_search_requests", searches)
		}
		service.NoteStreamTimeoutAbsorbed(c, info, input, inputEstimated, receivedOutput, inputOnlyTimeout)
	}
	// 在最终计费用量确定之后再写终止帧，仅在符合 Anthropic 官方流式状态机时前置标准 message_delta，
	// 绝不向 event: error 注入非标准字段。
	genericFailure := i18n.Translate(i18n.LangEn, i18n.MsgClaudeStreamFailed)
	canEmitDeltaPrefix := operation_setting.StreamUsageRecoveryEnabled() &&
		result.Failed && !result.ClientGone && result.UsageSource != "none" && usage != nil && usage.TotalTokens > 0 &&
		info.StreamResponseGate.AllowsStream() &&
		protocol.started && len(protocol.blocks) == 0
	var prefixDeltaFrame []byte
	if canEmitDeltaPrefix {
		prefixDeltaFrame, _ = service.BuildBilledErrorClaudeMessageDeltaFrame(usage)
	}
	writeStrictTerminal := func(terminalFrame []byte) {
		service.WriteRelayTerminalError(c, func() {
			if len(prefixDeltaFrame) > 0 {
				if err := writeClaudeFrame(c, info.StreamSession, prefixDeltaFrame, true); err != nil {
					return
				}
			}
			errorDelivered = writeClaudeFrame(c, info.StreamSession, terminalFrame, true) == nil
		})
	}
	if upstreamError && reason != relaycommon.StreamEndReasonReplyStopped {
		// 管理员配置的错误提示替换命中时，不再原样转发上游错误帧。
		_, upstreamPayload := relaycommon.StreamFramePayload(upstreamErrorFrame)
		if message, forward := service.PresentStreamTerminalMessage(c, upstreamPayload, genericFailure); forward {
			writeStrictTerminal(upstreamErrorFrame)
		} else {
			payload, _ := common.Marshal(map[string]any{"type": "error", "error": map[string]string{"type": "api_error", "message": message}})
			writeStrictTerminal([]byte("event: error\ndata: " + string(payload) + "\n\n"))
		}
	}
	if result.Failed && !result.ClientGone && !upstreamError && !errorDelivered && reason != relaycommon.StreamEndReasonReplyStopped && (c.Request.Context().Err() == nil || service.IsRelayRequestTimeout(c)) {
		// 即使内容块尚未关闭，也只发送官方格式 error，不伪造 stop_reason 或成功结束事件。
		// 我方时限切断时说明是超时（timeout_error 与带秒数的提示），不说成上游失败。
		fallback, timedOut := service.StreamTerminalFailureText(c)
		errorType := "api_error"
		if timedOut {
			errorType = "timeout_error"
		}
		message, _ := service.PresentStreamTerminalMessage(c, nil, fallback)
		payload, _ := common.Marshal(map[string]any{"type": "error", "error": map[string]string{"type": errorType, "message": message}})
		writeStrictTerminal([]byte("event: error\ndata: " + string(payload) + "\n\n"))
	}
	result.Diagnostic.DeliveryEvidence.ErrorDelivered = errorDelivered
	return usage, nil
}

// fillStrictEstimatedInput 把缺输入字段的确认用量按估算输入补齐，并同步嵌套的 Claude 计费对象。
func fillStrictEstimatedInput(usage *dto.Usage, prompt int) {
	usage.PromptTokens = prompt
	usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
	if billing := usage.BillingUsage; billing != nil && billing.ClaudeUsage != nil {
		billing.ClaudeUsage.InputTokens = usage.PromptTokens
	} else {
		// 全零证据时构造器不建计费对象；补上输入后按非零用量重建。
		usage.BillingUsage = dto.NewClaudeMessagesBillingUsage(buildFinalClaudeUsage(usage))
	}
	if usage.BillingUsage != nil {
		usage.BillingUsage.Estimated = true
	}
}

// strictTimeoutInputUsage 是我方超时流「只含输入」的用量（确认输入与确认缓存，缺输入字段或无确认证据时为估算输入），
// 供平台承担记录计价；estimated 表示输入是否来自估算。
func strictTimeoutInputUsage(info *relaycommon.RelayInfo, evidence map[string]int, confirmed bool) (*dto.Usage, bool) {
	if !confirmed {
		prompt := estimateStrictClaudePrompt(info)
		return &dto.Usage{PromptTokens: prompt, TotalTokens: prompt, UsageSemantic: "anthropic"}, true
	}
	usage := confirmedClaudeUsage(service.StreamInputOnlyEvidence(evidence))
	if _, ok := evidence["input_tokens"]; ok || info.PriceData.UsePrice {
		return usage, false
	}
	fillStrictEstimatedInput(usage, estimateStrictClaudePrompt(info))
	return usage, true
}

// estimateStrictClaudePrompt 按实际出站的 Claude 请求体估算输入 token（媒体沿用既有固定估算值，不访问外部资源）；
// 请求体不可读时退回请求入口的估算。
func estimateStrictClaudePrompt(info *relaycommon.RelayInfo) int {
	prompt := info.GetEstimatePromptTokens()
	storage := info.ClaudeRequestBody
	if storage == nil {
		return prompt
	}
	var request dto.ClaudeRequest
	if _, err := storage.Seek(0, io.SeekStart); err != nil {
		return prompt
	}
	if err := common.DecodeJson(storage, &request); err != nil {
		return prompt
	}
	meta := request.GetTokenCountMeta()
	prompt = service.EstimateTokenByModel(info.UpstreamModelName, meta.CombineText)
	for _, file := range meta.Files {
		switch file.FileType {
		case types.FileTypeImage:
			prompt += 520
		case types.FileTypeAudio:
			prompt += 256
		case types.FileTypeVideo:
			prompt += 8192
		default:
			prompt += 4096
		}
	}
	return prompt
}
