package claude

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stagedClaudeDrainBody struct {
	mu       sync.Mutex
	chunks   []string
	afterIdx int
	gate     <-chan struct{}
	cancel   context.CancelFunc
	delay    time.Duration
	closed   chan struct{}
	once     sync.Once
}

func (b *stagedClaudeDrainBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	if len(b.chunks) == 0 {
		b.mu.Unlock()
		return 0, io.EOF
	}
	if b.afterIdx == 0 && b.cancel != nil {
		gate := b.gate
		cancel := b.cancel
		b.cancel = nil
		delay := b.delay
		b.mu.Unlock()
		if gate != nil {
			select {
			case <-gate:
			case <-b.closed:
				return 0, io.ErrClosedPipe
			}
		}
		cancel()
		if delay > 0 {
			timer := time.NewTimer(delay)
			select {
			case <-timer.C:
			case <-b.closed:
				timer.Stop()
				return 0, io.ErrClosedPipe
			}
		}
		b.mu.Lock()
	}
	if len(b.chunks) == 0 {
		b.mu.Unlock()
		return 0, io.EOF
	}
	chunk := b.chunks[0]
	n := copy(p, chunk)
	if n < len(chunk) {
		b.chunks[0] = chunk[n:]
	} else {
		b.chunks = b.chunks[1:]
		b.afterIdx--
	}
	b.mu.Unlock()
	return n, nil
}

func (b *stagedClaudeDrainBody) Close() error {
	b.once.Do(func() { close(b.closed) })
	return nil
}

type claudeGateWriter struct {
	gin.ResponseWriter
	trigger string
	gate    chan struct{}
	once    sync.Once
}

func (w *claudeGateWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	if strings.Contains(string(p), w.trigger) {
		w.once.Do(func() { close(w.gate) })
	}
	return n, err
}

func (w *claudeGateWriter) WriteString(s string) (int, error) {
	return w.Write([]byte(s))
}

func TestStrictClaudePostDisconnectDrainCapturesFinalMessageDeltaUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	prev := operation_setting.GetStreamUsageSetting()
	t.Cleanup(func() { operation_setting.ReplaceStreamUsageSetting(prev) })
	operation_setting.ReplaceStreamUsageSetting(operation_setting.StreamUsageSetting{Enabled: true})

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil).WithContext(ctx)
	gate := make(chan struct{})
	c.Writer = &claudeGateWriter{ResponseWriter: c.Writer, trigger: "content_block_stop", gate: gate}

	info := &relaycommon.RelayInfo{
		IsStream:        true,
		DisablePing:     true,
		RelayFormat:     types.RelayFormatClaude,
		OriginModelName: "claude-sonnet-4-6",
		ChannelMeta:     &relaycommon.ChannelMeta{ChannelType: constant.ChannelTypeAnthropic, UpstreamModelName: "claude-sonnet-4-6"},
	}
	info.SetEstimatePromptTokens(500)
	service.BeginStreamAttempt(c, info)

	body := &stagedClaudeDrainBody{
		chunks: []string{
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_drain\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-sonnet-4-6\",\"content\":[],\"usage\":{\"input_tokens\":1200,\"cache_read_input_tokens\":800,\"output_tokens\":1}}}\n\n",
			"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n",
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hello world\"}}\n\n",
			"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n",
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":256}}\n\n",
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
		},
		afterIdx: 4, // disconnect after content_block_stop, before message_delta
		gate:     gate,
		cancel:   cancel,
		delay:    20 * time.Millisecond,
		closed:   make(chan struct{}),
	}
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body:       body,
	}
	info.StreamSession.ObserveTransport(resp, nil)
	info.StreamDiagnostic.Observe(resp)
	info.StreamSession.ObserveHTTP(resp)

	usage, apiErr := strictClaudeStream(c, resp, info)
	require.Nil(t, apiErr)
	require.NotNil(t, usage)

	assert.Equal(t, relaycommon.StreamEndReasonClientGone, info.StreamStatus.EndReason)
	assert.True(t, info.StreamResult.ClientGone)
	assert.Equal(t, "upstream", info.StreamResult.UsageSource)
	assert.Equal(t, 1200, usage.PromptTokens)
	assert.Equal(t, 256, usage.CompletionTokens)
	assert.Equal(t, 800, usage.PromptTokensDetails.CachedTokens)
	require.NotNil(t, info.StreamResult.Diagnostic.DeliveryEvidence)
	assert.True(t, info.StreamResult.Diagnostic.DeliveryEvidence.PostDisconnectDrained)
	assert.True(t, info.StreamResult.Diagnostic.DeliveryEvidence.PostDisconnectDrainCapturedUsage)
	assert.NotContains(t, rec.Body.String(), "event: message_delta", "must not write drained message_delta to disconnected client")
}

func TestStrictClaudePostDisconnectShortWindowCapturesBurstDeltaBeforeBlockStop(t *testing.T) {
	gin.SetMode(gin.TestMode)
	prev := operation_setting.GetStreamUsageSetting()
	t.Cleanup(func() { operation_setting.ReplaceStreamUsageSetting(prev) })
	operation_setting.ReplaceStreamUsageSetting(operation_setting.StreamUsageSetting{Enabled: true})

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil).WithContext(ctx)
	gate := make(chan struct{})
	c.Writer = &claudeGateWriter{ResponseWriter: c.Writer, trigger: "hello world", gate: gate}

	info := &relaycommon.RelayInfo{
		IsStream:        true,
		DisablePing:     true,
		RelayFormat:     types.RelayFormatClaude,
		OriginModelName: "claude-sonnet-4-6",
		ChannelMeta:     &relaycommon.ChannelMeta{ChannelType: constant.ChannelTypeAnthropic, UpstreamModelName: "claude-sonnet-4-6"},
	}
	info.SetEstimatePromptTokens(500)
	service.BeginStreamAttempt(c, info)

	body := &stagedClaudeDrainBody{
		chunks: []string{
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_burst\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-sonnet-4-6\",\"content\":[],\"usage\":{\"input_tokens\":1000,\"output_tokens\":1}}}\n\n",
			"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n",
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hello world\"}}\n\n",
			"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n",
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":180}}\n\n",
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
		},
		afterIdx: 3, // disconnect BEFORE content_block_stop while terminal burst arrives 15ms later
		gate:     gate,
		cancel:   cancel,
		delay:    15 * time.Millisecond,
		closed:   make(chan struct{}),
	}
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body:       body,
	}
	info.StreamSession.ObserveTransport(resp, nil)
	info.StreamDiagnostic.Observe(resp)
	info.StreamSession.ObserveHTTP(resp)

	usage, apiErr := strictClaudeStream(c, resp, info)
	require.Nil(t, apiErr)
	require.NotNil(t, usage)

	assert.True(t, info.StreamResult.ClientGone)
	assert.Equal(t, "upstream", info.StreamResult.UsageSource)
	assert.Equal(t, 1000, usage.PromptTokens)
	assert.Equal(t, 180, usage.CompletionTokens)
	require.NotNil(t, info.StreamResult.Diagnostic.DeliveryEvidence)
	assert.True(t, info.StreamResult.Diagnostic.DeliveryEvidence.PostDisconnectDrained)
	assert.True(t, info.StreamResult.Diagnostic.DeliveryEvidence.PostDisconnectDrainCapturedUsage)
}

func TestStrictClaudeDrainInvalidatesOriginalBillingAndMapsThinkingTokens(t *testing.T) {
	gin.SetMode(gin.TestMode)
	prev := operation_setting.GetStreamUsageSetting()
	t.Cleanup(func() { operation_setting.ReplaceStreamUsageSetting(prev) })
	operation_setting.ReplaceStreamUsageSetting(operation_setting.StreamUsageSetting{Enabled: true})

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil).WithContext(ctx)
	gate := make(chan struct{})
	c.Writer = &claudeGateWriter{ResponseWriter: c.Writer, trigger: "content_block_stop", gate: gate}

	info := &relaycommon.RelayInfo{
		IsStream:        true,
		DisablePing:     true,
		RelayFormat:     types.RelayFormatClaude,
		OriginModelName: "claude-sonnet-4-6",
		ChannelMeta:     &relaycommon.ChannelMeta{ChannelType: constant.ChannelTypeAnthropic, UpstreamModelName: "claude-sonnet-4-6"},
	}
	info.SetEstimatePromptTokens(500)
	service.BeginStreamAttempt(c, info)

	body := &stagedClaudeDrainBody{
		chunks: []string{
			`event: message_start` + "\n" + `data: {"type":"message_start","message":{"id":"msg_orig","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[],"usage":{"input_tokens":1200,"output_tokens":1,"billing_usage":{"source":"claude_messages","semantic":"anthropic","claude_usage":{"input_tokens":1200,"output_tokens":1}}}}}` + "\n\n",
			`event: content_block_start` + "\n" + `data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}` + "\n\n",
			`event: content_block_delta` + "\n" + `data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hello"}}` + "\n\n",
			`event: content_block_stop` + "\n" + `data: {"type":"content_block_stop","index":0}` + "\n\n",
			`event: message_delta` + "\n" + `data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":400,"output_tokens_details":{"thinking_tokens":120}}}` + "\n\n",
			`event: message_stop` + "\n" + `data: {"type":"message_stop"}` + "\n\n",
		},
		afterIdx: 4,
		gate:     gate,
		cancel:   cancel,
		delay:    20 * time.Millisecond,
		closed:   make(chan struct{}),
	}
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body:       body,
	}
	info.StreamSession.ObserveTransport(resp, nil)
	info.StreamDiagnostic.Observe(resp)
	info.StreamSession.ObserveHTTP(resp)

	usage, apiErr := strictClaudeStream(c, resp, info)
	require.Nil(t, apiErr)
	require.NotNil(t, usage)
	assert.Equal(t, 400, usage.CompletionTokens)
	assert.Equal(t, 120, usage.CompletionTokenDetails.ReasoningTokens)
	canonical, ok := usage.BillingUsage.CanonicalUsage()
	require.True(t, ok)
	assert.Equal(t, 400, canonical.CompletionTokens, "stale message_start billing_usage must not override drained message_delta")
}
