package openai

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stagedDrainBody struct {
	mu       sync.Mutex
	chunks   []string
	afterIdx int
	gate     <-chan struct{}
	cancel   context.CancelFunc
	delay    time.Duration
	closed   chan struct{}
	once     sync.Once
}

func (b *stagedDrainBody) Read(p []byte) (int, error) {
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

func (b *stagedDrainBody) Close() error {
	b.once.Do(func() { close(b.closed) })
	return nil
}

type oaiGateWriter struct {
	gin.ResponseWriter
	trigger string
	gate    chan struct{}
	once    sync.Once
}

func (w *oaiGateWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	if strings.Contains(string(p), w.trigger) {
		w.once.Do(func() { close(w.gate) })
	}
	return n, err
}

func (w *oaiGateWriter) WriteString(s string) (int, error) {
	return w.Write([]byte(s))
}

type stubRelayTimeoutControl struct{ kind string }

func (s stubRelayTimeoutControl) RelayTimeoutKind() string { return s.kind }

func withStreamUsageSetting(t *testing.T, s operation_setting.StreamUsageSetting) {
	t.Helper()
	prev := operation_setting.GetStreamUsageSetting()
	operation_setting.ReplaceStreamUsageSetting(s)
	t.Cleanup(func() { operation_setting.ReplaceStreamUsageSetting(prev) })
}

func TestPostDisconnectDrainOpenAIResponsesCapturesLateCachedUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	withStreamUsageSetting(t, operation_setting.StreamUsageSetting{Enabled: true})

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil).WithContext(ctx)
	gate := make(chan struct{})
	c.Writer = &oaiGateWriter{ResponseWriter: c.Writer, trigger: "response.output_item.done", gate: gate}

	info := &relaycommon.RelayInfo{
		IsStream:        true,
		DisablePing:     true,
		RelayFormat:     types.RelayFormatOpenAIResponses,
		OriginModelName: "gpt-4o",
		ChannelMeta:     &relaycommon.ChannelMeta{ChannelType: constant.ChannelTypeOpenAI, UpstreamModelName: "gpt-4o"},
	}
	info.SetEstimatePromptTokens(400000)
	service.BeginStreamAttempt(c, info)

	body := &stagedDrainBody{
		chunks: []string{
			forkLateUsageCreated,
			`data: {"type":"response.output_text.delta","delta":"hello world"}` + "\n\n",
			`data: {"type":"response.output_item.done","item":{"type":"message","status":"completed"}}` + "\n\n",
			forkLateUsageTerminal,
		},
		afterIdx: 3, // disconnect right after output_item.done, before response.completed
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

	rawUsage, apiErr := OaiResponsesStreamHandler(c, info, resp)
	require.Nil(t, apiErr)
	settled := service.FinalizeStreamUsage(c, info, rawUsage)

	require.True(t, info.StreamResult.Failed)
	require.True(t, info.StreamResult.ClientGone)
	assert.Equal(t, relaycommon.StreamEndReasonClientGone, info.StreamStatus.EndReason)
	assert.Equal(t, "upstream", info.StreamResult.UsageSource)
	assert.Equal(t, 389301, settled.PromptTokens)
	assert.Equal(t, 1542, settled.CompletionTokens)
	assert.Equal(t, 389298, settled.PromptTokensDetails.CachedTokens)
	require.NotNil(t, info.StreamResult.Diagnostic.DeliveryEvidence)
	assert.True(t, info.StreamResult.Diagnostic.DeliveryEvidence.PostDisconnectDrained)
	assert.True(t, info.StreamResult.Diagnostic.DeliveryEvidence.PostDisconnectDrainCapturedUsage)
	assert.NotContains(t, rec.Body.String(), "response.completed", "drained frame must not be written to disconnected client")
}

func TestPostDisconnectDrainOpenAIChatCapturesUsageTail(t *testing.T) {
	gin.SetMode(gin.TestMode)
	withStreamUsageSetting(t, operation_setting.StreamUsageSetting{Enabled: true})

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil).WithContext(ctx)
	gate := make(chan struct{})
	c.Writer = &oaiGateWriter{ResponseWriter: c.Writer, trigger: `"finish_reason":"stop"`, gate: gate}

	info := &relaycommon.RelayInfo{
		IsStream:           true,
		DisablePing:        true,
		ShouldIncludeUsage: true,
		RelayFormat:        types.RelayFormatOpenAI,
		OriginModelName:    "gpt-4o",
		ChannelMeta:        &relaycommon.ChannelMeta{ChannelType: constant.ChannelTypeOpenAI, UpstreamModelName: "gpt-4o"},
	}
	info.SetEstimatePromptTokens(500)
	service.BeginStreamAttempt(c, info)

	body := &stagedDrainBody{
		chunks: []string{
			`data: {"id":"chatcmpl_1","object":"chat.completion.chunk","created":1,"model":"gpt-4o","choices":[{"index":0,"delta":{"role":"assistant","content":"hello"}}],"usage":null}` + "\n\n",
			`data: {"id":"chatcmpl_1","object":"chat.completion.chunk","created":1,"model":"gpt-4o","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":null}` + "\n\n",
			`data: {"id":"chatcmpl_1","object":"chat.completion.chunk","created":1,"model":"gpt-4o","choices":[],"usage":{"prompt_tokens":200,"completion_tokens":42,"total_tokens":242,"prompt_tokens_details":{"cached_tokens":150}}}` + "\n\n",
			"data: [DONE]\n\n",
		},
		afterIdx: 2,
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

	rawUsage, apiErr := OaiStreamHandler(c, info, resp)
	require.Nil(t, apiErr)
	settled := service.FinalizeStreamUsage(c, info, rawUsage)

	assert.Equal(t, relaycommon.StreamEndReasonClientGone, info.StreamStatus.EndReason)
	assert.Equal(t, "upstream", info.StreamResult.UsageSource)
	assert.Equal(t, 200, settled.PromptTokens)
	assert.Equal(t, 42, settled.CompletionTokens)
	assert.Equal(t, 150, settled.PromptTokensDetails.CachedTokens)
	assert.NotContains(t, rec.Body.String(), `"cached_tokens":150`, "must not write drained usage frame to disconnected client")
}

func TestPostDisconnectDrainBoundariesAndSafety(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("short_window_captures_mid_stream_burst_terminal_usage", func(t *testing.T) {
		withStreamUsageSetting(t, operation_setting.StreamUsageSetting{Enabled: true})
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil).WithContext(ctx)
		gate := make(chan struct{})
		c.Writer = &oaiGateWriter{ResponseWriter: c.Writer, trigger: "response.created", gate: gate}
		info := &relaycommon.RelayInfo{
			IsStream:        true,
			DisablePing:     true,
			RelayFormat:     types.RelayFormatOpenAIResponses,
			OriginModelName: "gpt-4o",
			ChannelMeta:     &relaycommon.ChannelMeta{ChannelType: constant.ChannelTypeOpenAI, UpstreamModelName: "gpt-4o"},
		}
		info.SetEstimatePromptTokens(500)
		service.BeginStreamAttempt(c, info)

		body := &stagedDrainBody{
			chunks: []string{
				forkLateUsageCreated,
				forkLateUsageTerminal,
			},
			afterIdx: 1, // mid-stream before output_item.done, terminal arrives right after disconnect
			gate:     gate,
			cancel:   cancel,
			delay:    15 * time.Millisecond,
			closed:   make(chan struct{}),
		}
		resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: body}
		info.StreamSession.ObserveTransport(resp, nil)
		info.StreamDiagnostic.Observe(resp)
		info.StreamSession.ObserveHTTP(resp)

		rawUsage, _ := OaiResponsesStreamHandler(c, info, resp)
		settled := service.FinalizeStreamUsage(c, info, rawUsage)
		assert.Equal(t, relaycommon.StreamEndReasonClientGone, info.StreamStatus.EndReason)
		assert.Equal(t, "upstream", info.StreamResult.UsageSource)
		assert.Equal(t, 389301, settled.PromptTokens)
		assert.Equal(t, 1542, settled.CompletionTokens)
		assert.Equal(t, 389298, settled.PromptTokensDetails.CachedTokens)
		assert.True(t, info.StreamResult.Diagnostic.DeliveryEvidence.PostDisconnectDrained)
		assert.True(t, info.StreamResult.Diagnostic.DeliveryEvidence.PostDisconnectDrainCapturedUsage)
	})

	t.Run("mid_stream_stall_stops_at_short_budget", func(t *testing.T) {
		withStreamUsageSetting(t, operation_setting.StreamUsageSetting{Enabled: true})
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil).WithContext(ctx)
		gate := make(chan struct{})
		c.Writer = &oaiGateWriter{ResponseWriter: c.Writer, trigger: "response.created", gate: gate}
		info := &relaycommon.RelayInfo{
			IsStream:        true,
			DisablePing:     true,
			RelayFormat:     types.RelayFormatOpenAIResponses,
			OriginModelName: "gpt-4o",
			ChannelMeta:     &relaycommon.ChannelMeta{ChannelType: constant.ChannelTypeOpenAI, UpstreamModelName: "gpt-4o"},
		}
		info.SetEstimatePromptTokens(500)
		service.BeginStreamAttempt(c, info)

		body := &stagedDrainBody{
			chunks: []string{
				forkLateUsageCreated,
				forkLateUsageTerminal,
			},
			afterIdx: 1,
			gate:     gate,
			cancel:   cancel,
			delay:    1500 * time.Millisecond, // exceeds 500ms short budget for non-near-terminal disconnect
			closed:   make(chan struct{}),
		}
		resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: body}
		info.StreamSession.ObserveTransport(resp, nil)
		info.StreamDiagnostic.Observe(resp)
		info.StreamSession.ObserveHTTP(resp)

		start := time.Now()
		rawUsage, _ := OaiResponsesStreamHandler(c, info, resp)
		elapsed := time.Since(start)
		settled := service.FinalizeStreamUsage(c, info, rawUsage)
		assert.Less(t, elapsed, 1200*time.Millisecond, "non-near-terminal disconnect must exit at short budget")
		assert.Equal(t, "estimated", info.StreamResult.UsageSource)
		assert.Equal(t, 500, settled.PromptTokens)
		assert.True(t, info.StreamResult.Diagnostic.DeliveryEvidence.PostDisconnectDrained)
		assert.False(t, info.StreamResult.Diagnostic.DeliveryEvidence.PostDisconnectDrainCapturedUsage)
	})

	t.Run("drain_without_usage_does_not_inflate_received_output", func(t *testing.T) {
		withStreamUsageSetting(t, operation_setting.StreamUsageSetting{Enabled: true})
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil).WithContext(ctx)
		gate := make(chan struct{})
		c.Writer = &oaiGateWriter{ResponseWriter: c.Writer, trigger: `"finish_reason":"stop"`, gate: gate}
		info := &relaycommon.RelayInfo{
			IsStream:        true,
			DisablePing:     true,
			RelayFormat:     types.RelayFormatOpenAI,
			OriginModelName: "gpt-4o",
			ChannelMeta:     &relaycommon.ChannelMeta{ChannelType: constant.ChannelTypeOpenAI, UpstreamModelName: "gpt-4o"},
		}
		info.SetEstimatePromptTokens(100)
		service.BeginStreamAttempt(c, info)

		longNoise := strings.Repeat("extra text never delivered ", 100)
		body := &stagedDrainBody{
			chunks: []string{
				`data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"gpt-4o","choices":[{"index":0,"delta":{"content":"hi"},"finish_reason":"stop"}]}` + "\n\n",
				`data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"gpt-4o","choices":[{"index":0,"delta":{"content":"` + longNoise + `"}}]}` + "\n\n",
			},
			afterIdx: 1,
			gate:     gate,
			cancel:   cancel,
			delay:    15 * time.Millisecond,
			closed:   make(chan struct{}),
		}
		resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: body}
		info.StreamSession.ObserveTransport(resp, nil)
		info.StreamDiagnostic.Observe(resp)
		info.StreamSession.ObserveHTTP(resp)

		rawUsage, _ := OaiStreamHandler(c, info, resp)
		settled := service.FinalizeStreamUsage(c, info, rawUsage)
		assert.Equal(t, "estimated", info.StreamResult.UsageSource)
		assert.Less(t, settled.CompletionTokens, 50, "drain without usage must not inflate received output")
	})

	t.Run("relay_timeout_never_drains", func(t *testing.T) {
		withStreamUsageSetting(t, operation_setting.StreamUsageSetting{Enabled: true})
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil).WithContext(ctx)
		gate := make(chan struct{})
		c.Writer = &oaiGateWriter{ResponseWriter: c.Writer, trigger: "response.created", gate: gate}
		common.SetContextKey(c, constant.ContextKeyRelayTimeoutControl, stubRelayTimeoutControl{kind: "total_timeout"})

		info := &relaycommon.RelayInfo{
			IsStream:        true,
			DisablePing:     true,
			RelayFormat:     types.RelayFormatOpenAIResponses,
			OriginModelName: "gpt-4o",
			ChannelMeta:     &relaycommon.ChannelMeta{ChannelType: constant.ChannelTypeOpenAI, UpstreamModelName: "gpt-4o"},
		}
		info.SetEstimatePromptTokens(100)
		service.BeginStreamAttempt(c, info)

		body := &stagedDrainBody{
			chunks:   []string{forkLateUsageCreated, forkLateUsageTerminal},
			afterIdx: 1,
			gate:     gate,
			cancel:   cancel,
			delay:    15 * time.Millisecond,
			closed:   make(chan struct{}),
		}
		resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: body}
		info.StreamSession.ObserveTransport(resp, nil)
		info.StreamDiagnostic.Observe(resp)
		info.StreamSession.ObserveHTTP(resp)

		rawUsage, _ := OaiResponsesStreamHandler(c, info, resp)
		_ = service.FinalizeStreamUsage(c, info, rawUsage)
		assert.False(t, info.StreamResult.Diagnostic.DeliveryEvidence.PostDisconnectDrained)
		assert.Equal(t, relaycommon.StreamEndReasonTimeout, info.StreamStatus.EndReason)
	})
}
