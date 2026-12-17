package controller

import (
	"strconv"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func channelCostMonitorCtx(t *testing.T, method, path string, channelID int, body any) (*gin.Context, func() apiResp) {
	t.Helper()
	ctx, recorder := newCtx(t, method, path, body)
	ctx.Params = gin.Params{{Key: "id", Value: strconv.Itoa(channelID)}}
	asAdmin(ctx, 1)
	return ctx, func() apiResp { return decodeResp(t, recorder) }
}

func TestUpdateChannelCostMonitor(t *testing.T) {
	requireDB(t)
	channel := mkChannel(t, nil)
	ctx, response := channelCostMonitorCtx(t, "PUT", "/api/channel/:id/cost_monitor", channel.Id, map[string]any{
		"enabled":           false,
		"platform":          model.ChannelCostMonitorPlatformNewAPI,
		"threshold_percent": 12.5,
	})
	UpdateChannelCostMonitor(ctx)
	require.True(t, response().Success)
	monitor, err := model.GetChannelCostMonitor(channel.Id)
	require.NoError(t, err)
	require.NotNil(t, monitor)
	assert.False(t, monitor.Enabled)
	assert.Equal(t, 12.5, monitor.ThresholdPercent)
	assert.Equal(t, model.ChannelCostMonitorPlatformNewAPI, monitor.Platform)
}

func TestUpdateChannelCostMonitorRejectsPlatformMismatch(t *testing.T) {
	requireDB(t)
	channel := mkChannel(t, func(channel *model.Channel) { channel.Type = constant.ChannelTypeSub2API })
	ctx, response := channelCostMonitorCtx(t, "PUT", "/api/channel/:id/cost_monitor", channel.Id, map[string]any{
		"enabled":  false,
		"platform": model.ChannelCostMonitorPlatformNewAPI,
	})
	UpdateChannelCostMonitor(ctx)
	assert.False(t, response().Success)
	monitor, err := model.GetChannelCostMonitor(channel.Id)
	require.NoError(t, err)
	assert.Nil(t, monitor)
}

func TestConfirmChannelCostMonitor(t *testing.T) {
	requireDB(t)
	setChannelCostMonitorGlobalEnabledForTest(t, false)
	channel, monitor := setupChannelCostMonitor(t, 1, 0.5)
	monitor.BaselineFingerprint = priceMonitorRatioSourceFingerprint(channel)
	require.NoError(t, model.DB.Model(monitor).Update("baseline_fingerprint", monitor.BaselineFingerprint).Error)
	changed, err := model.DisableChannelForCostMonitor(channel.Id, "ratio increased")
	require.NoError(t, err)
	require.True(t, changed)

	ctx, response := channelCostMonitorCtx(t, "POST", "/api/channel/:id/cost_monitor/confirm", channel.Id, map[string]any{
		"ratio":          2.0,
		"enable_channel": true,
	})
	ConfirmChannelCostMonitor(ctx)
	require.True(t, response().Success)
	assert.Equal(t, 1.0, model.GetChannelCostRatio(channel.Id))
	stored, err := model.GetChannelById(channel.Id, false)
	require.NoError(t, err)
	assert.Equal(t, common.ChannelStatusEnabled, stored.Status)
	assert.Zero(t, stored.CostMonitorDisabledAt)
	monitor, err = model.GetChannelCostMonitor(channel.Id)
	require.NoError(t, err)
	assert.Equal(t, 2.0, monitor.BaselineRatio)
	assert.Zero(t, monitor.TrippedAt)
}

func TestUnlockChannelCostMonitorWhileGlobalDisabled(t *testing.T) {
	requireDB(t)
	setChannelCostMonitorGlobalEnabledForTest(t, false)
	channel, monitor := setupChannelCostMonitor(t, 1, 0.5)
	require.NoError(t, model.DB.Model(monitor).Updates(map[string]any{
		"cost_locked": true,
		"state":       model.ChannelCostMonitorStateLocked,
	}).Error)

	ctx, response := channelCostMonitorCtx(t, "POST", "/api/channel/:id/cost_monitor/unlock", channel.Id, map[string]any{})
	UnlockChannelCostMonitor(ctx)
	require.True(t, response().Success)
	stored, err := model.GetChannelCostMonitor(channel.Id)
	require.NoError(t, err)
	assert.False(t, stored.CostLocked)
}

func TestPriceMonitorCostRatioManualAndUpstreamModes(t *testing.T) {
	requireDB(t)
	channel, monitor := setupChannelCostMonitor(t, 1, 0.5)
	monitor.BaselineFingerprint = priceMonitorRatioSourceFingerprint(channel)
	require.NoError(t, model.DB.Model(monitor).Update("baseline_fingerprint", monitor.BaselineFingerprint).Error)

	ctx, response := costRatioCtx(t, channel.Id, map[string]any{"cost_ratio": 0.8, "source": "manual"})
	UpdatePriceMonitorChannelCostRatio(ctx)
	require.True(t, response().Success)
	monitor, err := model.GetChannelCostMonitor(channel.Id)
	require.NoError(t, err)
	assert.True(t, monitor.CostLocked)

	ctx, response = costRatioCtx(t, channel.Id, map[string]any{"cost_ratio": 1.2, "source": "upstream"})
	UpdatePriceMonitorChannelCostRatio(ctx)
	require.True(t, response().Success)
	monitor, err = model.GetChannelCostMonitor(channel.Id)
	require.NoError(t, err)
	assert.False(t, monitor.CostLocked)
	assert.Equal(t, 1.2, monitor.BaselineRatio)
	assert.Equal(t, 1.2, model.GetChannelCostRatio(channel.Id))
}

func TestPriceMonitorSettingsChannelCostMonitorGlobalSwitch(t *testing.T) {
	request := priceMonitorSettingsRequest{IntervalMinutes: 360, TimeoutSeconds: 10}
	values, ok := validatePriceMonitorSettingsRequest(request)
	require.True(t, ok)
	assert.NotContains(t, values, "channel_cost_monitor_enabled", "old clients preserve the saved value")

	disabled := false
	request.ChannelCostMonitorEnabled = &disabled
	values, ok = validatePriceMonitorSettingsRequest(request)
	require.True(t, ok)
	assert.Equal(t, "false", values["channel_cost_monitor_enabled"])

	enabled := true
	request.ChannelCostMonitorEnabled = &enabled
	values, ok = validatePriceMonitorSettingsRequest(request)
	require.True(t, ok)
	assert.Equal(t, "true", values["channel_cost_monitor_enabled"])
}

func TestGetChannelCostMonitorIncludesGlobalStatus(t *testing.T) {
	requireDB(t)
	setChannelCostMonitorGlobalEnabledForTest(t, false)
	channel := mkChannel(t, nil)
	ctx, response := channelCostMonitorCtx(t, "GET", "/api/channel/:id/cost_monitor", channel.Id, nil)

	GetChannelCostMonitor(ctx)
	result := response()
	require.True(t, result.Success)
	var data struct {
		ChannelId     int  `json:"channel_id"`
		GlobalEnabled bool `json:"global_enabled"`
	}
	require.NoError(t, common.Unmarshal(result.Data, &data))
	assert.Equal(t, channel.Id, data.ChannelId)
	assert.False(t, data.GlobalEnabled)
}
