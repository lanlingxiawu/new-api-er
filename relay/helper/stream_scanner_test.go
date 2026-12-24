package helper

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type headerCommitWriter struct {
	*httptest.ResponseRecorder
	headerStarted chan struct{}
	once          sync.Once
}

func (w *headerCommitWriter) WriteHeader(code int) {
	// Let the scanner start while the first keepalive snapshots the headers.
	w.once.Do(func() { close(w.headerStarted) })
	w.ResponseRecorder.WriteHeader(code)
}

func TestStreamScannerHandler_RequestKeepAliveHandoff(t *testing.T) {
	settings := operation_setting.GetGeneralSetting()
	previousEnabled, previousInterval := settings.PingIntervalEnabled, settings.PingIntervalSeconds
	settings.PingIntervalEnabled, settings.PingIntervalSeconds = true, 60
	t.Cleanup(func() {
		settings.PingIntervalEnabled, settings.PingIntervalSeconds = previousEnabled, previousInterval
	})

	for _, test := range []struct {
		name        string
		interval    time.Duration
		waitForPing bool
	}{
		{name: "before first keepalive", interval: time.Hour},
		{name: "during header commit", interval: time.Millisecond, waitForPing: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			writer := &headerCommitWriter{
				ResponseRecorder: httptest.NewRecorder(),
				headerStarted:    make(chan struct{}),
			}
			c, _ := gin.CreateTestContext(writer)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			stop := StartStreamKeepAlive(c, test.interval)
			defer stop()
			if test.waitForPing {
				select {
				case <-writer.headerStarted:
				case <-time.After(time.Second):
					t.Fatal("keepalive did not start")
				}
			}

			resp := &http.Response{
				Header: http.Header{
					"X-Reasoning-Included": {"true"},
					"X-Codex-Turn-State":   {"turn-state"},
				},
				Body: io.NopCloser(strings.NewReader("data: chunk\n\ndata: [DONE]\n\n")),
			}
			info := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{}}
			var received []string
			StreamScannerHandler(c, resp, info, func(data string, _ *StreamResult) {
				received = append(received, data)
				assert.NoError(t, StringData(c, data))
			})
			stop()

			require.NotNil(t, info.StreamStatus)
			assert.True(t, info.StreamStatus.IsNormalEnd())
			assert.Equal(t, []string{"chunk"}, received)
			assert.True(t, strings.HasSuffix(writer.Body.String(), "data: chunk\n\n"))
			if test.waitForPing {
				assert.True(t, strings.HasPrefix(writer.Body.String(), ": PING\n\n"))
			} else {
				assert.Equal(t, "data: chunk\n\n", writer.Body.String())
				assert.Equal(t, "true", writer.Result().Header.Get("X-Reasoning-Included"))
				assert.Equal(t, "turn-state", writer.Result().Header.Get("X-Codex-Turn-State"))
			}
		})
	}
}

func init() {
	gin.SetMode(gin.TestMode)
	if constant.StreamingTimeout == 0 {
		constant.StreamingTimeout = 30
	}
}

type relayTimeoutStateStub string

func (state relayTimeoutStateStub) RelayTimeoutKind() string { return string(state) }

type deadlineResponseWriter struct {
	header http.Header
}

func (writer *deadlineResponseWriter) Header() http.Header {
	return writer.header
}

func (writer *deadlineResponseWriter) Write([]byte) (int, error) {
	return 0, context.DeadlineExceeded
}

func (writer *deadlineResponseWriter) WriteHeader(int) {}

func setupStreamTest(t *testing.T, body io.Reader) (*gin.Context, *http.Response, *relaycommon.RelayInfo) {
	t.Helper()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	resp := &http.Response{Body: io.NopCloser(body)}
	info := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{}}
	return c, resp, info
}

func buildSSEBody(n int) string {
	var b strings.Builder
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, "data: {\"id\":%d,\"choices\":[{\"delta\":{\"content\":\"token_%d\"}}]}\n", i, i)
	}
	b.WriteString("data: [DONE]\n")
	return b.String()
}

// ---------- Scanner buffer sizing ----------

func TestGetScannerBufferSize(t *testing.T) {
	old := constant.StreamScannerMaxBufferMB
	t.Cleanup(func() { constant.StreamScannerMaxBufferMB = old })

	constant.StreamScannerMaxBufferMB = 0
	require.Equal(t, DefaultMaxScannerBufferSize, getScannerBufferSize())

	constant.StreamScannerMaxBufferMB = 4
	require.Equal(t, 4<<20, getScannerBufferSize())
}

func TestNewStreamScanner_AllowsLargeStreamLine(t *testing.T) {
	old := constant.StreamScannerMaxBufferMB
	constant.StreamScannerMaxBufferMB = 1
	t.Cleanup(func() { constant.StreamScannerMaxBufferMB = old })

	payload := strings.Repeat("x", 128<<10)
	scanner := NewStreamScanner(strings.NewReader("data: " + payload + "\n"))
	scanner.Split(bufio.ScanLines)
	require.True(t, scanner.Scan())
	assert.Equal(t, "data: "+payload, scanner.Text())
	require.NoError(t, scanner.Err())
}

func TestExtendWriteDeadline_NoPanicOnRecorder(t *testing.T) {
	c, _, _ := setupStreamTest(t, strings.NewReader(""))
	assert.NotPanics(t, func() { ExtendWriteDeadline(c) })
	assert.NotPanics(t, func() { ExtendWriteDeadline(nil) })
}

// ---------- Basic correctness ----------

func TestStreamScannerHandler_NilInputs(t *testing.T) {
	c, _, info := setupStreamTest(t, strings.NewReader(""))
	// nil resp and nil handler both return without side effects.
	StreamScannerHandler(c, nil, info, func(data string, sr *StreamResult) {})
	StreamScannerHandler(c, &http.Response{Body: io.NopCloser(strings.NewReader(""))}, info, nil)
}

func TestStreamScannerHandler_EmptyBody(t *testing.T) {
	c, resp, info := setupStreamTest(t, strings.NewReader(""))
	var called atomic.Bool
	StreamScannerHandler(c, resp, info, func(data string, sr *StreamResult) { called.Store(true) })
	assert.False(t, called.Load())
	require.NotNil(t, info.StreamStatus)
	assert.Equal(t, relaycommon.StreamEndReasonEOF, info.StreamStatus.EndReason)
}

func TestStreamScannerHandler_ManyChunks(t *testing.T) {
	const numChunks = 1000
	c, resp, info := setupStreamTest(t, strings.NewReader(buildSSEBody(numChunks)))
	var count atomic.Int64
	StreamScannerHandler(c, resp, info, func(data string, sr *StreamResult) { count.Add(1) })
	assert.Equal(t, int64(numChunks), count.Load())
	assert.Equal(t, numChunks, info.ReceivedResponseCount)
}

func TestStreamScannerHandler_OrderPreserved(t *testing.T) {
	const numChunks = 300
	c, resp, info := setupStreamTest(t, strings.NewReader(buildSSEBody(numChunks)))
	var mu sync.Mutex
	received := make([]string, 0, numChunks)
	StreamScannerHandler(c, resp, info, func(data string, sr *StreamResult) {
		mu.Lock()
		received = append(received, data)
		mu.Unlock()
	})
	require.Len(t, received, numChunks)
	for i := 0; i < numChunks; i++ {
		expected := fmt.Sprintf("{\"id\":%d,\"choices\":[{\"delta\":{\"content\":\"token_%d\"}}]}", i, i)
		assert.Equal(t, expected, received[i])
	}
}

func TestStreamScannerHandler_DoneStopsScanner(t *testing.T) {
	for _, test := range []struct {
		name string
		line string
		want []string
	}{
		{name: "bare", line: "[DONE]", want: []string{"before"}},
		{name: "bare with whitespace", line: " \t[DONE] \t\r", want: []string{"before"}},
		{name: "data prefixed", line: "data: [DONE]", want: []string{"before"}},
		{name: "data without space", line: "data:[DONE]", want: []string{"before"}},
		{name: "data with whitespace", line: "data: \t[DONE] \t\r", want: []string{"before"}},
		{name: "bare prefix is not done", line: "[DONE]extra", want: []string{"before", "after"}},
		{name: "data prefix is not done", line: "data: [DONE]extra", want: []string{"before", "[DONE]extra", "after"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			body := "data: before\n" + test.line + "\ndata: after\ndata: [DONE]\n"
			c, resp, info := setupStreamTest(t, strings.NewReader(body))
			info.DisablePing = true

			var received []string
			StreamScannerHandler(c, resp, info, func(data string, _ *StreamResult) {
				received = append(received, data)
			})

			assert.Equal(t, test.want, received)
			require.NotNil(t, info.StreamStatus)
			assert.Equal(t, relaycommon.StreamEndReasonDone, info.StreamStatus.EndReason)
			assert.NoError(t, info.StreamStatus.EndError)
			assert.Equal(t, len(test.want), info.ReceivedResponseCount)
		})
	}
}

func TestStreamScannerHandler_SkipsNonDataLines(t *testing.T) {
	var b strings.Builder
	b.WriteString(": comment line\n")
	b.WriteString("event: message\n")
	b.WriteString("id: 12345\n")
	b.WriteString("x\n")     // < 6 chars, skipped
	b.WriteString("data:\n") // becomes empty after trim, skipped
	for i := 0; i < 100; i++ {
		fmt.Fprintf(&b, "data: payload_%d\n", i)
	}
	b.WriteString("data: [DONE]\n")
	c, resp, info := setupStreamTest(t, strings.NewReader(b.String()))
	var count atomic.Int64
	StreamScannerHandler(c, resp, info, func(data string, sr *StreamResult) { count.Add(1) })
	assert.Equal(t, int64(100), count.Load())
}

func TestStreamScannerHandler_DataWithExtraSpaces(t *testing.T) {
	body := "data:   {\"trimmed\":true}  \ndata: [DONE]\n"
	c, resp, info := setupStreamTest(t, strings.NewReader(body))
	var got string
	StreamScannerHandler(c, resp, info, func(data string, sr *StreamResult) { got = data })
	assert.Equal(t, "{\"trimmed\":true}", got)
}

// ---------- StreamResult stop / done via handler ----------

func TestStreamScannerHandler_HandlerStop(t *testing.T) {
	const stopAt int64 = 50
	c, resp, info := setupStreamTest(t, strings.NewReader(buildSSEBody(200)))
	var count atomic.Int64
	StreamScannerHandler(c, resp, info, func(data string, sr *StreamResult) {
		if count.Add(1) >= stopAt {
			sr.Stop(fmt.Errorf("fatal"))
		}
	})
	assert.Equal(t, stopAt, count.Load())
	require.NotNil(t, info.StreamStatus)
	assert.Equal(t, relaycommon.StreamEndReasonHandlerStop, info.StreamStatus.EndReason)
	assert.True(t, info.StreamStatus.HasErrors())
}

func TestStreamScannerHandler_HandlerDone(t *testing.T) {
	c, resp, info := setupStreamTest(t, strings.NewReader(buildSSEBody(20)))
	var count atomic.Int64
	StreamScannerHandler(c, resp, info, func(data string, sr *StreamResult) {
		if count.Add(1) >= 5 {
			sr.Done()
		}
	})
	assert.Equal(t, int64(5), count.Load())
	require.NotNil(t, info.StreamStatus)
	assert.Equal(t, relaycommon.StreamEndReasonDone, info.StreamStatus.EndReason)
	assert.False(t, info.StreamStatus.HasErrors())
}

func TestStreamScannerHandler_SoftErrors(t *testing.T) {
	c, resp, info := setupStreamTest(t, strings.NewReader(buildSSEBody(10)))
	StreamScannerHandler(c, resp, info, func(data string, sr *StreamResult) {
		sr.Error(fmt.Errorf("soft"))
	})
	require.NotNil(t, info.StreamStatus)
	assert.True(t, info.StreamStatus.HasErrors())
	assert.Equal(t, 10, info.StreamStatus.TotalErrorCount())
}

// ---------- StreamStatus lifecycle ----------

func TestStreamScannerHandler_StreamStatus_InitializedIfNil(t *testing.T) {
	c, resp, info := setupStreamTest(t, strings.NewReader(buildSSEBody(1)))
	assert.Nil(t, info.StreamStatus)
	StreamScannerHandler(c, resp, info, func(data string, sr *StreamResult) {})
	assert.NotNil(t, info.StreamStatus)
}

func TestStreamScannerHandler_StreamStatus_ReplacesPreInitialized(t *testing.T) {
	c, resp, info := setupStreamTest(t, strings.NewReader(buildSSEBody(5)))
	info.StreamStatus = relaycommon.NewStreamStatus()
	info.StreamStatus.RecordError("pre-existing")
	StreamScannerHandler(c, resp, info, func(data string, sr *StreamResult) {})
	assert.Equal(t, relaycommon.StreamEndReasonDone, info.StreamStatus.EndReason)
	assert.Equal(t, 0, info.StreamStatus.TotalErrorCount())
}

func TestStreamScannerHandler_MainModePreservesPassiveErrorStatus(t *testing.T) {
	c, resp, info := setupStreamTest(t, strings.NewReader(buildSSEBody(1)))
	info.StreamProcessingOwner = relaycommon.StreamOwnerMain
	status := relaycommon.NewStreamStatus()
	info.StreamStatus = status
	capture := relaycommon.NewStreamResponseCapture(1)
	capture.PassiveStatus = status
	info.StreamDiagnostic = capture
	info.StreamSession = relaycommon.NewStreamSession("")
	info.StreamSession.SetValidationEnabled(false)
	info.StreamSession.Status = status
	info.StreamSession.Capture = capture
	StreamScannerHandler(c, resp, info, func(data string, sr *StreamResult) {
		sr.Error(fmt.Errorf("actual upstream parse failure"))
	})
	require.Same(t, status, info.StreamStatus)
	require.Equal(t, 1, info.StreamStatus.TotalErrorCount())
	require.Contains(t, capture.Snapshot().Error, "actual upstream parse failure")
	require.Nil(t, info.StreamResult)
}

func TestStreamScannerHandler_StreamStatus_EOFWithoutDone(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 5; i++ {
		fmt.Fprintf(&b, "data: {\"id\":%d}\n", i)
	}
	c, resp, info := setupStreamTest(t, strings.NewReader(b.String()))
	StreamScannerHandler(c, resp, info, func(data string, sr *StreamResult) {})
	require.NotNil(t, info.StreamStatus)
	assert.Equal(t, relaycommon.StreamEndReasonEOF, info.StreamStatus.EndReason)
	assert.True(t, info.StreamStatus.IsNormalEnd())
}

func TestStreamScannerHandler_StreamStatus_Timeout(t *testing.T) {
	old := constant.StreamingTimeout
	constant.StreamingTimeout = 1
	t.Cleanup(func() { constant.StreamingTimeout = old })

	pr, pw := io.Pipe()
	go func() {
		fmt.Fprint(pw, "data: {\"id\":1}\n")
		time.Sleep(2 * time.Second)
		pw.Close()
	}()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	resp := &http.Response{Body: pr}
	info := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{}}

	done := make(chan struct{})
	go func() {
		StreamScannerHandler(c, resp, info, func(data string, sr *StreamResult) {})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out")
	}
	require.NotNil(t, info.StreamStatus)
	assert.Equal(t, relaycommon.StreamEndReasonTimeout, info.StreamStatus.EndReason)
	assert.False(t, info.StreamStatus.IsNormalEnd())
}

// ---------- Client disconnect ----------

func TestStreamScannerHandler_ClientCancelAbortsUpstreamAndReturns(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pr, pw := io.Pipe()
	t.Cleanup(func() { _ = pr.Close(); _ = pw.Close() })

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil).WithContext(ctx)
	resp := &http.Response{Body: pr}
	info := &relaycommon.RelayInfo{DisablePing: true, ChannelMeta: &relaycommon.ChannelMeta{}}

	var count atomic.Int64
	firstHandled := make(chan struct{})
	done := make(chan struct{})
	go func() {
		StreamScannerHandler(c, resp, info, func(data string, sr *StreamResult) {
			count.Add(1)
			_ = StringData(c, data)
			if data == "first" {
				close(firstHandled)
			}
		})
		close(done)
	}()

	_, err := fmt.Fprint(pw, "data: first\n")
	require.NoError(t, err)
	select {
	case <-firstHandled:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for first chunk")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not return after disconnect")
	}
	_, err = fmt.Fprint(pw, "data: second\n")
	require.ErrorIs(t, err, io.ErrClosedPipe)
	assert.Equal(t, int64(1), count.Load())
	require.NotNil(t, info.StreamStatus)
	assert.Equal(t, relaycommon.StreamEndReasonClientGone, info.StreamStatus.EndReason)
	body := rec.Body.String()
	assert.Contains(t, body, "first")
	assert.NotContains(t, body, "second")
}

func TestStreamScannerHandler_OwnedDeadlineUsesTimeoutEndReason(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	pr, pw := io.Pipe()
	t.Cleanup(func() { _ = pr.Close(); _ = pw.Close() })

	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil).WithContext(ctx)
	common.SetContextKey(c, constant.ContextKeyRelayTimeoutControl, relayTimeoutStateStub("response_timeout"))
	resp := &http.Response{Body: pr}
	info := &relaycommon.RelayInfo{DisablePing: true, ChannelMeta: &relaycommon.ChannelMeta{}}

	done := make(chan struct{})
	go func() {
		StreamScannerHandler(c, resp, info, func(data string, sr *StreamResult) {})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		require.Fail(t, "handler did not return after configured deadline")
	}
	require.NotNil(t, info.StreamStatus)
	assert.Equal(t, relaycommon.StreamEndReasonTimeout, info.StreamStatus.EndReason)
}

func TestStreamScannerHandler_PingWriteFailurePreservesOwnedTimeoutReason(t *testing.T) {
	oldSetting := *operation_setting.GetGeneralSetting()
	setting := oldSetting
	setting.PingIntervalEnabled = true
	setting.PingIntervalSeconds = 1
	operation_setting.ReplaceGeneralSetting(setting)
	t.Cleanup(func() { operation_setting.ReplaceGeneralSetting(oldSetting) })

	reader, writer := io.Pipe()
	t.Cleanup(func() { _ = reader.Close(); _ = writer.Close() })
	go func() {
		time.Sleep(1200 * time.Millisecond)
		_ = writer.Close()
	}()

	c, _ := gin.CreateTestContext(&deadlineResponseWriter{header: make(http.Header)})
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	common.SetContextKey(c, constant.ContextKeyRelayTimeoutControl, relayTimeoutStateStub("response_timeout"))
	resp := &http.Response{Body: reader}
	info := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{}}

	done := make(chan struct{})
	go func() {
		StreamScannerHandler(c, resp, info, func(data string, sr *StreamResult) {})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		require.Fail(t, "stream scanner did not stop")
	}
	require.NotNil(t, info.StreamStatus)
	assert.Equal(t, relaycommon.StreamEndReasonTimeout, info.StreamStatus.EndReason)
}

// ---------- Ping ----------

func TestStreamScannerHandler_PingSentDuringSlowUpstream(t *testing.T) {
	oldSetting := *operation_setting.GetGeneralSetting()
	setting := oldSetting
	setting.PingIntervalEnabled = true
	setting.PingIntervalSeconds = 1
	operation_setting.ReplaceGeneralSetting(setting)
	t.Cleanup(func() { operation_setting.ReplaceGeneralSetting(oldSetting) })

	pr, pw := io.Pipe()
	go func() {
		defer pw.Close()
		for i := 0; i < 4; i++ {
			fmt.Fprintf(pw, "data: chunk_%d\n", i)
			time.Sleep(400 * time.Millisecond)
		}
		fmt.Fprint(pw, "data: [DONE]\n")
	}()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	resp := &http.Response{Body: pr}
	info := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{}}

	var count atomic.Int64
	done := make(chan struct{})
	go func() {
		StreamScannerHandler(c, resp, info, func(data string, sr *StreamResult) { count.Add(1) })
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out")
	}
	assert.Equal(t, int64(4), count.Load())
	assert.GreaterOrEqual(t, strings.Count(rec.Body.String(), ": PING"), 1)
}

func TestStreamScannerHandler_PingDisabledByRelayInfo(t *testing.T) {
	oldSetting := *operation_setting.GetGeneralSetting()
	setting := oldSetting
	setting.PingIntervalEnabled = true
	setting.PingIntervalSeconds = 1
	operation_setting.ReplaceGeneralSetting(setting)
	t.Cleanup(func() { operation_setting.ReplaceGeneralSetting(oldSetting) })

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	resp := &http.Response{Body: io.NopCloser(strings.NewReader(buildSSEBody(5)))}
	info := &relaycommon.RelayInfo{DisablePing: true, ChannelMeta: &relaycommon.ChannelMeta{}}

	var count atomic.Int64
	done := make(chan struct{})
	go func() {
		StreamScannerHandler(c, resp, info, func(data string, sr *StreamResult) { count.Add(1) })
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out")
	}
	assert.Equal(t, int64(5), count.Load())
	assert.Equal(t, 0, strings.Count(rec.Body.String(), ": PING"))
}

// A stream without a single data event is recorded with what the upstream
// sent instead; the event count is cumulative across retry attempts.
func TestStreamScannerHandler_EndedWithoutEvent(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name     string
		body     string
		received int
		want     bool
		wantText string
	}{
		{name: "JSON error body", body: "{\"error\":{\"message\":\"overloaded\"}}\n", want: true, wantText: `{"error":{"message":"overloaded"}}`},
		{name: "SSE fields and DONE only", body: ": keepalive\nevent: ping\nid: 1\nretry: 10\n\ndata: [DONE]\n", want: true},
		{name: "empty body on a retry", received: 3, want: true},
		{name: "one data event", body: "data: {\"x\":1}\nnot an event\n", want: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			c, resp, info := setupStreamTest(t, strings.NewReader(test.body))
			info.ReceivedResponseCount = test.received

			StreamScannerHandler(c, resp, info, func(data string, sr *StreamResult) {})

			assert.Equal(t, test.want, info.StreamStatus.EndedWithoutEvent())
			assert.Equal(t, test.wantText, info.StreamStatus.NonEventText())
		})
	}
}

// A client that leaves first does not make an empty stream, because the
// upstream may still have been working on the request.
func TestStreamScannerHandler_ClientGoneIsNotEndedWithoutEvent(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	pr, pw := io.Pipe()
	t.Cleanup(func() {
		_ = pr.Close()
		_ = pw.Close()
	})
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil).WithContext(ctx)
	info := &relaycommon.RelayInfo{DisablePing: true, ChannelMeta: &relaycommon.ChannelMeta{}}
	cancel()

	StreamScannerHandler(c, &http.Response{Body: pr}, info, func(data string, sr *StreamResult) {})

	assert.Equal(t, relaycommon.StreamEndReasonClientGone, info.StreamStatus.EndReason)
	assert.False(t, info.StreamStatus.EndedWithoutEvent())
}

func TestNewStreamScannerCallerLimit(t *testing.T) {
	// The smaller buffer must actually constrain a line; a preallocated 64 KiB
	// buffer would otherwise bypass this caller's 1 KiB limit in bufio.Scanner.
	scanner := NewStreamScanner(strings.NewReader(strings.Repeat("x", 2048)+"\n"), 1024)
	assert.False(t, scanner.Scan())
	require.Error(t, scanner.Err())
	scanner = NewStreamScanner(strings.NewReader("data: ok\n"), 1024)
	require.True(t, scanner.Scan())
	assert.Equal(t, "data: ok", scanner.Text())
	require.NoError(t, scanner.Err())
}

// ---------- Write deadlines ----------

type deadlineRecorder struct {
	*httptest.ResponseRecorder
	deadlines []time.Time
}

func (r *deadlineRecorder) SetWriteDeadline(deadline time.Time) error {
	r.deadlines = append(r.deadlines, deadline)
	return nil
}

func TestStreamWriteBudget(t *testing.T) {
	start := time.Unix(1_800_000_000, 0)
	var budget StreamWriteBudget
	steps := []struct {
		name  string
		at    time.Duration
		bytes int
		want  time.Duration
	}{
		{"small event", 0, 8 << 10, 31 * time.Second},
		{"image event gets the time a slow client needs", 0, 3600 << 10, 481 * time.Second},
		{"next write keeps the image budget", 60 * time.Second, 8 << 10, 482 * time.Second},
		{"budget starts over once it ran out", 600 * time.Second, 8 << 10, 631 * time.Second},
	}
	for _, step := range steps {
		assert.Equal(t, start.Add(step.want), budget.Deadline(start.Add(step.at), step.bytes), step.name)
	}
}

func TestSetEventStreamHeadersBoundsStreamWritesByBudget(t *testing.T) {
	recorder := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/generations", nil)
	SetEventStreamHeaders(c)

	before := time.Now()
	require.NoError(t, StringData(c, strings.Repeat("A", 3600<<10)))

	require.NotEmpty(t, recorder.deadlines)
	assert.False(t, recorder.deadlines[0].Before(before.Add(streamWriteTimeout+450*time.Second)))
	assert.Contains(t, recorder.Body.String(), "data: AAAA")
}

func TestStreamScannerHandler_WithFirstResponsePredicate(t *testing.T) {
	t.Parallel()

	newPendingInfo := func(t *testing.T, c *gin.Context) *relaycommon.RelayInfo {
		t.Helper()
		stream := true
		info, err := relaycommon.GenRelayInfo(c, types.RelayFormatOpenAI, &dto.GeneralOpenAIRequest{Model: "gpt-4o", Stream: &stream}, nil)
		require.NoError(t, err)
		return info
	}

	t.Run("delays first response until predicate matches and stops evaluating after latch", func(t *testing.T) {
		t.Parallel()
		pr, pw := io.Pipe()
		go func() {
			defer pw.Close()
			_, _ = fmt.Fprint(pw, "data: empty-1\n\n")
			time.Sleep(80 * time.Millisecond)
			_, _ = fmt.Fprint(pw, "data: token-1\n\n")
			_, _ = fmt.Fprint(pw, "data: token-2\n\n")
			_, _ = fmt.Fprint(pw, "data: [DONE]\n\n")
		}()

		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		info := newPendingInfo(t, c)
		resp := &http.Response{Body: pr}

		var predCalls atomic.Int64
		var received []string
		StreamScannerHandler(c, resp, info, func(data string, _ *StreamResult) {
			received = append(received, data)
		}, WithFirstResponsePredicate(func(data string) bool {
			predCalls.Add(1)
			return strings.HasPrefix(data, "token-")
		}))

		assert.Equal(t, []string{"empty-1", "token-1", "token-2"}, received)
		assert.Equal(t, int64(2), predCalls.Load(), "predicate should not be called after latching")
		assert.True(t, info.HasSendResponse())
		assert.GreaterOrEqual(t, info.FirstResponseTime.Sub(info.StartTime), 70*time.Millisecond)
	})

	t.Run("leaves first response unset when no chunk matches", func(t *testing.T) {
		t.Parallel()
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		info := newPendingInfo(t, c)
		resp := &http.Response{Body: io.NopCloser(strings.NewReader("data: empty-1\n\ndata: empty-2\n\ndata: [DONE]\n\n"))}

		StreamScannerHandler(c, resp, info, func(string, *StreamResult) {}, WithFirstResponsePredicate(func(string) bool {
			return false
		}))

		assert.False(t, info.HasSendResponse())
		assert.True(t, info.IsFirstResponsePending())
		assert.Equal(t, 2, info.ReceivedResponseCount)
	})

	t.Run("managed stream honors predicate and preserves StreamStatus reference", func(t *testing.T) {
		t.Parallel()
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		info := newPendingInfo(t, c)
		// Shift StartTime back so Windows' 15.6ms clock granularity cannot make
		// FirstResponseTime equal StartTime during an in-memory read.
		info.StartTime = info.StartTime.Add(-time.Second)
		info.StreamSession = relaycommon.NewStreamSession(types.RelayFormatOpenAI)
		info.StreamSession.BindContext(c.Request.Context())
		info.StreamStatus = relaycommon.NewStreamStatus()
		info.StreamSession.Status = info.StreamStatus
		originalStatus := info.StreamStatus

		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/event-stream"}},
			Body: io.NopCloser(strings.NewReader(
				`data: {"choices":[{"delta":{"role":"assistant"}}]}` + "\n\n" +
					`data: {"choices":[{"delta":{"content":"hi"}}]}` + "\n\n" +
					`data: {"choices":[{"delta":{"content":"!"}}]}` + "\n\n" +
					"data: [DONE]\n\n",
			)),
		}

		var predCalls atomic.Int64
		StreamScannerHandler(c, resp, info, func(string, *StreamResult) {}, WithFirstResponsePredicate(func(data string) bool {
			predCalls.Add(1)
			return strings.Contains(data, `"content"`)
		}))

		assert.Equal(t, int64(2), predCalls.Load())
		assert.True(t, info.HasSendResponse())
		assert.Same(t, originalStatus, info.StreamStatus)
		assert.Same(t, originalStatus, info.StreamSession.Status)
	})
}
