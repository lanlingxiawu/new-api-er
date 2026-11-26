package requestplugin

import (
	"context"
	"net/http/httptest"
	"testing"

	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestReplyStopRecordsGatewayFailureBeforeCancel(t *testing.T) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.Request = httptest.NewRequestWithContext(ctx, "POST", "/v1/chat/completions", nil)
	session := relaycommon.NewStreamSession(types.RelayFormatOpenAI)
	session.BindContext(ctx)
	session.Termination = relaycommon.NewStreamTerminationRecorder(ctx, nil, 0, 0)
	stream := relaycommon.NewStreamWriter(c.Writer, session, nil)
	stream.Header().Set("Content-Type", "text/event-stream")
	info := &relaycommon.RelayInfo{RelayFormat: types.RelayFormatOpenAI, IsStream: true, StreamSession: session, StreamWriter: stream, StreamStatus: relaycommon.NewStreamStatus()}
	w := &replyWriter{ResponseWriter: stream, c: c, info: info, format: types.RelayFormatOpenAI, cancel: cancel, recordAt: -1, check: &replyCheck{stop: &replyStop{code: "blocked", message: "Blocked"}}}
	c.Writer = w
	w.stopStream()
	service.FinalizeStreamUsage(c, info, nil)
	require.Equal(t, context.Canceled, ctx.Err())
	require.Equal(t, relaycommon.StreamEndReasonReplyStopped, session.Snapshot().Reason)
	require.True(t, session.Snapshot().ErrorDelivered)
	require.False(t, session.Snapshot().Complete)
	require.True(t, info.StreamResult.Failed)
	require.False(t, info.StreamResult.ClientGone)
	require.Contains(t, rec.Body.String(), "data: [DONE]\n\n")
}
