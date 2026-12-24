package aws

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relaytypes "github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	bedrockruntimeTypes "github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// awsLiveDeadline 模拟请求级超时控制器：截止时间可在调用开始后停止、延长或到期。
type awsLiveDeadline struct {
	mu       sync.Mutex
	deadline time.Time
	kind     string
	closed   bool
	hooks    []func()
}

func (f *awsLiveDeadline) RelayTimeoutKind() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.kind
}

func (f *awsLiveDeadline) RelayTimeoutDeadline() (time.Time, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed || f.kind != "" || f.deadline.IsZero() {
		return time.Time{}, false
	}
	return f.deadline, true
}

func (f *awsLiveDeadline) AfterRelayClose(hook func()) (func() bool, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed || hook == nil {
		return func() bool { return false }, false
	}
	f.hooks = append(f.hooks, hook)
	index := len(f.hooks) - 1
	return func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.hooks[index] == nil {
			return false
		}
		f.hooks[index] = nil
		return true
	}, true
}

func (f *awsLiveDeadline) setDeadline(deadline time.Time) {
	f.mu.Lock()
	f.deadline = deadline
	f.mu.Unlock()
}

func (f *awsLiveDeadline) expire(kind string) {
	f.mu.Lock()
	f.kind = kind
	f.mu.Unlock()
}

func (f *awsLiveDeadline) close() {
	f.mu.Lock()
	f.closed = true
	hooks := f.hooks
	f.hooks = nil
	f.mu.Unlock()
	for _, hook := range hooks {
		if hook != nil {
			hook()
		}
	}
}

func newManagedAwsContext(control *awsLiveDeadline) (*gin.Context, context.CancelFunc) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	requestCtx, cancel := context.WithCancel(context.Background())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil).WithContext(requestCtx)
	common.SetContextKey(c, constant.ContextKeyRelayTimeoutControl, control)
	return c, cancel
}

func TestAwsDrainableInvokeContextKeepsExtendedDeadline(t *testing.T) {
	control := &awsLiveDeadline{deadline: time.Now().Add(50 * time.Millisecond)}
	c, requestCancel := newManagedAwsContext(control)
	defer requestCancel()

	ctx, cancel := newAwsDrainableInvokeContext(c, c.Request.Context())
	defer cancel()
	control.setDeadline(time.Now().Add(time.Second))

	select {
	case <-ctx.Done():
		t.Fatal("extended response deadline still canceled the invoke context at the original deadline")
	case <-time.After(130 * time.Millisecond):
	}
}

func TestAwsDrainableInvokeContextSurvivesStoppedDeadlineAndClientLeave(t *testing.T) {
	control := &awsLiveDeadline{deadline: time.Now().Add(60 * time.Millisecond)}
	c, requestCancel := newManagedAwsContext(control)
	defer requestCancel()

	ctx, cancel := newAwsDrainableInvokeContext(c, c.Request.Context())
	defer cancel()
	control.setDeadline(time.Time{})

	select {
	case <-ctx.Done():
		t.Fatal("stopping the response timer canceled the still-connected stream")
	case <-time.After(140 * time.Millisecond):
	}

	requestCancel()
	select {
	case <-ctx.Done():
		t.Fatal("client disconnect canceled the detached invoke context")
	case <-time.After(40 * time.Millisecond):
	}

	control.close()
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("request close left the detached invoke context running")
	}
}

func TestAwsDrainableInvokeContextCancelsOnRecordedTimeout(t *testing.T) {
	control := &awsLiveDeadline{deadline: time.Now().Add(time.Second)}
	c, requestCancel := newManagedAwsContext(control)
	defer requestCancel()

	ctx, cancel := newAwsDrainableInvokeContext(c, c.Request.Context())
	defer cancel()
	control.expire(service.RelayTimeoutKindResponse)
	requestCancel()

	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("recorded timeout left the detached invoke context running")
	}
}

func TestAwsPreOpenClientCancelAbortsInvoke(t *testing.T) {
	gin.SetMode(gin.TestMode)
	prev := operation_setting.GetStreamUsageSetting()
	operation_setting.ReplaceStreamUsageSetting(operation_setting.StreamUsageSetting{Enabled: true})
	t.Cleanup(func() { operation_setting.ReplaceStreamUsageSetting(prev) })

	requestCtx, requestCancel := context.WithCancel(context.Background())
	requestCancel()
	writer := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(writer)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil).WithContext(requestCtx)
	info := &relaycommon.RelayInfo{
		IsStream:        true,
		DisablePing:     true,
		RelayFormat:     relaytypes.RelayFormatClaude,
		OriginModelName: awsTestModel,
		ChannelMeta:     &relaycommon.ChannelMeta{ChannelType: constant.ChannelTypeAws, UpstreamModelName: awsTestModel},
	}
	service.BeginStreamAttempt(c, info)

	entered := make(chan struct{})
	client := newAwsTestClient(awsHTTPClientFunc(func(req *http.Request) (*http.Response, error) {
		close(entered)
		select {
		case <-req.Context().Done():
			return nil, req.Context().Err()
		case <-time.After(2 * time.Second):
			return nil, context.DeadlineExceeded
		}
	}))
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = awsStreamHandler(c, info, &Adaptor{AwsClient: client, AwsReq: newAwsStreamInput()})
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("client cancel before Invoke returned did not abort the stream")
	}
	select {
	case <-entered:
	default:
	}
}

func TestRecordDisconnectedAwsEventKeepsDequeuedUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	info := &relaycommon.RelayInfo{
		IsStream:        true,
		RelayFormat:     relaytypes.RelayFormatClaude,
		OriginModelName: awsTestModel,
		ChannelMeta:     &relaycommon.ChannelMeta{ChannelType: constant.ChannelTypeAws, UpstreamModelName: awsTestModel},
	}
	service.BeginStreamAttempt(c, info)
	info.StreamSession.ObserveTransport(&http.Response{StatusCode: http.StatusOK}, nil)
	before := info.StreamSession.Snapshot().ReceivedOutput

	recordDisconnectedAwsEvent(c, info, &bedrockruntimeTypes.ResponseStreamMemberChunk{
		Value: bedrockruntimeTypes.PayloadPart{Bytes: []byte(`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":321}}`)},
	})

	snap := info.StreamSession.Snapshot()
	assert.Equal(t, before, snap.ReceivedOutput)
	assert.Equal(t, 321, snap.Evidence["output_tokens"])
	assert.Empty(t, snap.Reason)

	recordDisconnectedAwsEvent(c, info, &bedrockruntimeTypes.UnknownUnionMember{Tag: "mystery"})
	assert.NotEmpty(t, info.StreamSession.Snapshot().Reason)
}

func TestAwsDequeuedUsageSurvivesSameStepDisconnect(t *testing.T) {
	gin.SetMode(gin.TestMode)
	prev := operation_setting.GetStreamUsageSetting()
	operation_setting.ReplaceStreamUsageSetting(operation_setting.StreamUsageSetting{Enabled: true})
	t.Cleanup(func() {
		operation_setting.ReplaceStreamUsageSetting(prev)
		awsOnEventDequeued = nil
	})

	var body bytes.Buffer
	for _, payload := range []string{
		`{"type":"message_start","message":{"id":"msg_aws_same_step","type":"message","role":"assistant","model":"claude-sonnet-4","content":[],"usage":{"input_tokens":1400,"output_tokens":1}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hello bedrock"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":321}}`,
		`{"type":"message_stop"}`,
	} {
		require.NoError(t, writeAwsStreamEvent(&body, payload))
	}

	writer := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(writer)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil).WithContext(ctx)
	info := &relaycommon.RelayInfo{
		IsStream:        true,
		DisablePing:     true,
		RelayFormat:     relaytypes.RelayFormatClaude,
		OriginModelName: awsTestModel,
		ChannelMeta:     &relaycommon.ChannelMeta{ChannelType: constant.ChannelTypeAws, UpstreamModelName: awsTestModel},
	}
	info.SetEstimatePromptTokens(600)
	service.BeginStreamAttempt(c, info)

	// message_delta 是第 5 个被取出的事件。在断连检查之前取消客户端，旧逻辑会丢掉这帧。
	var dequeued atomic.Int32
	awsOnEventDequeued = func() {
		if dequeued.Add(1) == 5 {
			cancel()
		}
	}
	payload := append([]byte(nil), body.Bytes()...)
	client := newAwsTestClient(relaycommon.StreamDiagnosticHTTPClient{
		Capture: info.StreamDiagnostic,
		Stream:  info.StreamSession,
		Client: awsHTTPClientFunc(func(req *http.Request) (*http.Response, error) {
			return newAwsStreamResponse(req, io.NopCloser(bytes.NewReader(payload))), nil
		}),
	})

	apiErr, rawUsage := awsStreamHandler(c, info, &Adaptor{AwsClient: client, AwsReq: newAwsStreamInput()})
	require.Nil(t, apiErr)
	settled := service.FinalizeStreamUsage(c, info, rawUsage)
	require.NotNil(t, settled)
	assert.Equal(t, 5, int(dequeued.Load()))
	assert.Equal(t, "upstream", info.StreamResult.UsageSource)
	assert.Equal(t, 321, settled.CompletionTokens)
	assert.Equal(t, 321, info.StreamSession.Snapshot().Evidence["output_tokens"])
	assert.NotContains(t, writer.Body.String(), "message_delta")
}

type failingAwsStreamWriter struct {
	gin.ResponseWriter
	failOnSubstring string
}

func (w *failingAwsStreamWriter) Write(p []byte) (int, error) {
	if w.failOnSubstring != "" && bytes.Contains(p, []byte(w.failOnSubstring)) {
		return 0, io.ErrClosedPipe
	}
	return w.ResponseWriter.Write(p)
}

func (w *failingAwsStreamWriter) WriteString(s string) (int, error) {
	return w.Write([]byte(s))
}

func TestAwsManagedStreamSetsEventHeadersAndClassifiesWriteErrorAsClientGone(t *testing.T) {
	gin.SetMode(gin.TestMode)
	prev := operation_setting.GetStreamUsageSetting()
	operation_setting.ReplaceStreamUsageSetting(operation_setting.StreamUsageSetting{Enabled: true})
	t.Cleanup(func() { operation_setting.ReplaceStreamUsageSetting(prev) })

	var body bytes.Buffer
	for _, payload := range []string{
		`{"type":"message_start","message":{"id":"msg_aws_write_err","type":"message","role":"assistant","model":"claude-sonnet-4","content":[],"usage":{"input_tokens":800,"output_tokens":1}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"trigger-fail"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":95}}`,
		`{"type":"message_stop"}`,
	} {
		require.NoError(t, writeAwsStreamEvent(&body, payload))
	}

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	c.Writer = &failingAwsStreamWriter{ResponseWriter: c.Writer, failOnSubstring: "trigger-fail"}
	info := &relaycommon.RelayInfo{
		IsStream:        true,
		DisablePing:     true,
		RelayFormat:     relaytypes.RelayFormatClaude,
		OriginModelName: awsTestModel,
		ChannelMeta:     &relaycommon.ChannelMeta{ChannelType: constant.ChannelTypeAws, UpstreamModelName: awsTestModel},
	}
	info.SetEstimatePromptTokens(400)
	service.BeginStreamAttempt(c, info)

	payload := append([]byte(nil), body.Bytes()...)
	client := newAwsTestClient(relaycommon.StreamDiagnosticHTTPClient{
		Capture: info.StreamDiagnostic,
		Stream:  info.StreamSession,
		Client: awsHTTPClientFunc(func(req *http.Request) (*http.Response, error) {
			return newAwsStreamResponse(req, io.NopCloser(bytes.NewReader(payload))), nil
		}),
	})

	apiErr, rawUsage := awsStreamHandler(c, info, &Adaptor{AwsClient: client, AwsReq: newAwsStreamInput()})
	require.Nil(t, apiErr, "downstream write failure on managed Bedrock stream must not be returned as an upstream error")
	assert.Equal(t, "no", recorder.Header().Get("X-Accel-Buffering"))

	settled := service.FinalizeStreamUsage(c, info, rawUsage)
	require.NotNil(t, settled)
	assert.True(t, info.StreamResult.ClientGone)
	assert.Equal(t, relaycommon.StreamEndReasonClientGone, info.StreamStatus.EndReason)
	assert.Equal(t, 95, settled.CompletionTokens)
}
