package common

import (
	"context"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestImageEncoderLimitResizeAndCancellation(t *testing.T) {
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	var limit ImageEncoderLimit
	limit.SetLimit(1)
	require.NoError(t, limit.Acquire(ctx))
	enqueue := func(ctx context.Context, count int) <-chan error {
		result := make(chan error, 1)
		go func() { result <- limit.Acquire(ctx) }()
		require.Eventually(t, func() bool {
			limit.mu.Lock()
			defer limit.mu.Unlock()
			return limit.waiting.Len() == count
		}, time.Second, time.Millisecond)
		return result
	}
	first := enqueue(ctx, 1)
	canceled, cancel := context.WithCancel(ctx)
	second := enqueue(canceled, 2)
	last := enqueue(ctx, 3)
	cancel()
	require.ErrorIs(t, <-second, context.Canceled)
	limit.SetLimit(2)
	require.NoError(t, <-first)
	limit.SetLimit(1)
	limit.Release()
	limit.mu.Lock()
	active, waiting := limit.active, limit.waiting.Len()
	limit.mu.Unlock()
	require.Equal(t, 1, active)
	require.Equal(t, 1, waiting)
	limit.Release()
	require.NoError(t, <-last)
	limit.Release()
	require.Zero(t, limit.active)
}

func TestImageEncoderLimitEnvironmentFallback(t *testing.T) {
	var limit ImageEncoderLimit
	t.Setenv("IMAGE_REENCODE_CONCURRENCY", "7")
	limit.SetLimit(0)
	require.Equal(t, 7, limit.limit)
	limit.SetLimit(2)
	require.Equal(t, 2, limit.limit)
	t.Setenv("IMAGE_REENCODE_CONCURRENCY", "0")
	limit.SetLimit(0)
	require.Equal(t, max(1, min(4, runtime.GOMAXPROCS(0))), limit.limit)
}
