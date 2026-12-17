package controller

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func integrationTestChannelID() int {
	id := int(time.Now().UnixNano() % 2000000000)
	if id <= 0 {
		return 1
	}
	return id
}

func prepareChannelSequenceForIntegration(t *testing.T) {
	t.Helper()
	if common.UsingMainDatabase(common.DatabaseTypePostgreSQL) {
		require.NoError(t, model.DB.Exec("SELECT setval('channels_id_seq', (SELECT MAX(id) FROM channels))").Error)
	}
}

func reloadCostMonitorForIntegration(t *testing.T, channelID int) *model.ChannelCostMonitor {
	t.Helper()
	monitor, err := model.GetChannelCostMonitor(channelID)
	require.NoError(t, err)
	require.NotNil(t, monitor)
	return monitor
}

func TestChannelCostMonitorNewAPIFullLifecycle(t *testing.T) {
	requireDB(t)
	prepareChannelSequenceForIntegration(t)
	tokens := map[string]string{}
	keys := ""
	for index := range 6 {
		key := fmt.Sprintf("key-%02d", index)
		keys += "sk-" + key + "\n"
		group := "default"
		if index == 5 {
			group = "svip"
		}
		tokens[key] = group
	}
	api := &fakeNewAPI{tokens: tokens, groups: testUserGroups}
	channel := officialTestChannel(integrationTestChannelID(), api.server(t).URL, keys)
	require.NoError(t, model.DB.Create(channel).Error)
	t.Cleanup(func() { model.DB.Delete(&model.Channel{}, channel.Id) })
	monitor := mkChannelCostMonitorForController(t, channel.Id, nil)
	monitor.BaselineFingerprint = priceMonitorRatioSourceFingerprint(channel)
	require.NoError(t, model.DB.Model(monitor).Update("baseline_fingerprint", monitor.BaselineFingerprint).Error)
	require.NoError(t, model.UpsertChannelCostConfig(channel.Id, 0.5, "contract"))
	require.NoError(t, model.DB.Model(&model.ChannelCostMonitor{}).Where("channel_id = ?", channel.Id).Updates(map[string]any{"cost_locked": false, "state": model.ChannelCostMonitorStateOK}).Error)
	collector := newChannelCostMonitorCollector()

	first := processChannelCostMonitor(context.Background(), reloadCostMonitorForIntegration(t, channel.Id), channel, collector)
	require.NoError(t, first.err)
	assert.Equal(t, model.ChannelCostMonitorStateOK, first.state)
	assert.Equal(t, 0.5, model.GetChannelCostRatio(channel.Id))

	second := processChannelCostMonitor(context.Background(), reloadCostMonitorForIntegration(t, channel.Id), channel, collector)
	require.NoError(t, second.err)
	assert.True(t, second.tripped)
	assert.Equal(t, 0.5, model.GetChannelCostRatio(channel.Id))
	stored, err := model.GetChannelById(channel.Id, false)
	require.NoError(t, err)
	assert.Equal(t, common.ChannelStatusAutoDisabled, stored.Status)
	previousEnable := common.AutomaticEnableChannelEnabled
	common.AutomaticEnableChannelEnabled = true
	t.Cleanup(func() { common.AutomaticEnableChannelEnabled = previousEnable })
	assert.False(t, service.ShouldEnableChannel(nil, stored))
	assert.Empty(t, selectChannelsForAutomaticTest([]*model.Channel{stored}, operation_setting.ChannelTestModePassiveRecovery))

	ctx, response := channelCostMonitorCtx(t, "POST", "/api/channel/:id/cost_monitor/confirm", channel.Id, map[string]any{
		"ratio":          1.5,
		"enable_channel": true,
	})
	ConfirmChannelCostMonitor(ctx)
	require.True(t, response().Success)
	assert.Equal(t, 0.75, model.GetChannelCostRatio(channel.Id))
	stored, err = model.GetChannelById(channel.Id, false)
	require.NoError(t, err)
	assert.Equal(t, common.ChannelStatusEnabled, stored.Status)
	assert.Zero(t, stored.CostMonitorDisabledAt)
	monitor = reloadCostMonitorForIntegration(t, channel.Id)
	assert.Zero(t, monitor.TrippedAt)
	assert.Equal(t, 1.5, monitor.BaselineRatio)

	config, err := model.GetChannelCostConfig(channel.Id)
	require.NoError(t, err)
	require.NoError(t, model.UpdateChannelCostConfig(channel.Id, 0.9, config.Revision, true))
	monitor = reloadCostMonitorForIntegration(t, channel.Id)
	assert.True(t, monitor.CostLocked)
	third := processChannelCostMonitor(context.Background(), monitor, channel, collector)
	require.NoError(t, third.err)
	assert.Equal(t, model.ChannelCostMonitorStateLocked, third.state)
	assert.Equal(t, 0.9, model.GetChannelCostRatio(channel.Id))

	err = model.ApplyChannelCostMonitorUpdate(model.ChannelCostMonitorAutomaticUpdate{
		ChannelId:        channel.Id,
		CostRatio:        0.1,
		ExpectedRevision: 0,
		ExpectedBaseline: 1,
		ObservedRatio:    1.6,
		Fingerprint:      priceMonitorRatioSourceFingerprint(channel),
	})
	require.ErrorIs(t, err, model.ErrChannelCostMonitorConflict)
	assert.Equal(t, 0.9, model.GetChannelCostRatio(channel.Id))
}

func TestChannelCostMonitorSub2APITripCopyAndConfirm(t *testing.T) {
	requireDB(t)
	prepareChannelSequenceForIntegration(t)
	isolateSub2APIKeyLimiter(t, time.Now)
	billing := map[string]string{}
	keys := ""
	for index := range 6 {
		key := fmt.Sprintf("sk-%d", index)
		keys += key + "\n"
		extra := ""
		resolved := 1.0
		if index == 5 {
			resolved = 2
			extra = `"peak_rate_enabled":true,"peak_rate_multiplier":2,"peak_start":"09:00","peak_end":"12:00"`
		}
		billing[key] = sub2apiBilling(resolved, resolved, extra)
	}
	api := &fakeSub2API{billing: billing}
	baseURL := api.server(t).URL
	channel := &model.Channel{
		Id:      integrationTestChannelID(),
		Type:    constant.ChannelTypeSub2API,
		Key:     keys,
		BaseURL: &baseURL,
		Name:    "sub2api-integration",
		Status:  common.ChannelStatusEnabled,
		Models:  "gpt-4o",
		Group:   "default",
	}
	require.NoError(t, model.DB.Create(channel).Error)
	t.Cleanup(func() { model.DB.Delete(&model.Channel{}, channel.Id) })
	monitor := mkChannelCostMonitorForController(t, channel.Id, func(monitor *model.ChannelCostMonitor) {
		monitor.Platform = model.ChannelCostMonitorPlatformSub2API
	})
	monitor.BaselineFingerprint = priceMonitorRatioSourceFingerprint(channel)
	require.NoError(t, model.DB.Model(monitor).Updates(map[string]any{"baseline_fingerprint": monitor.BaselineFingerprint, "platform": model.ChannelCostMonitorPlatformSub2API}).Error)
	require.NoError(t, model.UpsertChannelCostConfig(channel.Id, 0.5, "contract"))
	require.NoError(t, model.DB.Model(&model.ChannelCostMonitor{}).Where("channel_id = ?", channel.Id).Updates(map[string]any{"cost_locked": false, "state": model.ChannelCostMonitorStateOK}).Error)
	collector := newChannelCostMonitorCollector()

	first := processChannelCostMonitor(context.Background(), reloadCostMonitorForIntegration(t, channel.Id), channel, collector)
	require.NoError(t, first.err)
	assert.Equal(t, model.ChannelCostMonitorStateOK, first.state)
	second := processChannelCostMonitor(context.Background(), reloadCostMonitorForIntegration(t, channel.Id), channel, collector)
	require.NoError(t, second.err)
	assert.True(t, second.tripped)
	assert.Equal(t, 0.5, model.GetChannelCostRatio(channel.Id))
	stored, err := model.GetChannelById(channel.Id, false)
	require.NoError(t, err)
	assert.Equal(t, common.ChannelStatusAutoDisabled, stored.Status)
	previousEnable := common.AutomaticEnableChannelEnabled
	common.AutomaticEnableChannelEnabled = true
	t.Cleanup(func() { common.AutomaticEnableChannelEnabled = previousEnable })
	assert.False(t, service.ShouldEnableChannel(nil, stored))
	assert.Empty(t, selectChannelsForAutomaticTest([]*model.Channel{stored}, operation_setting.ChannelTestModePassiveRecovery))

	recorder := httptest.NewRecorder()
	copyCtx, _ := gin.CreateTestContext(recorder)
	copyCtx.Params = gin.Params{{Key: "id", Value: fmt.Sprintf("%d", channel.Id)}}
	copyCtx.Request = httptest.NewRequest(http.MethodPost, "/api/channel/copy", nil)
	CopyChannel(copyCtx)
	var clone model.Channel
	require.NoError(t, model.DB.Where("name = ?", channel.Name+"_copy").First(&clone).Error)
	assert.Equal(t, common.ChannelStatusManuallyDisabled, clone.Status)
	assert.Zero(t, clone.CostMonitorDisabledAt)
	assert.NotContains(t, clone.GetOtherInfo()["status_reason"], "成本监控熔断")
	cloneMonitor, err := model.GetChannelCostMonitor(clone.Id)
	require.NoError(t, err)
	assert.Nil(t, cloneMonitor)

	ctx, response := channelCostMonitorCtx(t, "POST", "/api/channel/:id/cost_monitor/confirm", channel.Id, map[string]any{
		"ratio":          2.0,
		"enable_channel": true,
	})
	ConfirmChannelCostMonitor(ctx)
	require.True(t, response().Success)
	assert.Equal(t, 1.0, model.GetChannelCostRatio(channel.Id), "peak pricing is not multiplied into the confirmed base cost")
	stored, err = model.GetChannelById(channel.Id, false)
	require.NoError(t, err)
	assert.Equal(t, common.ChannelStatusEnabled, stored.Status)
	assert.Zero(t, stored.CostMonitorDisabledAt)
	monitor = reloadCostMonitorForIntegration(t, channel.Id)
	assert.Zero(t, monitor.TrippedAt)
	assert.Equal(t, 2.0, monitor.BaselineRatio)
	var observation channelCostMonitorObservation
	require.NoError(t, common.UnmarshalJsonStr(monitor.Observation, &observation))
	require.NotNil(t, observation.PeakMultiplier)
	assert.Equal(t, 2.0, *observation.PeakMultiplier)
}

func setupNewAPIChannelCostMonitorForIntegration(t *testing.T, baseURL, key string) (*model.Channel, *model.ChannelCostMonitor) {
	t.Helper()
	prepareChannelSequenceForIntegration(t)
	channel := officialTestChannel(integrationTestChannelID(), baseURL, key)
	require.NoError(t, model.DB.Create(channel).Error)
	t.Cleanup(func() { model.DB.Delete(&model.Channel{}, channel.Id) })
	monitor := mkChannelCostMonitorForController(t, channel.Id, nil)
	monitor.BaselineFingerprint = priceMonitorRatioSourceFingerprint(channel)
	require.NoError(t, model.DB.Model(monitor).Update("baseline_fingerprint", monitor.BaselineFingerprint).Error)
	require.NoError(t, model.UpsertChannelCostConfig(channel.Id, 0.5, "contract"))
	require.NoError(t, model.DB.Model(&model.ChannelCostMonitor{}).Where("channel_id = ?", channel.Id).Updates(map[string]any{
		"cost_locked": false,
		"state":       model.ChannelCostMonitorStateOK,
	}).Error)
	return channel, reloadCostMonitorForIntegration(t, channel.Id)
}

func TestChannelCostMonitorTaskSerializesSharedNewAPICollectionHost(t *testing.T) {
	database := model.DB
	if database == nil {
		database = setupModelListControllerTestDB(t)
	}
	require.NoError(t, database.AutoMigrate(&model.ChannelCostMonitor{}, &model.ChannelCostConfig{}))
	prepareChannelSequenceForIntegration(t)
	setChannelCostMonitorGlobalEnabledForTest(t, true)
	api := &fakeNewAPI{hang: true, requestStarted: make(chan struct{}, 2), releaseRequests: make(chan struct{})}
	accountURL := api.server(t).URL
	for index, baseURL := range []string{"https://relay-a.example", "https://relay-b.example"} {
		channel := officialTestChannel(integrationTestChannelID(), baseURL, fmt.Sprintf("sk-key-%d", index))
		channel.Status = common.ChannelStatusEnabled
		setting := channel.GetSetting()
		setting.AccountBalanceURL = accountURL
		setting.AccountBalanceToken = fmt.Sprintf("access-token-%d", index)
		setting.AccountBalanceUserID = fmt.Sprintf("%d", 100+index)
		channel.SetSetting(setting)
		require.NoError(t, model.DB.Create(channel).Error)
		t.Cleanup(func() { model.DB.Delete(&model.Channel{}, channel.Id) })
		mkChannelCostMonitorForController(t, channel.Id, nil)
	}

	done := make(chan error, 1)
	go func() {
		_, err := runChannelCostMonitorTask(context.Background(), nil)
		done <- err
	}()
	select {
	case <-api.requestStarted:
	case <-time.After(5 * time.Second):
		close(api.releaseRequests)
		require.FailNow(t, "the first collection request did not start")
	}
	concurrent := false
	select {
	case <-api.requestStarted:
		concurrent = true
	case <-time.After(time.Second):
	}
	close(api.releaseRequests)
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		require.FailNow(t, "the monitor task did not finish after releasing the upstream")
	}
	assert.False(t, concurrent, "channels sharing one NewAPI account endpoint must be serialized even when their relay base URLs differ")
}

func TestChannelCostMonitorGlobalPauseSkipsImmediateCollection(t *testing.T) {
	requireDB(t)
	api := &fakeNewAPI{tokens: map[string]string{"immediate-key": "default"}, groups: testUserGroups}
	channel, monitor := setupNewAPIChannelCostMonitorForIntegration(t, api.server(t).URL, "sk-immediate-key")
	setChannelCostMonitorGlobalEnabledForTest(t, false)

	ctx, response := channelCostMonitorCtx(t, "PUT", "/api/channel/:id/cost_monitor", channel.Id, map[string]any{
		"enabled":           true,
		"platform":          model.ChannelCostMonitorPlatformNewAPI,
		"threshold_percent": 12.5,
		"baseline_mode":     "current",
	})
	UpdateChannelCostMonitor(ctx)
	require.True(t, response().Success)
	stored, err := model.GetChannelCostMonitor(channel.Id)
	require.NoError(t, err)
	assert.True(t, stored.Enabled)
	assert.Equal(t, 12.5, stored.ThresholdPercent)
	assert.Equal(t, monitor.LastCheckedAt, stored.LastCheckedAt)
	require.Never(t, func() bool { return api.requestCount() > 0 }, time.Second, 25*time.Millisecond, "a global pause must not call the upstream after saving channel settings")
}

func TestChannelCostMonitorGlobalResumeOnlyCollectsEnabledChannels(t *testing.T) {
	requireDB(t)
	enabledAPI := &fakeNewAPI{tokens: map[string]string{"enabled-key": "default"}, groups: testUserGroups}
	disabledAPI := &fakeNewAPI{tokens: map[string]string{"disabled-key": "default"}, groups: testUserGroups}
	_, _ = setupNewAPIChannelCostMonitorForIntegration(t, enabledAPI.server(t).URL, "sk-enabled-key")
	disabledChannel, disabledMonitor := setupNewAPIChannelCostMonitorForIntegration(t, disabledAPI.server(t).URL, "sk-disabled-key")
	require.NoError(t, model.DB.Model(disabledMonitor).Update("enabled", false).Error)
	setChannelCostMonitorGlobalEnabledForTest(t, false)

	summary, err := runChannelCostMonitorTask(context.Background(), nil)
	require.NoError(t, err)
	assert.Zero(t, summary)
	assert.Zero(t, enabledAPI.requestCount())
	assert.Zero(t, disabledAPI.requestCount())

	setChannelCostMonitorGlobalEnabledForTest(t, true)
	summary, err = runChannelCostMonitorTask(context.Background(), nil)
	require.NoError(t, err)
	assert.Equal(t, 1, summary.Checked)
	assert.Positive(t, enabledAPI.requestCount())
	assert.Zero(t, disabledAPI.requestCount())
	storedDisabled, err := model.GetChannelCostMonitor(disabledChannel.Id)
	require.NoError(t, err)
	assert.False(t, storedDisabled.Enabled)
	assert.Equal(t, disabledMonitor.LastCheckedAt, storedDisabled.LastCheckedAt)
}

func TestChannelCostMonitorGlobalPauseDuringBlockedUpstreamDiscardsOutcome(t *testing.T) {
	requireDB(t)
	api := &fakeNewAPI{
		tokens:          map[string]string{"blocking-key": "default"},
		groups:          testUserGroups,
		hang:            true,
		requestStarted:  make(chan struct{}, 1),
		releaseRequests: make(chan struct{}),
	}
	channel, monitor := setupNewAPIChannelCostMonitorForIntegration(t, api.server(t).URL, "sk-blocking-key")
	setChannelCostMonitorGlobalEnabledForTest(t, true)
	outcomes := make(chan channelCostMonitorOutcome, 1)
	go func() {
		outcomes <- processChannelCostMonitor(context.Background(), monitor, channel, newChannelCostMonitorCollector())
	}()

	select {
	case <-api.requestStarted:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "the controlled upstream did not receive the collection request")
	}
	setChannelCostMonitorGlobalEnabledForTest(t, false)
	close(api.releaseRequests)

	var outcome channelCostMonitorOutcome
	select {
	case outcome = <-outcomes:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "the blocked collection did not finish after releasing the upstream")
	}
	require.NoError(t, outcome.err)
	assert.True(t, outcome.skipped)
	assert.False(t, outcome.updated)
	assert.False(t, outcome.tripped)
	handleChannelCostMonitorSideEffects(channel, monitor, outcome)
	assert.Equal(t, 0.5, model.GetChannelCostRatio(channel.Id))
	storedChannel, err := model.GetChannelById(channel.Id, false)
	require.NoError(t, err)
	assert.Equal(t, common.ChannelStatusEnabled, storedChannel.Status)
	storedMonitor, err := model.GetChannelCostMonitor(channel.Id)
	require.NoError(t, err)
	assert.Equal(t, monitor.Revision, storedMonitor.Revision)
	assert.Equal(t, monitor.State, storedMonitor.State)
	assert.Equal(t, monitor.LastRatio, storedMonitor.LastRatio)
}
