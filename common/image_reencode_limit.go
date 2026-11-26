package common

import (
	"container/list"
	"context"
	"runtime"
	"sync"
)

// ImageEncoderLimit admits one encoder per slot, in arrival order.
type ImageEncoderLimit struct {
	mu            sync.Mutex
	limit, active int
	waiting       list.List
}

var ImageEncoders ImageEncoderLimit

func (l *ImageEncoderLimit) SetLimit(limit int) {
	if limit <= 0 {
		limit = GetEnvOrDefault("IMAGE_REENCODE_CONCURRENCY", 0)
		if limit <= 0 {
			limit = max(1, min(runtime.GOMAXPROCS(0), 4))
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.limit = limit
	l.admit()
}

func (l *ImageEncoderLimit) admit() {
	for l.active < l.limit && l.waiting.Len() > 0 {
		next := l.waiting.Front()
		ready := l.waiting.Remove(next).(chan struct{})
		l.active++
		close(ready)
	}
}

func (l *ImageEncoderLimit) Acquire(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	l.mu.Lock()
	if l.active < l.limit {
		l.active++
		l.mu.Unlock()
		return nil
	}
	ready := make(chan struct{})
	waiter := l.waiting.PushBack(ready)
	l.mu.Unlock()
	select {
	case <-ready:
		return nil
	case <-ctx.Done():
		l.mu.Lock()
		defer l.mu.Unlock()
		select {
		case <-ready:
			l.active--
			l.admit()
		default:
			l.waiting.Remove(waiter)
		}
		return ctx.Err()
	}
}

func (l *ImageEncoderLimit) Release() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.active--
	l.admit()
}
