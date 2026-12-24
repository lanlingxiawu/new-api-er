package operation_setting

import (
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestStreamUsageSettingDefaultAndToggle(t *testing.T) {
	original := GetStreamUsageSetting()
	t.Cleanup(func() { ReplaceStreamUsageSetting(original) })

	assert.False(t, original.Enabled)
	assert.False(t, StreamUsageRecoveryEnabled())
	assert.Equal(t, 5000, DefaultPostDisconnectDrainTimeoutMs)
	assert.Equal(t, 500, DefaultPostDisconnectDrainShortTimeoutMs)
	assert.Equal(t, 512, DefaultPostDisconnectDrainMaxConcurrent)

	ReplaceStreamUsageSetting(StreamUsageSetting{Enabled: true})
	assert.True(t, GetStreamUsageSetting().Enabled)
	assert.True(t, StreamUsageRecoveryEnabled())

	ReplaceStreamUsageSetting(StreamUsageSetting{Enabled: false})
	assert.False(t, StreamUsageRecoveryEnabled())
}

func TestStreamUsageSettingConcurrentAccess(t *testing.T) {
	original := GetStreamUsageSetting()
	t.Cleanup(func() { ReplaceStreamUsageSetting(original) })

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				if id%2 == 0 {
					ReplaceStreamUsageSetting(StreamUsageSetting{Enabled: j%2 == 0})
				} else {
					_ = StreamUsageRecoveryEnabled()
				}
			}
		}(i)
	}
	wg.Wait()
}
