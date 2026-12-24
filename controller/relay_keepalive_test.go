package controller

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestShouldStartPreFirstByteKeepAliveMatrix(t *testing.T) {
	pingOn := &operation_setting.GeneralSetting{PingIntervalEnabled: true, PingIntervalSeconds: 5}
	pingOff := &operation_setting.GeneralSetting{PingIntervalEnabled: false, PingIntervalSeconds: 5}

	// Non-stream or ping disabled -> always false.
	assert.False(t, shouldStartPreFirstByteKeepAlive(types.RelayFormatClaude, false, pingOn))
	assert.False(t, shouldStartPreFirstByteKeepAlive(types.RelayFormatOpenAI, true, pingOff))

	// When Keep-alive Ping is enabled, cover SSE formats that allow pings and
	// exclude Realtime WebSocket and native Gemini (DisablePing=true).
	assert.True(t, shouldStartPreFirstByteKeepAlive(types.RelayFormatClaude, true, pingOn))
	assert.True(t, shouldStartPreFirstByteKeepAlive(types.RelayFormatOpenAI, true, pingOn))
	assert.True(t, shouldStartPreFirstByteKeepAlive(types.RelayFormatOpenAIResponses, true, pingOn))
	assert.False(t, shouldStartPreFirstByteKeepAlive(types.RelayFormatGemini, true, pingOn))
	assert.False(t, shouldStartPreFirstByteKeepAlive(types.RelayFormatOpenAIRealtime, true, pingOn))
}

func TestPreFirstByteKeepAliveFastErrorVsSlowTTFB(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("fast_error_before_first_tick_clears_sse_headers_and_returns_json", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)

		stop := helper.StartStreamKeepAlive(c, 2*time.Second)
		stop()

		require.False(t, c.Writer.Written())
		helper.ClearEventStreamHeaders(c)
		c.JSON(http.StatusTooManyRequests, gin.H{"error": gin.H{"message": "rate limited"}})

		assert.Equal(t, http.StatusTooManyRequests, rec.Code)
		assert.Contains(t, rec.Header().Get("Content-Type"), "application/json")
		assert.NotContains(t, rec.Body.String(), ": PING")
	})

	t.Run("slow_ttfb_emits_sse_ping_comment", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)

		stop := helper.StartStreamKeepAlive(c, 20*time.Millisecond)
		time.Sleep(80 * time.Millisecond)
		stop()

		assert.True(t, c.Writer.Written())
		assert.Contains(t, rec.Header().Get("Content-Type"), "text/event-stream")
		assert.Contains(t, rec.Body.String(), ": PING\n\n")
	})

	t.Run("keepalive_ping_alone_does_not_block_retries_until_business_write", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)

		stop := helper.StartStreamKeepAlive(c, 15*time.Millisecond)
		defer stop()
		time.Sleep(50 * time.Millisecond)

		require.True(t, c.Writer.Written(), "ping should have flushed the SSE stream")
		assert.False(t, common.ResponseCommitted(c.Writer), "keepalive ping must not count as a committed business response")
		retryableErr := types.InitOpenAIError(types.ErrorCodeBadResponseStatusCode, http.StatusBadGateway)
		decision := service.DecideRelayRetry(c, retryableErr, 2)
		assert.Equal(t, "retry", decision.Action)

		_, err := c.Writer.Write([]byte("data: hello\n\n"))
		require.NoError(t, err)
		assert.True(t, common.ResponseCommitted(c.Writer))
		afterWrite := service.DecideRelayRetry(c, retryableErr, 2)
		assert.Equal(t, "stop", afterWrite.Action)
		assert.Equal(t, "response_committed", afterWrite.Reason)
	})
}
