package aws

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/relay/channel"
	"github.com/QuantumNous/new-api/relay/channel/claude"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	"github.com/pkg/errors"

	"github.com/QuantumNous/new-api/setting/model_setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	bedrockruntimeTypes "github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
	"github.com/aws/smithy-go"
	"github.com/aws/smithy-go/auth/bearer"
)

// getAwsErrorStatusCode extracts HTTP status code from AWS SDK error
func getAwsErrorStatusCode(err error) int {
	// Check for HTTP response error which contains status code
	var httpErr interface{ HTTPStatusCode() int }
	if errors.As(err, &httpErr) {
		return httpErr.HTTPStatusCode()
	}
	// Default to 500 if we can't determine the status code
	return http.StatusInternalServerError
}

func newAwsInvokeContext(parent context.Context, managed bool) (context.Context, context.CancelFunc) {
	if !managed && common.RelayTimeout > 0 {
		return context.WithTimeout(parent, time.Duration(common.RelayTimeout)*time.Second)
	}
	return context.WithCancel(parent)
}

func newAwsDrainableInvokeContext(c *gin.Context, requestContext context.Context) (context.Context, context.CancelFunc) {
	base := context.WithoutCancel(service.RelayResponseTraceContext(c, requestContext))
	if service.IsRelayTimeoutManaged(c) {
		// 不把调用当时的截止时间钉死。首字节之后响应计时会停止或顺延，这里跟着重读。
		ctx, cancel := context.WithCancelCause(base)
		stopWatch := service.WatchRelayTimeoutCancel(c, requestContext, func() {
			cancel(context.DeadlineExceeded)
		})
		var once sync.Once
		return ctx, func() {
			once.Do(func() {
				stopWatch()
				cancel(context.Canceled)
			})
		}
	}
	if common.RelayTimeout > 0 {
		return context.WithTimeout(base, time.Duration(common.RelayTimeout)*time.Second)
	}
	return context.WithCancel(base)
}

// awsOnEventDequeued 在事件已经从 SDK 通道取出、尚未判断客户端是否断开时运行。
// 生产路径保持 nil。测试用它卡住“取出 usage 帧的同一步客户端已断开”这个窗口。
var awsOnEventDequeued func()

func newAwsInvokeError(requestContext context.Context, err error, operation string) *types.NewAPIError {
	options := make([]types.NewAPIErrorOptions, 0, 1)
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		options = append(options, types.ErrOptionWithUpstreamMessage(apiErr.ErrorMessage()))
	}
	if requestContext.Err() != nil {
		options = append(options, types.ErrOptionWithSkipRetry())
	}
	return types.NewOpenAIError(
		errors.Wrap(err, operation),
		types.ErrorCodeAwsInvokeError,
		getAwsErrorStatusCode(err),
		options...,
	)
}

// markAwsStreamResponseError 识别 SDK 在交回流之前报告的响应解码错误，防止落入控制器的本地未知错误分支。
// 参数 info 为本次中转尝试，err 为 SDK 原始错误；必须已有真实上游交换，非流式及本地配置/序列化错误不标记。
func markAwsStreamResponseError(info *relaycommon.RelayInfo, err error) {
	if !info.StreamSession.Active() || !info.StreamSession.Snapshot().UpstreamStarted {
		return
	}
	var decodeErr *smithy.DeserializationError
	if errors.As(err, &decodeErr) {
		// 沿用原控制器失败收口的计费标签；只补充明确的响应错误来源。
		info.StreamSession.Fail("upstream_read_error", err)
	}
}

// newAwsClient 按渠道代理、区域和认证配置构建 Bedrock SDK 客户端，并在 SDK 解码前采集原始响应。
// 参数 c：当前请求及超时上下文；info：AWS 渠道配置和本次尝试的采集器。
// 返回 SDK 客户端及初始化错误；复用既有 HTTP 连接池，不采集请求头或请求体。
func newAwsClient(c *gin.Context, info *relaycommon.RelayInfo) (*bedrockruntime.Client, error) {
	httpClient, err := service.GetHttpClientWithProxySettings(info.ChannelSetting.Proxy, info.ChannelSetting)
	if err != nil {
		return nil, fmt.Errorf("new proxy http client failed: %w", err)
	}
	httpClient = service.RelayHTTPClient(c, httpClient)
	// 保留 SDK 原有解码与计费，仅包装 HTTP 读取以观察解码前的二进制/JSON 响应字节。
	diagnosticClient := relaycommon.StreamDiagnosticHTTPClient{Client: httpClient, Capture: info.StreamDiagnostic, Stream: info.StreamSession}
	sdkHTTPClient := awsRequestBodyHTTPClient{Client: diagnosticClient}

	awsSecret := strings.Split(info.ApiKey, "|")
	var client *bedrockruntime.Client
	switch len(awsSecret) {
	case 2:
		apiKey := awsSecret[0]
		region := awsSecret[1]
		client = bedrockruntime.New(bedrockruntime.Options{
			Region:                  region,
			BearerAuthTokenProvider: bearer.StaticTokenProvider{Token: bearer.Token{Value: apiKey}},
			HTTPClient:              sdkHTTPClient,
		})
	case 3:
		ak := awsSecret[0]
		sk := awsSecret[1]
		region := awsSecret[2]
		client = bedrockruntime.New(bedrockruntime.Options{
			Region:      region,
			Credentials: aws.NewCredentialsCache(credentials.NewStaticCredentialsProvider(ak, sk, "")),
			HTTPClient:  sdkHTTPClient,
		})
	default:
		return nil, errors.New("invalid aws secret key")
	}

	return client, nil
}

func doAwsClientRequest(c *gin.Context, info *relaycommon.RelayInfo, a *Adaptor, requestBody io.Reader) (any, error) {
	awsCli, err := newAwsClient(c, info)
	if err != nil {
		return nil, types.NewError(err, types.ErrorCodeChannelAwsClientError)
	}
	a.AwsClient = awsCli

	// 获取对应的AWS模型ID
	awsModelId := getAwsModelID(info.UpstreamModelName)

	awsRegionPrefix := getAwsRegionPrefix(awsCli.Options().Region)
	canCrossRegion := awsModelCanCrossRegion(awsModelId, awsRegionPrefix)
	if canCrossRegion {
		awsModelId = awsModelCrossRegion(awsModelId, awsRegionPrefix)
	}

	// init empty request.header
	requestHeader := http.Header{}
	a.SetupRequestHeader(c, &requestHeader, info)
	headerOverride, err := channel.ResolveHeaderOverride(info, c)
	if err != nil {
		return nil, err
	}
	for key, value := range headerOverride {
		requestHeader.Set(key, value)
	}

	if isNovaModel(awsModelId) {
		var novaReq *NovaRequest
		err = common.DecodeJson(requestBody, &novaReq)
		if err != nil {
			return nil, types.NewError(errors.Wrap(err, "decode nova request fail"), types.ErrorCodeBadRequestBody)
		}

		// 使用InvokeModel API，但使用Nova格式的请求体
		awsReq := &bedrockruntime.InvokeModelInput{
			ModelId:     aws.String(awsModelId),
			Accept:      aws.String("application/json"),
			ContentType: aws.String("application/json"),
		}

		reqBody, err := common.Marshal(novaReq)
		if err != nil {
			return nil, types.NewError(errors.Wrap(err, "marshal nova request"), types.ErrorCodeBadResponseBody)
		}
		awsReq.Body = reqBody
		a.AwsReq = awsReq
		return nil, nil
	} else {
		awsClaudeReq, err := formatRequest(requestBody, requestHeader)
		if err != nil {
			return nil, types.NewError(errors.Wrap(err, "format aws request fail"), types.ErrorCodeBadRequestBody)
		}

		if info.IsStream {
			awsReq := &bedrockruntime.InvokeModelWithResponseStreamInput{
				ModelId:     aws.String(awsModelId),
				Accept:      aws.String("application/json"),
				ContentType: aws.String("application/json"),
			}
			awsReq.Body, err = buildAwsRequestBody(c, info, awsClaudeReq)
			if err != nil {
				return nil, types.NewError(errors.Wrap(err, "marshal aws request fail"), types.ErrorCodeBadRequestBody)
			}
			a.AwsReq = awsReq
			return nil, nil
		} else {
			awsReq := &bedrockruntime.InvokeModelInput{
				ModelId:     aws.String(awsModelId),
				Accept:      aws.String("application/json"),
				ContentType: aws.String("application/json"),
			}
			awsReq.Body, err = buildAwsRequestBody(c, info, awsClaudeReq)
			if err != nil {
				return nil, types.NewError(errors.Wrap(err, "marshal aws request fail"), types.ErrorCodeBadRequestBody)
			}
			a.AwsReq = awsReq
			return nil, nil
		}
	}
}

// buildAwsRequestBody prepares the payload for AWS requests, applying passthrough rules when enabled.
func buildAwsRequestBody(c *gin.Context, info *relaycommon.RelayInfo, awsClaudeReq any) ([]byte, error) {
	if model_setting.GetGlobalSettings().PassThroughRequestEnabled || info.ChannelSetting.PassThroughBodyEnabled {
		storage, err := common.GetBodyStorage(c)
		if err != nil {
			return nil, errors.Wrap(err, "get request body for pass-through fail")
		}
		body, err := storage.Bytes()
		if err != nil {
			return nil, errors.Wrap(err, "get request body bytes fail")
		}
		// Only model and stream are removed: the rest keeps the client's bytes
		// and key order. The Doc reads body in place and never changes it.
		if !ojson.ValidBytes(body) || !ojson.GetBytesNoCopy(body, "@this").IsObject() {
			return nil, errors.New("pass-through unmarshal request body fail: request body must be a JSON object")
		}
		data := ojson.NewDoc(body)
		for _, key := range []string{"model", "stream"} {
			if err := relaycommon.DeleteJSONMember(data, key); err != nil {
				return nil, errors.Wrap(err, "pass-through unmarshal request body fail")
			}
		}
		return data.Bytes(), nil
	}
	return common.Marshal(awsClaudeReq)
}

func getAwsRegionPrefix(awsRegionId string) string {
	parts := strings.Split(awsRegionId, "-")
	regionPrefix := ""
	if len(parts) > 0 {
		regionPrefix = parts[0]
	}
	return regionPrefix
}

func awsModelCanCrossRegion(awsModelId, awsRegionPrefix string) bool {
	regionSet, exists := awsModelCanCrossRegionMap[awsModelId]
	return exists && regionSet[awsRegionPrefix]
}

func awsModelCrossRegion(awsModelId, awsRegionPrefix string) string {
	modelPrefix, find := awsRegionCrossModelPrefixMap[awsRegionPrefix]
	if !find {
		return awsModelId
	}
	return modelPrefix + "." + awsModelId
}

func getAwsModelID(requestModel string) string {
	if awsModelIDName, ok := awsModelIDMap[requestModel]; ok {
		return awsModelIDName
	}
	return requestModel
}

func awsHandler(c *gin.Context, info *relaycommon.RelayInfo, a *Adaptor) (*types.NewAPIError, *dto.Usage) {

	requestContext := c.Request.Context()
	ctx, cancel := newAwsInvokeContext(service.RelayResponseTraceContext(c, requestContext), service.IsRelayTimeoutManaged(c))
	defer cancel()

	awsResp, err := a.AwsClient.InvokeModel(ctx, a.AwsReq.(*bedrockruntime.InvokeModelInput))
	if err != nil {
		return newAwsInvokeError(requestContext, err, "InvokeModel"), nil
	}

	claudeInfo := &claude.ClaudeResponseInfo{
		ResponseId:   helper.GetResponseID(c),
		Created:      common.GetTimestamp(),
		Model:        info.UpstreamModelName,
		ResponseText: strings.Builder{},
		Usage:        &dto.Usage{},
	}

	// 复制上游 Content-Type 到客户端响应头
	if awsResp.ContentType != nil && *awsResp.ContentType != "" {
		c.Writer.Header().Set("Content-Type", *awsResp.ContentType)
	}

	handlerErr := claude.HandleClaudeResponseData(c, info, claudeInfo, nil, awsResp.Body)
	if handlerErr != nil {
		return handlerErr, nil
	}
	return nil, claudeInfo.Usage
}

// awsStreamHandler 消费 SDK EventStream；先观察解码事件，再执行原渠道转换，不把读错误当正常结束。
// 参数 c 为请求，info 保存会话/确认用量，a 提供已准备的 SDK 调用；返回中转错误与原计量对象。
// 未识别的 SDK 事件显式登记为上游协议错误，日志仅输出定位信息。
func awsStreamHandler(c *gin.Context, info *relaycommon.RelayInfo, a *Adaptor) (*types.NewAPIError, *dto.Usage) {
	// SDK events use the protocol policy, never the historical Claude-only key.
	info.ClaudeStreamMainMode = info.MainStreamMode()
	// Active 要等上游 200 打开响应门控。调用前只决定上下文能否在断线后继续，返回后再读门控。
	recoverable := info.StreamSession != nil && info.StreamSession.ValidationEnabled() && operation_setting.StreamUsageRecoveryEnabled()
	managed := false
	drainEnabled := false
	requestContext := c.Request.Context()
	var ctx context.Context
	var cancel context.CancelFunc
	if recoverable {
		ctx, cancel = newAwsDrainableInvokeContext(c, requestContext)
	} else {
		ctx, cancel = newAwsInvokeContext(service.RelayResponseTraceContext(c, requestContext), service.IsRelayTimeoutManaged(c))
	}
	defer cancel()

	var stopPreOpenCancel func() bool
	var preOpenMu sync.Mutex
	preOpenSettled := false
	if recoverable {
		// 只在 Invoke 返回前取消。返回之后再取消会把已打开的流上下文打死，断线补读看不到 message_delta。
		stopPreOpenCancel = context.AfterFunc(requestContext, func() {
			preOpenMu.Lock()
			defer preOpenMu.Unlock()
			if !preOpenSettled {
				cancel()
			}
		})
	}
	awsResp, err := a.AwsClient.InvokeModelWithResponseStream(ctx, a.AwsReq.(*bedrockruntime.InvokeModelWithResponseStreamInput))
	preOpenMu.Lock()
	preOpenSettled = true
	preOpenMu.Unlock()
	if stopPreOpenCancel != nil && !stopPreOpenCancel() {
		// 回调已经启动。再取一次锁，等它看完 preOpenSettled，避免它在我们标记已打开之后仍然取消。
		preOpenMu.Lock()
		preOpenMu.Unlock()
	}
	if err != nil {
		markAwsStreamResponseError(info, err)
		return newAwsInvokeError(requestContext, err, "InvokeModelWithResponseStream"), nil
	}
	// 与原先一致：200 打开门控后才走托管收尾。开关只决定断线后是否补读。
	managed = info.StreamSession.Active()
	drainEnabled = recoverable && managed
	stream := awsResp.GetStream()
	defer stream.Close()

	// Bedrock uses the SDK event reader instead of StreamScannerHandler.
	// Keep the same per-attempt status for policy, logs and rate limiting.
	if drainEnabled {
		info.StreamSession.SetDeferCloseOnClientFail(true)
		defer info.StreamSession.SetDeferCloseOnClientFail(false)
	}
	helper.SetEventStreamHeaders(c)
	if !managed {
		if info.StreamStatus == nil {
			info.StreamStatus = relaycommon.NewStreamStatus()
		}
		info.StreamStatus.RequireTerminal()
	}
	output := claude.NewStream(c, info)
	var streamErr *types.NewAPIError
	clientDisconnected := false
	events := stream.Events()
streamLoop:
	for {
		if requestContext.Err() != nil {
			clientDisconnected = true
			break streamLoop
		}
		select {
		case <-requestContext.Done():
			clientDisconnected = true
			break streamLoop
		case <-ctx.Done():
			break streamLoop
		case event, ok := <-events:
			if !ok {
				break streamLoop
			}
			if awsOnEventDequeued != nil {
				awsOnEventDequeued()
			}
			if requestContext.Err() != nil {
				// 事件已经离开通道。不观察就交给后面的补读，会丢掉这帧里的 usage。
				clientDisconnected = true
				if drainEnabled {
					recordDisconnectedAwsEvent(c, info, event)
				}
				break streamLoop
			}
			if ctx.Err() != nil {
				break streamLoop
			}

			switch v := event.(type) {
			case *bedrockruntimeTypes.ResponseStreamMemberChunk:
				info.SetFirstResponseTime()
				// 计入已收上游事件，收尾时的零响应保护据此区分“上游无数据”与正常流，避免有数据的流被清零用量。
				info.ReceivedResponseCount++
				// SDK 原始二进制由 HTTP 包装采集；协议观察使用解码后的原始 JSON，早于 Claude 改写。
				if observeErr := info.StreamSession.ObserveEvent("", v.Value.Bytes); observeErr != nil {
					if managed {
						return types.NewError(observeErr, types.ErrorCodeBadResponseBody), nil
					}
					streamErr = types.NewError(observeErr, types.ErrorCodeBadResponseBody)
					break streamLoop
				}
				streamErr = output.HandleData(c, info, string(v.Value.Bytes))
			case *bedrockruntimeTypes.UnknownUnionMember:
				info.StreamSession.Fail("upstream_protocol_error", fmt.Errorf("unknown SDK tag: %s", v.Tag))
				logger.LogLegacyStreamError(c, "unknown SDK tag: "+v.Tag)
				streamErr = types.NewError(errors.New("unknown response type"), types.ErrorCodeInvalidRequest)
			default:
				info.StreamSession.Fail("upstream_protocol_error", errors.New("nil or unknown SDK response type"))
				logger.LogLegacyStreamError(c, "nil or unknown SDK response type")
				streamErr = types.NewError(errors.New("nil or unknown response type"), types.ErrorCodeInvalidRequest)
			}
			if streamErr != nil {
				if managed {
					if info.StreamSession.ClientError() != nil {
						clientDisconnected = true
						streamErr = nil
						break streamLoop
					}
					if info.RelayFormat == types.RelayFormatClaude && !info.MainStreamMode() {
						_, _ = output.Finish(c, info, nil)
					}
					return streamErr, nil
				}
				break streamLoop
			}
		}
	}

	if clientDisconnected && drainEnabled {
		info.StreamSession.Termination.ObserveContext()
		drainAwsStreamAfterDisconnect(c, info, events)
	}
	// 先记下真实的调用上下文和读错误。随后的 cancel 只释放上下文，不能把正常结束报成超时。
	invokeCtxErr := ctx.Err()
	_ = stream.Close()
	streamReadErr := stream.Err()
	cancel()
	if streamReadErr != nil {
		info.StreamSession.EndRead(streamReadErr)
	} else {
		info.StreamSession.EndRead(io.EOF)
	}
	if managed {
		if streamErr != nil {
			if info.RelayFormat == types.RelayFormatClaude && !info.MainStreamMode() {
				_, _ = output.Finish(c, info, nil)
			}
			return streamErr, nil
		}
		usage, _ := output.Finish(c, info, nil)
		return nil, usage
	}
	switch {
	case requestContext.Err() != nil:
		info.StreamStatus.SetEndReason(relaycommon.StreamEndReasonClientGone, requestContext.Err())
	case streamErr != nil:
		info.StreamStatus.SetEndReason(relaycommon.StreamEndReasonHandlerStop, streamErr)
	case invokeCtxErr != nil:
		info.StreamStatus.SetEndReason(relaycommon.StreamEndReasonTimeout, invokeCtxErr)
		streamErr = newAwsInvokeError(requestContext, invokeCtxErr, "InvokeModelWithResponseStream")
	case streamReadErr != nil:
		info.StreamStatus.SetEndReason(relaycommon.StreamEndReasonScannerErr, streamReadErr)
		streamErr = newAwsInvokeError(requestContext, streamReadErr, "InvokeModelWithResponseStream")
	default:
		info.StreamStatus.SetEndReason(relaycommon.StreamEndReasonEOF, nil)
	}
	if streamErr != nil {
		info.StreamStatus.MarkFailed(string(streamErr.GetErrorCode()), string(streamErr.GetErrorType()), streamErr.StatusCode)
	}
	usage, streamErr := output.Finish(c, info, streamErr)
	return streamErr, usage
}

// recordDisconnectedAwsEvent 记下已经取出、但不能再写给断开客户端的那一帧。
// 用量帧走 ObserveDrainEvent，不推进 ReceivedOutput，也不调用 HandleData。
func recordDisconnectedAwsEvent(c *gin.Context, info *relaycommon.RelayInfo, event bedrockruntimeTypes.ResponseStream) {
	if info == nil || info.StreamSession == nil || event == nil {
		return
	}
	switch v := event.(type) {
	case *bedrockruntimeTypes.ResponseStreamMemberChunk:
		if v == nil {
			info.StreamSession.Fail("upstream_protocol_error", errors.New("nil or unknown SDK response type"))
			logger.LogLegacyStreamError(c, "nil or unknown SDK response type")
			return
		}
		_, _ = info.StreamSession.ObserveDrainEvent("", v.Value.Bytes)
	case *bedrockruntimeTypes.UnknownUnionMember:
		tag := ""
		if v != nil {
			tag = v.Tag
		}
		info.StreamSession.Fail("upstream_protocol_error", fmt.Errorf("unknown SDK tag: %s", tag))
		logger.LogLegacyStreamError(c, "unknown SDK tag: "+tag)
	default:
		info.StreamSession.Fail("upstream_protocol_error", errors.New("nil or unknown SDK response type"))
		logger.LogLegacyStreamError(c, "nil or unknown SDK response type")
	}
}

func drainAwsStreamAfterDisconnect(c *gin.Context, info *relaycommon.RelayInfo, events <-chan bedrockruntimeTypes.ResponseStream) {
	defer func() {
		if r := recover(); r != nil {
			info.StreamSession.Termination.Observe("gateway", "panic", fmt.Errorf("aws post-disconnect drain panic: %v", r))
		}
	}()
	if service.IsRelayRequestTimeout(c) {
		return
	}
	budget, ok := info.StreamSession.PostDisconnectDrainBudget(
		time.Duration(operation_setting.DefaultPostDisconnectDrainTimeoutMs)*time.Millisecond,
		time.Duration(operation_setting.DefaultPostDisconnectDrainShortTimeoutMs)*time.Millisecond,
	)
	if !ok {
		return
	}
	if observer, ok := service.RelayTimeoutObserverFromContext(c); ok {
		if deadline, hasDeadline := observer.RelayTimeoutDeadline(); hasDeadline {
			remaining := time.Until(deadline)
			if remaining <= 0 {
				return
			}
			if remaining < budget {
				budget = remaining
			}
		}
	}
	if !relaycommon.AcquirePostDisconnectDrainSlot(operation_setting.DefaultPostDisconnectDrainMaxConcurrent) {
		return
	}
	defer relaycommon.ReleasePostDisconnectDrainSlot()

	drainStart := time.Now()
	timer := time.NewTimer(budget)
	defer timer.Stop()

	capturedUsage := false
	totalBytes := 0
	for frameCount := 0; frameCount < relaycommon.MaxPostDisconnectDrainFrames; frameCount++ {
		if service.IsRelayRequestTimeout(c) {
			break
		}
		select {
		case <-timer.C:
			info.StreamSession.RecordPostDisconnectDrain(capturedUsage, time.Since(drainStart).Milliseconds())
			return
		case event, ok := <-events:
			if !ok {
				info.StreamSession.RecordPostDisconnectDrain(capturedUsage, time.Since(drainStart).Milliseconds())
				return
			}
			chunk, ok := event.(*bedrockruntimeTypes.ResponseStreamMemberChunk)
			if !ok {
				info.StreamSession.RecordPostDisconnectDrain(capturedUsage, time.Since(drainStart).Milliseconds())
				return
			}
			totalBytes += len(chunk.Value.Bytes)
			if totalBytes > relaycommon.MaxPostDisconnectDrainBytes {
				info.StreamSession.RecordPostDisconnectDrain(capturedUsage, time.Since(drainStart).Milliseconds())
				return
			}
			captured, done := info.StreamSession.ObserveDrainEvent("", chunk.Value.Bytes)
			if captured {
				capturedUsage = true
			}
			if done {
				info.StreamSession.RecordPostDisconnectDrain(capturedUsage, time.Since(drainStart).Milliseconds())
				return
			}
		}
	}
	info.StreamSession.RecordPostDisconnectDrain(capturedUsage, time.Since(drainStart).Milliseconds())
}

// Nova模型处理函数
// handleNovaRequest 解析 Nova 完整响应；c 负责下游输出，info 提供流式策略，a 持有 SDK 请求，空内容异常进入统一结算。
func handleNovaRequest(c *gin.Context, info *relaycommon.RelayInfo, a *Adaptor) (*types.NewAPIError, *dto.Usage) {

	requestContext := c.Request.Context()
	ctx, cancel := newAwsInvokeContext(service.RelayResponseTraceContext(c, requestContext), service.IsRelayTimeoutManaged(c))
	defer cancel()

	awsResp, err := a.AwsClient.InvokeModel(ctx, a.AwsReq.(*bedrockruntime.InvokeModelInput))
	if err != nil {
		markAwsStreamResponseError(info, err)
		return newAwsInvokeError(requestContext, err, "InvokeModel"), nil
	}

	// 解析Nova响应
	var novaResp struct {
		Output struct {
			Message struct {
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"message"`
		} `json:"output"`
		Usage struct {
			InputTokens  int `json:"inputTokens"`
			OutputTokens int `json:"outputTokens"`
			TotalTokens  int `json:"totalTokens"`
		} `json:"usage"`
	}

	if err := common.Unmarshal(awsResp.Body, &novaResp); err != nil {
		info.StreamSession.Fail("upstream_read_error", err)
		return types.NewError(errors.Wrap(err, "unmarshal nova response"), types.ErrorCodeBadResponseBody), nil
	}
	if info.StreamSession.Active() && len(novaResp.Output.Message.Content) == 0 {
		info.StreamSession.Fail("upstream_read_error", errors.New("Nova response has no output content"))
		return types.NewError(errors.New("Nova response has no output content"), types.ErrorCodeBadResponseBody), nil
	}

	// 构造OpenAI格式响应
	response := dto.OpenAITextResponse{
		Id:      helper.GetResponseID(c),
		Object:  "chat.completion",
		Created: common.GetTimestamp(),
		Model:   info.UpstreamModelName,
		Choices: []dto.OpenAITextResponseChoice{{
			Index: 0,
			Message: dto.Message{
				Role:    "assistant",
				Content: novaResp.Output.Message.Content[0].Text,
			},
			FinishReason: "stop",
		}},
		Usage: dto.Usage{
			PromptTokens:     novaResp.Usage.InputTokens,
			CompletionTokens: novaResp.Usage.OutputTokens,
			TotalTokens:      novaResp.Usage.TotalTokens,
		},
	}

	c.JSON(http.StatusOK, response)
	return nil, &response.Usage
}
