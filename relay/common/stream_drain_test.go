package common

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type spyCloser struct {
	closed bool
}

func (s *spyCloser) Close() error {
	s.closed = true
	return nil
}

func TestPostDisconnectDrainSlotCap(t *testing.T) {
	require.Zero(t, PostDisconnectDrainInFlight())
	assert.False(t, AcquirePostDisconnectDrainSlot(0))
	assert.False(t, AcquirePostDisconnectDrainSlot(-1))

	require.True(t, AcquirePostDisconnectDrainSlot(2))
	require.True(t, AcquirePostDisconnectDrainSlot(2))
	assert.False(t, AcquirePostDisconnectDrainSlot(2))
	assert.Equal(t, int64(2), PostDisconnectDrainInFlight())

	ReleasePostDisconnectDrainSlot()
	assert.Equal(t, int64(1), PostDisconnectDrainInFlight())
	require.True(t, AcquirePostDisconnectDrainSlot(2))
	ReleasePostDisconnectDrainSlot()
	ReleasePostDisconnectDrainSlot()
	ReleasePostDisconnectDrainSlot() // extra release must clamp at 0
	assert.Zero(t, PostDisconnectDrainInFlight())

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				if AcquirePostDisconnectDrainSlot(4) {
					assert.LessOrEqual(t, PostDisconnectDrainInFlight(), int64(4))
					ReleasePostDisconnectDrainSlot()
				}
			}
		}()
	}
	wg.Wait()
	assert.Zero(t, PostDisconnectDrainInFlight())
}

func TestStreamSessionDeferCloseOnClientFail(t *testing.T) {
	s1 := NewStreamSession(types.RelayFormatOpenAI)
	c1 := &spyCloser{}
	s1.BindUpstream(c1)
	s1.ClientFailed(errors.New("write broken pipe"))
	assert.True(t, c1.closed, "default behavior closes upstream immediately")

	s2 := NewStreamSession(types.RelayFormatOpenAI)
	c2 := &spyCloser{}
	s2.BindUpstream(c2)
	s2.SetDeferCloseOnClientFail(true)
	s2.ClientFailed(errors.New("write broken pipe"))
	assert.False(t, c2.closed, "scanner-owned session defers close until drain decision completes")
	assert.Error(t, s2.ClientError())
}

func TestStreamSessionObserveDrainEventAcrossProtocols(t *testing.T) {
	t.Run("openai_responses_late_completed_with_cache", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		s := NewStreamSession(types.RelayFormatOpenAIResponses)
		s.BindContext(ctx)

		require.NoError(t, s.ObserveEvent("response.output_text.delta", []byte(`{"type":"response.output_text.delta","delta":"hello"}`)))
		assert.False(t, s.NeedsPostDisconnectDrain(operation_setting.PostDisconnectDrainScopeNearTerminal))
		assert.True(t, s.NeedsPostDisconnectDrain(operation_setting.PostDisconnectDrainScopeAnyDisconnect))

		require.NoError(t, s.ObserveEvent("response.output_item.done", []byte(`{"type":"response.output_item.done","item":{"type":"message","status":"completed"}}`)))
		assert.True(t, s.NeedsPostDisconnectDrain(operation_setting.PostDisconnectDrainScopeNearTerminal))

		receivedBefore := s.Snapshot().ReceivedOutput
		cancel()

		captured, stop := s.ObserveDrainEvent("response.completed", []byte(`{"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":389301,"output_tokens":1542,"input_tokens_details":{"cached_tokens":389298},"output_tokens_details":{"reasoning_tokens":500}}}}`))
		assert.True(t, captured)
		assert.True(t, stop)

		snap := s.Snapshot()
		assert.Equal(t, 389301, snap.Evidence["input_tokens"])
		assert.Equal(t, 1542, snap.Evidence["output_tokens"])
		assert.Equal(t, 389298, snap.Evidence["cached_tokens"])
		assert.Equal(t, 500, snap.Evidence["reasoning_tokens"])
		assert.True(t, snap.OutputReportCurrent)
		assert.Equal(t, receivedBefore, snap.ReceivedOutput, "drain must not inflate received output estimate")
		assert.Equal(t, StreamEndReasonNone, snap.Reason, "drain must not overwrite termination reason")
	})

	t.Run("openai_chat_finish_reason_then_usage_tail", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		s := NewStreamSession(types.RelayFormatOpenAI)
		s.BindContext(ctx)

		require.NoError(t, s.ObserveEvent("", []byte(`{"choices":[{"index":0,"delta":{"content":"hi"},"finish_reason":"stop"}]}`)))
		assert.True(t, s.NeedsPostDisconnectDrain(operation_setting.PostDisconnectDrainScopeNearTerminal))
		cancel()

		captured, stop := s.ObserveDrainEvent("", []byte(`{"choices":[],"usage":{"prompt_tokens":120,"completion_tokens":35,"prompt_tokens_details":{"cached_tokens":100}}}`))
		assert.True(t, captured)
		assert.True(t, stop)

		snap := s.Snapshot()
		assert.Equal(t, 120, snap.Evidence["input_tokens"])
		assert.Equal(t, 35, snap.Evidence["output_tokens"])
		assert.Equal(t, 100, snap.Evidence["cached_tokens"])
		assert.True(t, snap.OutputReportCurrent)
	})

	t.Run("gemini_finish_reason_then_final_usage_metadata", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		s := NewStreamSession(types.RelayFormatGemini)
		s.BindContext(ctx)

		require.NoError(t, s.ObserveEvent("", []byte(`{"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"hi"}]},"finishReason":"STOP"}]}`)))
		assert.True(t, s.NeedsPostDisconnectDrain(operation_setting.PostDisconnectDrainScopeNearTerminal))
		cancel()

		captured, stop := s.ObserveDrainEvent("", []byte(`{"usageMetadata":{"promptTokenCount":500,"candidatesTokenCount":88,"cachedContentTokenCount":300,"thoughtsTokenCount":12}}`))
		assert.True(t, captured)
		assert.True(t, stop)

		snap := s.Snapshot()
		assert.Equal(t, 500, snap.Evidence["input_tokens"])
		assert.Equal(t, 88, snap.Evidence["output_tokens"])
		assert.Equal(t, 300, snap.Evidence["cached_tokens"])
		assert.Equal(t, 12, snap.Evidence["reasoning_tokens"])
		assert.True(t, snap.OutputReportCurrent)
	})

	t.Run("upstream_error_or_corrupt_usage_stops_drain_without_corrupting_evidence", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		s := NewStreamSession(types.RelayFormatClaude)
		s.BindContext(ctx)

		require.NoError(t, s.ObserveEvent("message_start", []byte(`{"type":"message_start","message":{"id":"m1","model":"claude","usage":{"input_tokens":50,"output_tokens":0}}}`)))
		require.NoError(t, s.ObserveEvent("content_block_start", []byte(`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)))
		require.NoError(t, s.ObserveEvent("content_block_stop", []byte(`{"type":"content_block_stop","index":0}`)))
		assert.True(t, s.NeedsPostDisconnectDrain(operation_setting.PostDisconnectDrainScopeNearTerminal))
		cancel()

		captured, stop := s.ObserveDrainEvent("message_delta", []byte(`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":-1}}`))
		assert.False(t, captured)
		assert.True(t, stop)
		snap := s.Snapshot()
		assert.Equal(t, 50, snap.Evidence["input_tokens"])
		assert.Equal(t, 0, snap.Evidence["output_tokens"])
		assert.False(t, snap.OutputReportCurrent)

		captured, stop = s.ObserveDrainEvent("error", []byte(`{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`))
		assert.False(t, captured)
		assert.True(t, stop)
		assert.Equal(t, StreamEndReasonNone, s.Snapshot().Reason)
	})
}
