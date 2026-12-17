package controller

import (
	"errors"
	"math"
	"net/http"
	"strconv"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"

	"github.com/gin-gonic/gin"
)

// maxPriceMonitorCostRatio 只拦明显的误输入（多打一个 0），不是业务上限。
const maxPriceMonitorCostRatio = 100

// GetPriceMonitorChannelCosts 返回各渠道的成本系数核对结果，需要处理的排在前面。
func GetPriceMonitorChannelCosts(c *gin.Context) {
	snapshot := getPriceMonitorStore().Get()
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data": gin.H{
			"checked_at": snapshot.CheckedAt,
			"items":      priceMonitorChannelCostList(snapshot),
		},
	})
}

type priceMonitorCostRatioRequest struct {
	CostRatio *float64 `json:"cost_ratio"`
	Source    string   `json:"source"`
}

// UpdatePriceMonitorChannelCostRatio 在巡检页修改渠道成本系数（「采用上游倍率」与手动修改共用）。
// 写入走与渠道编辑抽屉相同的 UpsertChannelCostConfig（含缓存失效），随后就地重算快照。
func UpdatePriceMonitorChannelCostRatio(c *gin.Context) {
	channelId, err := strconv.Atoi(c.Param("id"))
	if err != nil || channelId <= 0 {
		common.ApiErrorI18n(c, i18n.MsgInvalidParams)
		return
	}
	var request priceMonitorCostRatioRequest
	if err := common.DecodeJson(c.Request.Body, &request); err != nil || request.CostRatio == nil {
		common.ApiErrorI18n(c, i18n.MsgInvalidParams)
		return
	}
	costRatio := *request.CostRatio
	if math.IsNaN(costRatio) || math.IsInf(costRatio, 0) || costRatio < 0 || costRatio > maxPriceMonitorCostRatio {
		common.ApiErrorI18n(c, i18n.MsgPriceMonitorCostRatioInvalid, map[string]any{"Max": maxPriceMonitorCostRatio})
		return
	}
	channel, err := model.GetChannelById(channelId, false)
	if err != nil || channel == nil || channel.Status != common.ChannelStatusEnabled {
		common.ApiErrorI18n(c, i18n.MsgPriceMonitorChannelUnavailable)
		return
	}
	config, err := model.GetChannelCostConfig(channelId)
	if err != nil {
		logger.LogError(c, "price monitor failed to read channel cost config: "+err.Error())
		common.ApiErrorI18n(c, i18n.MsgRetryLater)
		return
	}
	if request.Source != "" && request.Source != "manual" && request.Source != "upstream" {
		common.ApiErrorI18n(c, i18n.MsgInvalidParams)
		return
	}
	if request.Source == "upstream" {
		err = model.AdoptChannelCostUpstreamRatio(channelId, costRatio, config.Revision, priceMonitorRatioSourceFingerprint(channel), model.RequestAuditChanges(c))
	} else {
		err = model.UpdateChannelCostConfig(channelId, costRatio, config.Revision, true, model.RequestAuditChanges(c))
	}
	if errors.Is(err, model.ErrChannelCostRevisionConflict) {
		common.ApiErrorI18n(c, i18n.MsgChannelCostMonitorRevisionConflict)
		return
	}
	if err != nil {
		logger.LogError(c, "price monitor failed to update channel cost ratio: "+err.Error())
		common.ApiErrorI18n(c, i18n.MsgRetryLater)
		return
	}
	recordManageAudit(c, "price_monitor.cost_ratio.update", map[string]interface{}{
		"channel_id": channelId,
		"from":       config.CostRatio,
		"to":         costRatio,
		"source":     request.Source,
	})
	if request.Source != "upstream" {
		recordChannelCostMonitorLock(c, channelId)
	}
	refreshed := refreshPriceMonitorAfterChange(c)
	var item *PriceMonitorChannelCost
	for _, cost := range priceMonitorChannelCostList(getPriceMonitorStore().Get()) {
		if cost.ChannelId == channelId {
			cost := cost
			item = &cost
			break
		}
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "message": "", "data": gin.H{"refreshed": refreshed, "item": item}})
}

// refreshPriceMonitorAfterChange 在一次修改成功后就地重算快照。重算失败不影响已经成功的修改，
// 只记日志，结果等下一轮巡检刷新。
func refreshPriceMonitorAfterChange(c *gin.Context) bool {
	refreshed, err := refreshPriceMonitorSnapshotInPlace()
	if err != nil {
		logger.LogError(c, "price monitor in-place refresh failed: "+err.Error())
		return false
	}
	return refreshed
}
