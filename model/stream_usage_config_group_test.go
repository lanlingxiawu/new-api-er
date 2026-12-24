package model

import (
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestSaveConfigGroupStreamUsageSetting(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&Option{}))

	prevDB := DB
	DB = db
	t.Cleanup(func() { DB = prevDB })

	common.OptionMapRWMutex.Lock()
	prevOptionMap := common.OptionMap
	common.OptionMap = map[string]string{}
	common.OptionMapRWMutex.Unlock()
	t.Cleanup(func() {
		common.OptionMapRWMutex.Lock()
		common.OptionMap = prevOptionMap
		common.OptionMapRWMutex.Unlock()
	})

	prevSetting := operation_setting.GetStreamUsageSetting()
	t.Cleanup(func() { operation_setting.ReplaceStreamUsageSetting(prevSetting) })

	// Invalid field or value rejected.
	_, err = SaveConfigGroup("stream_usage_setting", map[string]string{"unknown": "true"})
	require.Error(t, err)
	_, err = SaveConfigGroup("stream_usage_setting", map[string]string{"enabled": "maybe"})
	require.Error(t, err)

	// Enable persists to DB and publishes snapshot.
	applied, err := SaveConfigGroup("stream_usage_setting", map[string]string{"enabled": "true"})
	require.NoError(t, err)
	assert.True(t, applied)
	assert.True(t, operation_setting.StreamUsageRecoveryEnabled())

	var opt Option
	require.NoError(t, db.Where("key = ?", "stream_usage_setting.enabled").First(&opt).Error)
	assert.Equal(t, "true", opt.Value)

	// Disable toggles cleanly back to false.
	applied, err = SaveConfigGroup("stream_usage_setting", map[string]string{"enabled": "false"})
	require.NoError(t, err)
	assert.True(t, applied)
	assert.False(t, operation_setting.StreamUsageRecoveryEnabled())
}
