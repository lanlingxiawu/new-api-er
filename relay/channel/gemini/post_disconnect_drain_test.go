package gemini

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

type stagedGeminiDrainBody struct {
	mu       sync.Mutex
	chunks   []string
	afterIdx int
	gate     <-chan struct{}
	cancel   context.CancelFunc
	delay    time.Duration
	closed   chan struct{}
	once     sync.Once
}

func (b *stagedGeminiDrainBody) Read(p []byte) (int, error) {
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

func (b *stagedGeminiDrainBody) Close() error {
	b.once.Do(func() { close(b.closed) })
	return nil
}

type geminiGateWriter struct {
	gin.ResponseWriter
	trigger string
	gate    chan struct{}
	once    sync.Once
}

func (w *geminiGateWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	if strings.Contains(string(p), w.trigger) {
		w.once.Do(func() { close(w.gate) })
	}
	return n, err
}

func (w *geminiGateWriter) WriteString(s string) (int, error) {
	return w.Write([]byte(s))
}

func TestGeminiPostDisconnectDrainCapturesLateUsageMetadata(t *testing.T) {
	gin.SetMode(gin.TestMode)
	prev := operation_setting.GetStreamUsageSetting()
	t.Cleanup(func() { operation_setting.ReplaceStreamUsageSetting(prev) })
	operation_setting.ReplaceStreamUsageSetting(operation_setting.StreamUsageSetting{Enabled: true})

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-pro:streamGenerateContent", nil).WithContext(ctx)
	gate := make(chan struct{})
	c.Writer = &geminiGateWriter{ResponseWriter: c.Writer, trigger: "STOP", gate: gate}

	info := &relaycommon.RelayInfo{
		IsStream:        true,
		DisablePing:     true,
		RelayFormat:     types.RelayFormatGemini,
		OriginModelName: "gemini-2.5-pro",
		ChannelMeta:     &relaycommon.ChannelMeta{ChannelType: constant.ChannelTypeGemini, UpstreamModelName: "gemini-2.5-pro"},
	}
	info.SetEstimatePromptTokens(999)
	service.BeginStreamAttempt(c, info)

	body := &stagedGeminiDrainBody{
		chunks: []string{
			`data: {"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"hello"}]}}]}` + "\n\n",
			`data: {"candidates":[{"index":0,"finishReason":"STOP"}]}` + "\n\n",
			`data: {"usageMetadata":{"promptTokenCount":1500,"candidatesTokenCount":320,"cachedContentTokenCount":1000,"thoughtsTokenCount":50,"totalTokenCount":1870}}` + "\n\n",
		},
		afterIdx: 2,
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

	rawUsage, apiErr := GeminiChatStreamHandler(c, info, resp)
	require.Nil(t, apiErr)
	settled := service.FinalizeStreamUsage(c, info, rawUsage)

	assert.Equal(t, relaycommon.StreamEndReasonClientGone, info.StreamStatus.EndReason)
	assert.Equal(t, "upstream", info.StreamResult.UsageSource)
	assert.Equal(t, 1500, settled.PromptTokens)
	assert.Equal(t, 370, settled.CompletionTokens) // 320 candidates + 50 thoughts
	assert.Equal(t, 1000, settled.PromptTokensDetails.CachedTokens)
	assert.Equal(t, 50, settled.CompletionTokenDetails.ReasoningTokens)
	require.NotNil(t, info.StreamResult.Diagnostic.DeliveryEvidence)
	assert.True(t, info.StreamResult.Diagnostic.DeliveryEvidence.PostDisconnectDrained)
	assert.True(t, info.StreamResult.Diagnostic.DeliveryEvidence.PostDisconnectDrainCapturedUsage)
}
