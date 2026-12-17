package controller

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/config"
	"github.com/QuantumNous/new-api/setting/price_monitor_setting"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type channelCostMonitorCollectionFunc func(context.Context, *model.ChannelCostMonitor, *model.Channel) channelCostMonitorCollection

func (f channelCostMonitorCollectionFunc) collect(ctx context.Context, monitor *model.ChannelCostMonitor, channel *model.Channel) channelCostMonitorCollection {
	return f(ctx, monitor, channel)
}

func collectChannelCostRatio(ratio float64) channelCostRatioCollector {
	return channelCostMonitorCollectionFunc(func(context.Context, *model.ChannelCostMonitor, *model.Channel) channelCostMonitorCollection {
		return channelCostMonitorCollection{ratio: ratio, observation: `{"source":"test"}`}
	})
}

func setupChannelCostMonitor(t *testing.T, baseline, cost float64) (*model.Channel, *model.ChannelCostMonitor) {
	t.Helper()
	channel := mkChannel(t, nil)
	mkChannelCostMonitorForController(t, channel.Id, func(monitor *model.ChannelCostMonitor) {
		monitor.BaselineRatio = baseline
	})
	require.NoError(t, model.UpsertChannelCostConfig(channel.Id, cost, "contract"))
	require.NoError(t, model.DB.Model(&model.ChannelCostMonitor{}).Where("channel_id = ?", channel.Id).Updates(map[string]any{
		"cost_locked": false,
		"state":       model.ChannelCostMonitorStateOK,
	}).Error)
	monitor, err := model.GetChannelCostMonitor(channel.Id)
	require.NoError(t, err)
	return channel, monitor
}

func mkChannelCostMonitorForController(t *testing.T, channelID int, mutate func(*model.ChannelCostMonitor)) *model.ChannelCostMonitor {
	t.Helper()
	monitor := &model.ChannelCostMonitor{
		ChannelId:           channelID,
		Enabled:             true,
		Platform:            model.ChannelCostMonitorPlatformNewAPI,
		ThresholdPercent:    10,
		BaselineRatio:       1,
		BaselineFingerprint: priceMonitorRatioSourceFingerprint(&model.Channel{Id: channelID}),
		State:               model.ChannelCostMonitorStateOK,
	}
	if mutate != nil {
		mutate(monitor)
	}
	require.NoError(t, model.DB.Create(monitor).Error)
	t.Cleanup(func() {
		model.DB.Where("channel_id = ?", channelID).Delete(&model.ChannelCostMonitor{})
		model.DB.Where("channel_id = ?", channelID).Delete(&model.ChannelCostConfig{})
	})
	return monitor
}

func TestChannelCostMonitorThresholdBoundary(t *testing.T) {
	requireDB(t)
	channel, monitor := setupChannelCostMonitor(t, 1, 0.5)
	monitor.BaselineFingerprint = priceMonitorRatioSourceFingerprint(channel)
	require.NoError(t, model.DB.Model(monitor).Update("baseline_fingerprint", monitor.BaselineFingerprint).Error)

	outcome := processChannelCostMonitor(context.Background(), monitor, channel, collectChannelCostRatio(1.1))
	require.NoError(t, outcome.err)
	config, err := model.GetChannelCostConfig(channel.Id)
	require.NoError(t, err)
	assert.InDelta(t, 0.55, config.CostRatio, 0.000001)
	assert.Equal(t, model.ChannelCostMonitorStateUpdated, outcome.state)
}

func TestChannelCostMonitorIncreaseTripsWithoutChangingCost(t *testing.T) {
	requireDB(t)
	channel, monitor := setupChannelCostMonitor(t, 1, 0.5)
	monitor.BaselineFingerprint = priceMonitorRatioSourceFingerprint(channel)
	require.NoError(t, model.DB.Model(monitor).Update("baseline_fingerprint", monitor.BaselineFingerprint).Error)

	outcome := processChannelCostMonitor(context.Background(), monitor, channel, collectChannelCostRatio(1.10001))
	require.NoError(t, outcome.err)
	assert.True(t, outcome.tripped)
	stored, err := model.GetChannelById(channel.Id, false)
	require.NoError(t, err)
	assert.Equal(t, common.ChannelStatusAutoDisabled, stored.Status)
	assert.Positive(t, stored.CostMonitorDisabledAt)
	assert.Equal(t, 0.5, model.GetChannelCostRatio(channel.Id))
}

func TestChannelCostMonitorDecreaseWaitsForConfirmation(t *testing.T) {
	requireDB(t)
	channel, monitor := setupChannelCostMonitor(t, 1, 0.5)
	monitor.BaselineFingerprint = priceMonitorRatioSourceFingerprint(channel)
	require.NoError(t, model.DB.Model(monitor).Update("baseline_fingerprint", monitor.BaselineFingerprint).Error)

	outcome := processChannelCostMonitor(context.Background(), monitor, channel, collectChannelCostRatio(0.8))
	require.NoError(t, outcome.err)
	assert.Equal(t, model.ChannelCostMonitorStateConfirm, outcome.state)
	assert.False(t, outcome.tripped)
	assert.Equal(t, 0.5, model.GetChannelCostRatio(channel.Id))
	stored, err := model.GetChannelById(channel.Id, false)
	require.NoError(t, err)
	assert.Equal(t, common.ChannelStatusEnabled, stored.Status)
}

func TestChannelCostMonitorFailureDoesNotAct(t *testing.T) {
	requireDB(t)
	channel, monitor := setupChannelCostMonitor(t, 1, 0.5)
	collector := channelCostMonitorCollectionFunc(func(context.Context, *model.ChannelCostMonitor, *model.Channel) channelCostMonitorCollection {
		return channelCostMonitorCollection{reason: "challenge"}
	})
	outcome := processChannelCostMonitor(context.Background(), monitor, channel, collector)
	require.NoError(t, outcome.err)
	assert.Equal(t, model.ChannelCostMonitorStateError, outcome.state)
	assert.Equal(t, 0.5, model.GetChannelCostRatio(channel.Id))
	stored, err := model.GetChannelById(channel.Id, false)
	require.NoError(t, err)
	assert.Equal(t, common.ChannelStatusEnabled, stored.Status)
}

func TestChannelCostMonitorFingerprintChangeResetsBaseline(t *testing.T) {
	requireDB(t)
	channel, monitor := setupChannelCostMonitor(t, 1, 0.5)
	monitor.BaselineFingerprint = "old-source"
	require.NoError(t, model.DB.Model(monitor).Update("baseline_fingerprint", "old-source").Error)

	outcome := processChannelCostMonitor(context.Background(), monitor, channel, collectChannelCostRatio(2))
	require.NoError(t, outcome.err)
	assert.Equal(t, model.ChannelCostMonitorStateOK, outcome.state)
	assert.Equal(t, 0.5, model.GetChannelCostRatio(channel.Id))
	stored, err := model.GetChannelCostMonitor(channel.Id)
	require.NoError(t, err)
	assert.Equal(t, 2.0, stored.BaselineRatio)
	assert.Equal(t, priceMonitorRatioSourceFingerprint(channel), stored.BaselineFingerprint)
}

func TestChannelCostMonitorInitializeFromUpstream(t *testing.T) {
	requireDB(t)
	channel, monitor := setupChannelCostMonitor(t, 0, 0.5)
	monitor.BaselineFingerprint = ""
	monitor.InitializeCost = true
	require.NoError(t, model.DB.Model(monitor).Updates(map[string]any{"baseline_fingerprint": "", "initialize_cost": true}).Error)

	outcome := processChannelCostMonitor(context.Background(), monitor, channel, collectChannelCostRatio(0.7))
	require.NoError(t, outcome.err)
	assert.Equal(t, model.ChannelCostMonitorStateUpdated, outcome.state)
	assert.Equal(t, 0.7, model.GetChannelCostRatio(channel.Id))
	stored, err := model.GetChannelCostMonitor(channel.Id)
	require.NoError(t, err)
	assert.False(t, stored.InitializeCost)
	assert.Equal(t, 0.7, stored.BaselineRatio)
}

func TestChannelCostMonitorNewAPIRotationCoversAllKeys(t *testing.T) {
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
	channel := officialTestChannel(1, api.server(t).URL, keys)
	monitor := &model.ChannelCostMonitor{ChannelId: channel.Id, Platform: model.ChannelCostMonitorPlatformNewAPI}
	collector := newChannelCostMonitorCollector()
	first := collector.collect(context.Background(), monitor, channel)
	require.Empty(t, first.reason)
	assert.Equal(t, 1.0, first.ratio)
	monitor.Observation = first.observation
	monitor.BaselineFingerprint = priceMonitorRatioSourceFingerprint(channel)

	second := collector.collect(context.Background(), monitor, channel)
	require.Empty(t, second.reason)
	assert.Equal(t, 1.5, second.ratio, "the sixth key participates in the highest ratio")
	assert.Equal(t, 1, api.listCalls, "the account token list is shared across rotation windows")
	assert.Zero(t, api.searchCalls, "the complete token list avoids rate-limited searches")
	var observation channelCostMonitorObservation
	require.NoError(t, common.UnmarshalJsonStr(second.observation, &observation))
	assert.Len(t, observation.Keys, 6)
	assert.Equal(t, 4, observation.NextKeyCursor)
}

func TestChannelCostMonitorSub2APIRotationAndBaseRatio(t *testing.T) {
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
	channel := sub2apiChannel(1, api.server(t).URL, keys)
	monitor := &model.ChannelCostMonitor{ChannelId: channel.Id, Platform: model.ChannelCostMonitorPlatformSub2API}
	collector := newChannelCostMonitorCollector()
	first := collector.collect(context.Background(), monitor, channel)
	require.Empty(t, first.reason)
	assert.Equal(t, 1.0, first.ratio)
	monitor.Observation = first.observation
	monitor.BaselineFingerprint = priceMonitorRatioSourceFingerprint(channel)
	second := collector.collect(context.Background(), monitor, channel)
	require.Empty(t, second.reason)
	assert.Equal(t, 2.0, second.ratio, "the sixth key is covered by rotation and peak pricing is not multiplied")
	assert.Len(t, api.billingCalls, 6, "only the sixth key is new; the first key's answer is reused")
}

func TestChannelCostMonitorSub2APIReservedRejectCapacity(t *testing.T) {
	isolateSub2APIKeyLimiter(t, time.Now)
	api := &fakeSub2API{billing: map[string]string{}}
	url := api.server(t).URL
	keys := func(prefix string) string {
		result := ""
		for index := range priceMonitorOfficialMaxKeys {
			result += fmt.Sprintf("%s-%d\n", prefix, index)
		}
		return result
	}
	priceProber := newPriceMonitorSub2APIProber(time.Second, nil)
	for index := range 2 {
		priceProber.fetch(context.Background(), sub2apiChannel(index+1, url, keys(fmt.Sprintf("price-%d", index))))
	}
	require.Len(t, api.billingCalls, priceMonitorSub2APIPriceStepLimit)
	ratioProber := newPriceMonitorSub2APIProber(time.Second, nil)
	ratioProber.fetch(context.Background(), sub2apiChannel(3, url, keys("ratio")))
	require.Len(t, api.billingCalls, priceMonitorSub2APIRatioLimit)

	channel := sub2apiChannel(4, url, keys("monitor"))
	monitor := &model.ChannelCostMonitor{ChannelId: channel.Id, Platform: model.ChannelCostMonitorPlatformSub2API}
	collector := newChannelCostMonitorCollector()
	observed := collector.collect(context.Background(), monitor, channel)
	assert.Equal(t, priceMonitorRatioReasonRejected, observed.reason)
	assert.Len(t, api.billingCalls, priceMonitorSub2APIMaxRejectedPerHost)
}

func TestChannelCostMonitorChallengeDetection(t *testing.T) {
	header := http.Header{}
	header.Set("cf-mitigated", "challenge")
	assert.True(t, priceMonitorUpstreamChallenge(header, nil))
	assert.True(t, priceMonitorUpstreamChallenge(http.Header{}, []byte("<html>Turnstile verification</html>")))
	assert.False(t, priceMonitorUpstreamChallenge(http.Header{}, []byte("<html>ok</html>")))
}

func TestChannelCostMonitorLockedStillTrips(t *testing.T) {
	requireDB(t)
	channel, monitor := setupChannelCostMonitor(t, 1, 0.5)
	monitor.BaselineFingerprint = priceMonitorRatioSourceFingerprint(channel)
	monitor.CostLocked = true
	require.NoError(t, model.DB.Model(monitor).Updates(map[string]any{"baseline_fingerprint": monitor.BaselineFingerprint, "cost_locked": true}).Error)

	outcome := processChannelCostMonitor(context.Background(), monitor, channel, collectChannelCostRatio(1.2))
	require.NoError(t, outcome.err)
	assert.True(t, outcome.tripped)
	assert.Equal(t, 0.5, model.GetChannelCostRatio(channel.Id))
}

func setChannelCostMonitorGlobalEnabledForTest(t *testing.T, enabled bool) {
	t.Helper()
	original := price_monitor_setting.GetPriceMonitorSetting().ChannelCostMonitorEnabled
	t.Cleanup(func() {
		require.NoError(t, config.GlobalConfig.UpdateFromMap("price_monitor_setting", map[string]string{
			"channel_cost_monitor_enabled": strconv.FormatBool(original),
		}))
	})
	require.NoError(t, config.GlobalConfig.UpdateFromMap("price_monitor_setting", map[string]string{
		"channel_cost_monitor_enabled": strconv.FormatBool(enabled),
	}))
}

func TestChannelCostMonitorGlobalPauseSkipsScheduledTask(t *testing.T) {
	requireDB(t)
	setChannelCostMonitorGlobalEnabledForTest(t, false)
	_, monitor := setupChannelCostMonitor(t, 1, 0.5)

	assert.False(t, channelCostMonitorHandler{}.Enabled())
	summary, err := runChannelCostMonitorTask(context.Background(), nil)
	require.NoError(t, err)
	assert.Zero(t, summary)
	stored, err := model.GetChannelCostMonitor(monitor.ChannelId)
	require.NoError(t, err)
	assert.True(t, stored.Enabled, "the per-channel configuration survives a global pause")
}

func TestChannelCostMonitorGlobalPauseBeforeCollection(t *testing.T) {
	requireDB(t)
	setChannelCostMonitorGlobalEnabledForTest(t, false)
	channel, monitor := setupChannelCostMonitor(t, 1, 0.5)
	called := false
	collector := channelCostMonitorCollectionFunc(func(context.Context, *model.ChannelCostMonitor, *model.Channel) channelCostMonitorCollection {
		called = true
		return channelCostMonitorCollection{ratio: 2}
	})

	outcome := processChannelCostMonitor(context.Background(), monitor, channel, collector)
	require.NoError(t, outcome.err)
	assert.True(t, outcome.skipped)
	assert.False(t, called)
	assert.Equal(t, 0.5, model.GetChannelCostRatio(channel.Id))
}

func TestChannelCostMonitorGlobalPauseDuringCollectionDiscardsOutcome(t *testing.T) {
	requireDB(t)
	setChannelCostMonitorGlobalEnabledForTest(t, true)
	channel, monitor := setupChannelCostMonitor(t, 1, 0.5)
	monitor.BaselineFingerprint = priceMonitorRatioSourceFingerprint(channel)
	require.NoError(t, model.DB.Model(monitor).Update("baseline_fingerprint", monitor.BaselineFingerprint).Error)
	originalRevision := monitor.Revision
	collector := channelCostMonitorCollectionFunc(func(context.Context, *model.ChannelCostMonitor, *model.Channel) channelCostMonitorCollection {
		require.NoError(t, config.GlobalConfig.UpdateFromMap("price_monitor_setting", map[string]string{
			"channel_cost_monitor_enabled": "false",
		}))
		return channelCostMonitorCollection{ratio: 2, observation: `{"source":"test"}`}
	})

	outcome := processChannelCostMonitor(context.Background(), monitor, channel, collector)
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
	assert.Equal(t, originalRevision, storedMonitor.Revision)
	assert.Equal(t, monitor.State, storedMonitor.State)
	assert.Equal(t, monitor.LastRatio, storedMonitor.LastRatio)
}
