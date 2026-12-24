package common

import (
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// TestStreamWriterTerminalUsageGrantIsOneShot 验证终止用量帧放行仅生效一次，且未使用的放行可被清除，
// 不会让失败流之后的上游晚到用量尾帧被放出。
func TestStreamWriterTerminalUsageGrantIsOneShot(t *testing.T) {
	const usageTail = "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":1,\"total_tokens\":2}}\n\n"
	newFailedWriter := func() (*httptest.ResponseRecorder, *StreamWriter) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		s := NewStreamSession(types.RelayFormatOpenAI)
		w := NewStreamWriter(c.Writer, s, nil)
		w.Header().Set("Content-Type", "text/event-stream")
		s.EndRead(io.EOF) // 未完成即结束：流进入失败状态。
		return rec, w
	}

	t.Run("no_grant_blocks_usage_tail", func(t *testing.T) {
		rec, w := newFailedWriter()
		_, err := w.Write([]byte(usageTail))
		require.NoError(t, err)
		require.NotContains(t, rec.Body.String(), `"usage"`)
	})

	t.Run("grant_allows_exactly_one_usage_tail", func(t *testing.T) {
		rec, w := newFailedWriter()
		w.AllowTerminalUsageFrame()
		_, err := w.Write([]byte(usageTail + usageTail))
		require.NoError(t, err)
		require.Equal(t, 1, strings.Count(rec.Body.String(), `"usage"`))
	})

	t.Run("cleared_grant_does_not_linger", func(t *testing.T) {
		rec, w := newFailedWriter()
		w.AllowTerminalUsageFrame()
		w.ClearTerminalUsageFrame()
		_, err := w.Write([]byte(usageTail))
		require.NoError(t, err)
		require.NotContains(t, rec.Body.String(), `"usage"`)
	})
}
