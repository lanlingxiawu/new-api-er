package model

import (
	"testing"

	"github.com/QuantumNous/new-api/common"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func mkChannelCostMonitor(t *testing.T, channelID int, mutate func(*ChannelCostMonitor)) *ChannelCostMonitor {
	t.Helper()
	monitor := &ChannelCostMonitor{
		ChannelId:           channelID,
		Enabled:             true,
		Platform:            ChannelCostMonitorPlatformNewAPI,
		ThresholdPercent:    10,
		BaselineRatio:       1,
		BaselineFingerprint: "source-a",
		State:               ChannelCostMonitorStateOK,
	}
	if mutate != nil {
		mutate(monitor)
	}
	require.NoError(t, DB.Create(monitor).Error)
	t.Cleanup(func() {
		DB.Where("channel_id = ?", channelID).Delete(&ChannelCostMonitor{})
	})
	return monitor
}

func TestChannelCostConfigRevisionConflict(t *testing.T) {
	requireDB(t)
	channel := mkChannel(t, nil)
	require.NoError(t, UpsertChannelCostConfig(channel.Id, 0.5, "contract"))

	config, err := GetChannelCostConfig(channel.Id)
	require.NoError(t, err)
	require.Zero(t, config.Revision)

	require.NoError(t, UpdateChannelCostConfig(channel.Id, 0.8, config.Revision, true))
	config, err = GetChannelCostConfig(channel.Id)
	require.NoError(t, err)
	assert.Equal(t, 0.8, config.CostRatio)
	assert.Equal(t, "contract", config.Remark)
	assert.EqualValues(t, 1, config.Revision)

	err = UpdateChannelCostConfig(channel.Id, 0.2, 0, true)
	require.ErrorIs(t, err, ErrChannelCostRevisionConflict)
	config, err = GetChannelCostConfig(channel.Id)
	require.NoError(t, err)
	assert.Equal(t, 0.8, config.CostRatio)
	assert.EqualValues(t, 1, config.Revision)
}

func TestBatchInsertRejectsInvalidCostRatio(t *testing.T) {
	requireDB(t)
	ratio := -0.1
	name := uniq("invalid-cost")
	channel := Channel{Name: name, Key: "key", Status: common.ChannelStatusEnabled, Models: "gpt-4o", Group: "default", CostRatio: &ratio}
	err := BatchInsertChannels([]Channel{channel})
	require.ErrorIs(t, err, ErrChannelCostRatioInvalid)
	var count int64
	require.NoError(t, DB.Model(&Channel{}).Where("name = ?", name).Count(&count).Error)
	assert.Zero(t, count)
}

func TestChannelCostWriteCreatesSyncTask(t *testing.T) {
	requireDB(t)
	channelID := nextTestID()
	t.Cleanup(func() {
		DB.Where("channel_id = ?", channelID).Delete(&ChannelCostConfig{})
		DB.Where("type = ?", SyncTaskType(SyncTopicChannelCosts)).Delete(&SystemTask{})
		ResetChannelCostCache()
	})
	require.NoError(t, UpsertChannelCostConfig(channelID, 0.6, "contract"))
	assert.Equal(t, 0.6, GetChannelCostRatio(channelID))
	require.NoError(t, UpdateChannelCostConfig(channelID, 0.7, 0, true))
	var count int64
	require.NoError(t, DB.Model(&SystemTask{}).Where("type = ?", SyncTaskType(SyncTopicChannelCosts)).Count(&count).Error)
	assert.Positive(t, count)
	ResetChannelCostCache()
	assert.Equal(t, 0.7, GetChannelCostRatio(channelID))
}

func TestUnlockChannelCostMonitorUsesOnlyCurrentObservation(t *testing.T) {
	requireDB(t)
	channel := mkChannel(t, nil)
	monitor := mkChannelCostMonitor(t, channel.Id, func(monitor *ChannelCostMonitor) {
		monitor.CostLocked = true
		monitor.State = ChannelCostMonitorStateLocked
		monitor.LastRatio = 1.1
		monitor.LastSuccessAt = 100
	})

	unlocked, err := UnlockChannelCostMonitor(channel.Id, "source-a")
	require.NoError(t, err)
	assert.False(t, unlocked.CostLocked)
	assert.Equal(t, 1.1, unlocked.BaselineRatio)
	assert.Equal(t, ChannelCostMonitorStateOK, unlocked.State)

	require.NoError(t, DB.Model(monitor).Updates(map[string]any{"cost_locked": true, "state": ChannelCostMonitorStateLocked}).Error)
	unlocked, err = UnlockChannelCostMonitor(channel.Id, "source-b")
	require.NoError(t, err)
	assert.Zero(t, unlocked.BaselineRatio)
	assert.Empty(t, unlocked.BaselineFingerprint)
	assert.Equal(t, ChannelCostMonitorStatePending, unlocked.State)
}

func TestChannelCostManualWriteLocksMonitor(t *testing.T) {
	requireDB(t)
	channel := mkChannel(t, nil)
	mkChannelCostMonitor(t, channel.Id, nil)

	require.NoError(t, UpsertChannelCostConfig(channel.Id, 0.7, "fixed"))
	monitor, err := GetChannelCostMonitor(channel.Id)
	require.NoError(t, err)
	require.NotNil(t, monitor)
	assert.True(t, monitor.CostLocked)
	assert.Equal(t, ChannelCostMonitorStateLocked, monitor.State)
}

func TestChannelCostMonitorRevisionPreventsStaleObservation(t *testing.T) {
	requireDB(t)
	channel := mkChannel(t, nil)
	monitor := mkChannelCostMonitor(t, channel.Id, nil)
	stale := *monitor
	now := common.GetTimestamp()
	require.NoError(t, DB.Model(monitor).Update("updated_at", now).Error)
	stale.UpdatedAt = now

	_, err := ConfigureChannelCostMonitor(ChannelCostMonitorConfiguration{
		ChannelId:        channel.Id,
		Enabled:          true,
		Platform:         monitor.Platform,
		ThresholdPercent: monitor.ThresholdPercent,
		BaselineMode:     "upstream",
	})
	require.NoError(t, err)
	ratio := 1.2
	err = RecordChannelCostMonitorObservation(&stale, ChannelCostMonitorObservationUpdate{
		State:         ChannelCostMonitorStateOK,
		Ratio:         &ratio,
		BaselineRatio: &ratio,
		Fingerprint:   "source-a",
		ResetBaseline: true,
		Now:           now,
	})
	require.ErrorIs(t, err, ErrChannelCostMonitorConflict)
	stored, err := GetChannelCostMonitor(channel.Id)
	require.NoError(t, err)
	assert.True(t, stored.InitializeCost)
	assert.Zero(t, stored.BaselineRatio)
	assert.EqualValues(t, 1, stored.Revision)
}

func TestChannelCostMonitorAutomaticAndManualWriteRace(t *testing.T) {
	requireDB(t)
	channel := mkChannel(t, nil)
	mkChannelCostMonitor(t, channel.Id, nil)
	require.NoError(t, UpsertChannelCostConfig(channel.Id, 0.5, "contract"))
	monitor, err := GetChannelCostMonitor(channel.Id)
	require.NoError(t, err)
	require.NoError(t, DB.Model(monitor).Updates(map[string]any{"cost_locked": false, "state": ChannelCostMonitorStateOK}).Error)
	config, err := GetChannelCostConfig(channel.Id)
	require.NoError(t, err)

	require.NoError(t, UpdateChannelCostConfig(channel.Id, 0.8, config.Revision, true))
	err = ApplyChannelCostMonitorUpdate(ChannelCostMonitorAutomaticUpdate{
		ChannelId:        channel.Id,
		CostRatio:        0.55,
		ExpectedRevision: config.Revision,
		ExpectedBaseline: 1,
		ObservedRatio:    1.05,
		Fingerprint:      "source-a",
	})
	require.ErrorIs(t, err, ErrChannelCostMonitorConflict)
	config, err = GetChannelCostConfig(channel.Id)
	require.NoError(t, err)
	assert.Equal(t, 0.8, config.CostRatio)
	monitor, err = GetChannelCostMonitor(channel.Id)
	require.NoError(t, err)
	assert.True(t, monitor.CostLocked)
	assert.Equal(t, 1.0, monitor.BaselineRatio)
}

func TestApplyChannelCostMonitorUpdate(t *testing.T) {
	requireDB(t)
	channel := mkChannel(t, nil)
	mkChannelCostMonitor(t, channel.Id, nil)
	require.NoError(t, UpsertChannelCostConfig(channel.Id, 0.5, "discount"))
	monitor, err := GetChannelCostMonitor(channel.Id)
	require.NoError(t, err)
	require.NoError(t, DB.Model(monitor).Updates(map[string]any{"cost_locked": false, "state": ChannelCostMonitorStateOK, "tripped_at": 123}).Error)

	err = ApplyChannelCostMonitorUpdate(ChannelCostMonitorAutomaticUpdate{
		ChannelId:        channel.Id,
		CostRatio:        0.6,
		ExpectedRevision: 0,
		ExpectedBaseline: 1,
		ObservedRatio:    1.2,
		Fingerprint:      "source-a",
		Observation:      `{"ratio":1.2}`,
	})
	require.NoError(t, err)

	config, err := GetChannelCostConfig(channel.Id)
	require.NoError(t, err)
	assert.Equal(t, 0.6, config.CostRatio)
	assert.Equal(t, "discount", config.Remark)
	assert.EqualValues(t, 1, config.Revision)
	monitor, err = GetChannelCostMonitor(channel.Id)
	require.NoError(t, err)
	assert.Equal(t, 1.2, monitor.BaselineRatio)
	assert.Equal(t, 1.2, monitor.LastRatio)
	assert.Equal(t, ChannelCostMonitorStateUpdated, monitor.State)
	assert.False(t, monitor.CostLocked)
	assert.Zero(t, monitor.TrippedAt)

	err = ApplyChannelCostMonitorUpdate(ChannelCostMonitorAutomaticUpdate{
		ChannelId:        channel.Id,
		CostRatio:        0.1,
		ExpectedRevision: 0,
		ExpectedBaseline: 1.2,
		ObservedRatio:    2,
		Fingerprint:      "source-a",
	})
	require.ErrorIs(t, err, ErrChannelCostRevisionConflict)
	config, err = GetChannelCostConfig(channel.Id)
	require.NoError(t, err)
	assert.Equal(t, 0.6, config.CostRatio)
}

func TestDisableChannelForCostMonitor(t *testing.T) {
	requireDB(t)
	channel := mkChannel(t, nil)
	changed, err := DisableChannelForCostMonitor(channel.Id, "ratio increased")
	require.NoError(t, err)
	require.True(t, changed)

	stored := reloadChannel(t, channel.Id)
	assert.Equal(t, common.ChannelStatusAutoDisabled, stored.Status)
	assert.Positive(t, stored.CostMonitorDisabledAt)
	assert.Equal(t, "ratio increased", stored.GetOtherInfo()["status_reason"])

	changed, err = DisableChannelForCostMonitor(channel.Id, "again")
	require.NoError(t, err)
	assert.False(t, changed)

	UpdateChannelStatus(channel.Id, "", common.ChannelStatusAutoDisabled, "upstream failure")
	assert.Positive(t, reloadChannel(t, channel.Id).CostMonitorDisabledAt, "automatic failures must not clear the cost trip")

	UpdateChannelStatus(channel.Id, "", common.ChannelStatusEnabled, "manual operation")
	stored = reloadChannel(t, channel.Id)
	assert.Equal(t, common.ChannelStatusEnabled, stored.Status)
	assert.Zero(t, stored.CostMonitorDisabledAt)
}

func TestDisableChannelForCostMonitorSkipsManualDisable(t *testing.T) {
	requireDB(t)
	channel := mkChannel(t, func(channel *Channel) {
		channel.Status = common.ChannelStatusManuallyDisabled
	})
	changed, err := DisableChannelForCostMonitor(channel.Id, "ratio increased")
	require.NoError(t, err)
	assert.False(t, changed)
	stored := reloadChannel(t, channel.Id)
	assert.Equal(t, common.ChannelStatusManuallyDisabled, stored.Status)
	assert.Zero(t, stored.CostMonitorDisabledAt)
}

func TestScheduledPluginCannotRecoverCostMonitorDisabledChannel(t *testing.T) {
	channel := &Channel{
		Status:                common.ChannelStatusAutoDisabled,
		CostMonitorDisabledAt: 123,
		Key:                   "key-a",
	}
	assert.False(t, SetScheduledChannelKeyStatus(channel, 0, common.ChannelStatusEnabled, ""))
	assert.Equal(t, common.ChannelStatusAutoDisabled, channel.Status)
	assert.Positive(t, channel.CostMonitorDisabledAt)
}

func TestChannelDeleteRemovesCostMonitor(t *testing.T) {
	requireDB(t)
	channel := mkChannel(t, nil)
	mkChannelCostMonitor(t, channel.Id, nil)
	require.NoError(t, (&Channel{Id: channel.Id}).Delete())
	monitor, err := GetChannelCostMonitor(channel.Id)
	require.NoError(t, err)
	assert.Nil(t, monitor)
}
