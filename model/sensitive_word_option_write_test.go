package model

import (
	"testing"

	"github.com/QuantumNous/new-api/setting/request_plugin_setting"
	"github.com/stretchr/testify/require"
)

func TestRetiredSensitiveOptionsCannotRecreateMigratedFilter(t *testing.T) {
	db := useFrontendOptionMigrationDB(t)
	require.NoError(t, db.AutoMigrate(&SystemTask{}))
	require.NoError(t, db.Create(&Option{Key: "SensitiveWords", Value: "original"}).Error)
	require.NoError(t, MigrateSensitiveWords())
	saved := requireOptionValue(t, db, request_plugin_setting.InstancesOption)
	revision := optionsRevision(t)

	for _, key := range retiredSensitiveOptionKeys {
		require.ErrorIs(t, UpdateOption(key, "true"), ErrRetiredSensitiveOption)
		require.ErrorIs(t, UpdateOptionsBulk(map[string]string{
			streamValidationOption: "true",
			key:                    "true",
		}), ErrRetiredSensitiveOption)
		requireOptionMissing(t, db, key)
	}
	require.ErrorIs(t, UpdateOption("sensitivewords ", "another"), ErrRetiredSensitiveOption)
	requireOptionMissing(t, db, streamValidationOption)
	require.NoError(t, MigrateSensitiveWords())
	require.Equal(t, saved, requireOptionValue(t, db, request_plugin_setting.InstancesOption))
	require.Equal(t, revision, optionsRevision(t))
}
