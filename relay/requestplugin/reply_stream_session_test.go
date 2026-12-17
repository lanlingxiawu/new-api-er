package requestplugin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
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

// TestBeginStreamAttemptResetsFinishReplyAcrossRetries verifies that reusing RelayInfo across channel retries
// clears any prior attempt's FinishReply/OnReplyDelivered callbacks when the next attempt does not install a replyWriter.
func TestBeginStreamAttemptResetsFinishReplyAcrossRetries(t *testing.T) {
	setupPlugins(t, `[]`)
	oldCalled := 0
	deliveredCalled := 0
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	info := &relaycommon.RelayInfo{
		RelayFormat:      types.RelayFormatOpenAI,
		IsStream:         true,
		FinishReply:      func() { oldCalled++ },
		OnReplyDelivered: func([]byte) { deliveredCalled++ },
	}
	service.BeginStreamAttempt(c, info)
	require.Nil(t, info.FinishReply)
	require.Nil(t, info.OnReplyDelivered)

	// Next attempt has no reply plugins configured: Reply installs no writer and returns a no-op finish.
	info.StreamSession.ObserveTransport(&http.Response{StatusCode: http.StatusOK}, nil)
	finish := Reply(c, types.RelayFormatOpenAI, info)
	require.NotNil(t, finish)
	require.Nil(t, info.FinishReply)
	finish()
	_ = service.FinalizeStreamUsage(c, info, &dto.Usage{PromptTokens: 5, CompletionTokens: 3})
	require.Zero(t, oldCalled)
	require.Zero(t, deliveredCalled)
}

// TestStreamWriterFinishReplyHoldReleaseAndEndStreamStop verifies that FinalizeStreamUsage finishes
// buffered reply output before finalizing StreamWriter/usage for both masked hold-release and endStream-stop.
func TestStreamWriterFinishReplyHoldReleaseAndEndStreamStop(t *testing.T) {
	t.Run("hold and mask released on FinalizeStreamUsage", func(t *testing.T) {
		setupReplyPlugins(t, `[{"id":"rp","name":"Reply","plugin":"rp-reply","enabled":true,"global":true,"config":{"hold":20,"words":["secret"]}}]`)
		c, rec := replyContext(t, "/v1/chat/completions", types.RelayFormatOpenAI)
		info := replyInfo(types.RelayFormatOpenAI, relayconstant.RelayModeChatCompletions)
		info.IsStream = true
		info.ChannelMeta.UpstreamModelName = "gpt-4o"
		service.BeginStreamAttempt(c, info)
		require.NotNil(t, info.StreamSession)
		info.StreamSession.ObserveTransport(&http.Response{StatusCode: http.StatusOK}, nil)
		stream := relaycommon.NewStreamWriter(c.Writer, info.StreamSession, nil)
		info.StreamWriter = stream
		c.Writer = stream
		c.Writer.Header().Set("Content-Type", "text/event-stream")
		_ = Reply(c, types.RelayFormatOpenAI, info)
		require.NotNil(t, info.FinishReply)

		frame1 := []byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hello secret world\"}}]}\n\n")
		require.NoError(t, info.StreamSession.ObserveEvent("", frame1[len("data: "):len(frame1)-2]))
		_, err := c.Writer.Write(frame1)
		require.NoError(t, err)
		// Held inside replyWriter: real words are buffered and not yet delivered.
		require.NotContains(t, rec.Body.String(), "hello")
		require.NotContains(t, rec.Body.String(), "secret")
		require.False(t, info.StreamSession.Snapshot().Effective)

		frameFinish := []byte("data: {\"choices\":[{\"index\":0,\"finish_reason\":\"stop\"}]}\n\n")
		require.NoError(t, info.StreamSession.ObserveEvent("", frameFinish[len("data: "):len(frameFinish)-2]))
		_, err = c.Writer.Write(frameFinish)
		require.NoError(t, err)
		require.NoError(t, info.StreamSession.ObserveEvent("", []byte("[DONE]")))
		_, err = c.Writer.Write([]byte("data: [DONE]\n\n"))
		require.NoError(t, err)

		usage := service.FinalizeStreamUsage(c, info, nil)
		require.NotContains(t, rec.Body.String(), "secret")
		require.Contains(t, rec.Body.String(), "hello ")
		require.True(t, info.StreamSession.Snapshot().Effective)
		require.True(t, info.StreamResult.EffectiveContent)
		require.Positive(t, info.StreamSession.Snapshot().EstimatedOutput)
		require.Positive(t, usage.CompletionTokens)
	})

	t.Run("stop triggered in endStream on FinalizeStreamUsage", func(t *testing.T) {
		setupReplyPlugins(t, `[{"id":"rp","name":"Reply","plugin":"rp-reply","enabled":true,"global":true,"config":{"hold":20,"stop":"secret","message":"Blocked at end"}}]`)
		c, rec := replyContext(t, "/v1/chat/completions", types.RelayFormatOpenAI)
		info := replyInfo(types.RelayFormatOpenAI, relayconstant.RelayModeChatCompletions)
		info.IsStream = true
		info.ChannelMeta.UpstreamModelName = "gpt-4o"
		service.BeginStreamAttempt(c, info)
		require.NotNil(t, info.StreamSession)
		info.StreamSession.ObserveTransport(&http.Response{StatusCode: http.StatusOK}, nil)
		stream := relaycommon.NewStreamWriter(c.Writer, info.StreamSession, nil)
		info.StreamWriter = stream
		c.Writer = stream
		c.Writer.Header().Set("Content-Type", "text/event-stream")
		_ = Reply(c, types.RelayFormatOpenAI, info)
		require.NotNil(t, info.FinishReply)

		frame1 := []byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"safe prefix \"}}]}\n\n")
		require.NoError(t, info.StreamSession.ObserveEvent("", frame1[len("data: "):len(frame1)-2]))
		_, err := c.Writer.Write(frame1)
		require.NoError(t, err)
		frame2 := []byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"secret\"}}]}\n\n")
		require.NoError(t, info.StreamSession.ObserveEvent("", frame2[len("data: "):len(frame2)-2]))
		_, err = c.Writer.Write(frame2)
		require.NoError(t, err)
		// Small delta (< replyCallUnits) is still buffered until FinalizeStreamUsage invokes FinishReply -> endStream.
		require.NotContains(t, rec.Body.String(), "secret")
		require.Empty(t, info.StreamSession.Snapshot().Reason)

		usage := service.FinalizeStreamUsage(c, info, nil)
		require.Equal(t, relaycommon.StreamEndReasonReplyStopped, info.StreamSession.Snapshot().Reason)
		require.Equal(t, relaycommon.StreamEndReasonReplyStopped, info.StreamStatus.EndReason)
		require.True(t, info.StreamSession.Snapshot().ErrorDelivered)
		require.True(t, info.StreamResult.Failed)
		require.Contains(t, rec.Body.String(), "Blocked at end")
		require.NotContains(t, rec.Body.String(), "secret")
		require.Zero(t, usage.TotalTokens)
	})
}
