package common

import "sync/atomic"

const (
	MaxPostDisconnectDrainFrames = 64
	MaxPostDisconnectDrainBytes  = 2 << 20
)

var streamDrainInFlight atomic.Int64

// AcquirePostDisconnectDrainSlot non-blockingly reserves one post-disconnect drain slot
// up to maxConcurrent. Returns false immediately when saturated or disabled.
func AcquirePostDisconnectDrainSlot(maxConcurrent int) bool {
	if maxConcurrent <= 0 {
		return false
	}
	limit := int64(maxConcurrent)
	for {
		cur := streamDrainInFlight.Load()
		if cur >= limit {
			return false
		}
		if streamDrainInFlight.CompareAndSwap(cur, cur+1) {
			return true
		}
	}
}

// ReleasePostDisconnectDrainSlot releases a previously acquired drain slot.
func ReleasePostDisconnectDrainSlot() {
	for {
		cur := streamDrainInFlight.Load()
		if cur <= 0 {
			return
		}
		if streamDrainInFlight.CompareAndSwap(cur, cur-1) {
			return
		}
	}
}

// PostDisconnectDrainInFlight returns the current number of active post-disconnect drains.
func PostDisconnectDrainInFlight() int64 {
	return streamDrainInFlight.Load()
}
