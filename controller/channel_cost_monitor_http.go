package controller

import (
	"context"
	"errors"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/price_monitor_setting"

	"github.com/bytedance/gopkg/util/gopool"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type channelCostMonitorRequest struct {
	Enabled          *bool    `json:"enabled"`
	Platform         string   `json:"platform"`
	ThresholdPercent *float64 `json:"threshold_percent"`
	BaselineMode     string   `json:"baseline_mode"`
}

type channelCostMonitorConfirmRequest struct {
	Ratio         *float64 `json:"ratio"`
	EnableChannel bool     `json:"enable_channel"`
}

type channelCostMonitorResponse struct {
	*model.ChannelCostMonitor
	GlobalEnabled bool `json:"global_enabled"`
}

func defaultChannelCostMonitor(channel *model.Channel) *model.ChannelCostMonitor {
	platform := model.ChannelCostMonitorPlatformNewAPI
	if channel.Type == constant.ChannelTypeSub2API {
		platform = model.ChannelCostMonitorPlatformSub2API
	}
	return &model.ChannelCostMonitor{
		ChannelId:        channel.Id,
		Platform:         platform,
		ThresholdPercent: 10,
		State:            model.ChannelCostMonitorStatePending,
	}
}

func GetChannelCostMonitor(c *gin.Context) {
	channel, ok := channelForCostMonitor(c)
	if !ok {
		return
	}
	monitor, err := model.GetChannelCostMonitor(channel.Id)
	if err != nil {
		channelCostMonitorApiError(c, err)
		return
	}
	if monitor == nil {
		monitor = defaultChannelCostMonitor(channel)
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "message": "", "data": channelCostMonitorResponse{
		ChannelCostMonitor: monitor,
		GlobalEnabled:      price_monitor_setting.GetPriceMonitorSetting().ChannelCostMonitorEnabled,
	}})
}

func UpdateChannelCostMonitor(c *gin.Context) {
	channel, ok := channelForCostMonitor(c)
	if !ok {
		return
	}
	var request channelCostMonitorRequest
	if err := common.DecodeJson(c.Request.Body, &request); err != nil {
		common.ApiErrorI18n(c, i18n.MsgInvalidParams)
		return
	}
	existing, err := model.GetChannelCostMonitor(channel.Id)
	if err != nil {
		channelCostMonitorApiError(c, err)
		return
	}
	if existing == nil {
		existing = defaultChannelCostMonitor(channel)
	}
	enabled := existing.Enabled
	if request.Enabled != nil {
		enabled = *request.Enabled
	}
	platform := existing.Platform
	if request.Platform != "" {
		platform = request.Platform
	}
	if platform != model.ChannelCostMonitorPlatformNewAPI && platform != model.ChannelCostMonitorPlatformSub2API {
		common.ApiErrorI18n(c, i18n.MsgChannelCostMonitorPlatformMismatch)
		return
	}
	if channel.Type == constant.ChannelTypeSub2API && platform != model.ChannelCostMonitorPlatformSub2API {
		common.ApiErrorI18n(c, i18n.MsgChannelCostMonitorPlatformMismatch)
		return
	}
	threshold := existing.ThresholdPercent
	if request.ThresholdPercent != nil {
		threshold = *request.ThresholdPercent
	}
	if math.IsNaN(threshold) || math.IsInf(threshold, 0) || threshold < 0 || threshold > 1000 {
		common.ApiErrorI18n(c, i18n.MsgChannelCostMonitorThresholdInvalid)
		return
	}
	baselineMode := request.BaselineMode
	if baselineMode == "" {
		baselineMode = "current"
	}
	if baselineMode != "current" && baselineMode != "upstream" {
		common.ApiErrorI18n(c, i18n.MsgInvalidParams)
		return
	}
	monitor, err := model.ConfigureChannelCostMonitor(model.ChannelCostMonitorConfiguration{
		ChannelId:        channel.Id,
		Enabled:          enabled,
		Platform:         platform,
		ThresholdPercent: threshold,
		BaselineMode:     baselineMode,
	})
	if err != nil {
		channelCostMonitorApiError(c, err)
		return
	}
	recordManageAudit(c, "channel.cost_monitor.update", map[string]any{
		"channel_id":        channel.Id,
		"enabled":           enabled,
		"platform":          platform,
		"threshold_percent": threshold,
		"baseline_mode":     baselineMode,
	})
	if enabled {
		triggerChannelCostMonitor(channel.Id)
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "message": "", "data": monitor})
}

func ConfirmChannelCostMonitor(c *gin.Context) {
	channel, ok := channelForCostMonitor(c)
	if !ok {
		return
	}
	var request channelCostMonitorConfirmRequest
	if err := common.DecodeJson(c.Request.Body, &request); err != nil || request.Ratio == nil {
		common.ApiErrorI18n(c, i18n.MsgInvalidParams)
		return
	}
	monitor, err := model.ConfirmChannelCostMonitor(channel.Id, *request.Ratio, priceMonitorRatioSourceFingerprint(channel), request.EnableChannel)
	if err != nil {
		channelCostMonitorApiError(c, err)
		return
	}
	recordManageAudit(c, "channel.cost_monitor.confirm", map[string]any{
		"channel_id":     channel.Id,
		"ratio":          *request.Ratio,
		"enable_channel": request.EnableChannel,
	})
	refreshPriceMonitorAfterChange(c)
	c.JSON(http.StatusOK, gin.H{"success": true, "message": "", "data": monitor})
}

func UnlockChannelCostMonitor(c *gin.Context) {
	channel, ok := channelForCostMonitor(c)
	if !ok {
		return
	}
	monitor, err := model.UnlockChannelCostMonitor(channel.Id, priceMonitorRatioSourceFingerprint(channel))
	if err != nil {
		channelCostMonitorApiError(c, err)
		return
	}
	recordManageAudit(c, "channel.cost_monitor.lock", map[string]any{"channel_id": channel.Id, "cost_locked": false})
	c.JSON(http.StatusOK, gin.H{"success": true, "message": "", "data": monitor})
}

func channelForCostMonitor(c *gin.Context) (*model.Channel, bool) {
	channelId, err := strconv.Atoi(c.Param("id"))
	if err != nil || channelId <= 0 {
		common.ApiErrorI18n(c, i18n.MsgInvalidParams)
		return nil, false
	}
	channel, err := model.GetChannelById(channelId, true)
	if err != nil {
		channelCostMonitorApiError(c, err)
		return nil, false
	}
	return channel, true
}

func channelCostMonitorApiError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, model.ErrChannelCostRevisionConflict), errors.Is(err, model.ErrChannelCostMonitorConflict):
		common.ApiErrorI18n(c, i18n.MsgChannelCostMonitorRevisionConflict)
	case errors.Is(err, model.ErrChannelCostRatioInvalid):
		common.ApiErrorI18n(c, i18n.MsgChannelCostMonitorRatioInvalid)
	case errors.Is(err, gorm.ErrRecordNotFound):
		common.ApiErrorI18n(c, i18n.MsgChannelCostMonitorNotConfigured)
	default:
		logger.LogError(c, "channel cost monitor operation failed: "+err.Error())
		common.ApiErrorI18n(c, i18n.MsgRetryLater)
	}
}

func triggerChannelCostMonitor(channelId int) {
	if !price_monitor_setting.GetPriceMonitorSetting().ChannelCostMonitorEnabled {
		return
	}
	gopool.Go(func() {
		if !price_monitor_setting.GetPriceMonitorSetting().ChannelCostMonitorEnabled {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		defer func() {
			if recovered := recover(); recovered != nil {
				common.SysError("panic during immediate channel cost monitor collection")
			}
		}()
		monitor, err := model.GetChannelCostMonitor(channelId)
		if err != nil || monitor == nil || !monitor.Enabled {
			return
		}
		channel, err := model.GetChannelById(channelId, true)
		if err != nil || channel.Status != common.ChannelStatusEnabled {
			return
		}
		outcome := runChannelCostMonitorSafely(ctx, monitor, channel, newChannelCostMonitorCollector())
		if outcome.err != nil {
			logger.LogError(nil, "immediate channel cost monitor collection failed: "+outcome.err.Error())
			return
		}
		handleChannelCostMonitorSideEffects(channel, monitor, outcome)
	})
}

func recordChannelCostMonitorLock(c *gin.Context, channelId int) {
	monitor, err := model.GetChannelCostMonitor(channelId)
	if err != nil || monitor == nil || !monitor.CostLocked {
		return
	}
	recordManageAudit(c, "channel.cost_monitor.lock", map[string]any{"channel_id": channelId, "cost_locked": true})
}

func fillChannelCostMonitors(channels []*model.Channel) {
	monitors, err := model.GetChannelCostMonitors(channelIDsFromChannels(channels))
	if err != nil {
		common.SysError("failed to load channel cost monitors: " + err.Error())
		return
	}
	for _, channel := range channels {
		channel.CostMonitor = monitors[channel.Id]
	}
}
