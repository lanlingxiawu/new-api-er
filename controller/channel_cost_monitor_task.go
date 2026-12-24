package controller

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/price_monitor_setting"

	"github.com/bytedance/gopkg/util/gopool"
	"gorm.io/gorm"
)

type channelCostMonitorHandler struct{}

func (channelCostMonitorHandler) Type() string { return model.SystemTaskTypeChannelCostMonitor }

func (channelCostMonitorHandler) Enabled() bool {
	return price_monitor_setting.GetPriceMonitorSetting().ChannelCostMonitorEnabled && model.HasEnabledChannelCostMonitors()
}

func (channelCostMonitorHandler) Interval() time.Duration { return 10 * time.Minute }

func (channelCostMonitorHandler) NewPayload() any { return nil }

func (channelCostMonitorHandler) Run(ctx context.Context, task *model.SystemTask, runnerID string) {
	summary, err := runChannelCostMonitorTask(ctx, service.NewSystemTaskProgressReporter(task, runnerID))
	if err != nil {
		finishSystemTaskHandler(task, runnerID, model.SystemTaskStatusFailed, summary, err)
		return
	}
	finishSystemTaskHandler(task, runnerID, model.SystemTaskStatusSucceeded, summary, nil)
}

type channelCostMonitorTaskSummary struct {
	Checked int `json:"checked"`
	Updated int `json:"updated"`
	Tripped int `json:"tripped"`
	Errors  int `json:"errors"`
}

type channelCostMonitorWorkGroup struct {
	monitors []*model.ChannelCostMonitor
	channels map[int]*model.Channel
}

type channelCostMonitorWorkResult struct {
	channel *model.Channel
	monitor *model.ChannelCostMonitor
	outcome channelCostMonitorOutcome
}

func runChannelCostMonitorTask(ctx context.Context, report func(processed, total int)) (channelCostMonitorTaskSummary, error) {
	if !price_monitor_setting.GetPriceMonitorSetting().ChannelCostMonitorEnabled {
		return channelCostMonitorTaskSummary{}, nil
	}
	monitors, err := model.ListEnabledChannelCostMonitors()
	if err != nil {
		return channelCostMonitorTaskSummary{}, err
	}
	groups := make(map[string]*channelCostMonitorWorkGroup)
	for _, monitor := range monitors {
		channel, err := model.GetChannelById(monitor.ChannelId, true)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			continue
		}
		if err != nil {
			return channelCostMonitorTaskSummary{}, err
		}
		host := upstreamCollectionHost(channel, monitor.Platform == model.ChannelCostMonitorPlatformNewAPI)
		group := groups[host]
		if group == nil {
			group = &channelCostMonitorWorkGroup{channels: map[int]*model.Channel{}}
			groups[host] = group
		}
		group.monitors = append(group.monitors, monitor)
		group.channels[channel.Id] = channel
	}

	jobs := make(chan *channelCostMonitorWorkGroup, len(groups))
	for _, group := range groups {
		jobs <- group
	}
	close(jobs)
	results := make(chan channelCostMonitorWorkResult, len(monitors))
	collector := newChannelCostMonitorCollector()
	var workers sync.WaitGroup
	for range min(priceMonitorUpstreamHostWorkers, len(groups)) {
		workers.Go(func() {
			for group := range jobs {
				for _, monitor := range group.monitors {
					if ctx.Err() != nil {
						return
					}
					channel := group.channels[monitor.ChannelId]
					outcome := runChannelCostMonitorSafely(ctx, monitor, channel, collector)
					results <- channelCostMonitorWorkResult{channel: channel, monitor: monitor, outcome: outcome}
					if outcome.rateLimited {
						// 收到 429 本轮跳过该主机剩余渠道，避免继续触发上游限流。
						break
					}
				}
			}
		})
	}
	go func() {
		workers.Wait()
		close(results)
	}()

	summary := channelCostMonitorTaskSummary{}
	for result := range results {
		summary.Checked++
		if result.outcome.err != nil {
			summary.Errors++
			common.SysError(fmt.Sprintf("channel cost monitor failed for channel %d: %v", result.channel.Id, result.outcome.err))
		}
		if result.outcome.updated {
			summary.Updated++
		}
		if result.outcome.tripped {
			summary.Tripped++
		}
		handleChannelCostMonitorSideEffects(result.channel, result.monitor, result.outcome)
		if report != nil {
			report(summary.Checked, len(monitors))
		}
	}
	return summary, nil
}

func runChannelCostMonitorSafely(ctx context.Context, monitor *model.ChannelCostMonitor, channel *model.Channel, collector channelCostRatioCollector) (outcome channelCostMonitorOutcome) {
	defer func() {
		if recovered := recover(); recovered != nil {
			outcome = channelCostMonitorOutcome{state: model.ChannelCostMonitorStateError, err: fmt.Errorf("channel cost monitor panic: %v", recovered)}
		}
	}()
	return processChannelCostMonitor(ctx, monitor, channel, collector)
}

func handleChannelCostMonitorSideEffects(channel *model.Channel, monitor *model.ChannelCostMonitor, outcome channelCostMonitorOutcome) {
	if outcome.skipped {
		return
	}
	if outcome.tripped {
		service.CloseActiveWebSocketsForChannel(channel.Id, service.ChannelDisabledCloseReason)
		recordChannelCostMonitorSystemAudit("channel.cost_monitor.trip", channel, map[string]any{"ratio": outcome.ratio})
	}
	if outcome.updated {
		recordChannelCostMonitorSystemAudit("channel.cost_monitor.auto_cost", channel, map[string]any{"ratio": outcome.ratio})
	}
	if outcome.err != nil {
		return
	}
	if outcome.updated || outcome.tripped || outcome.ratioChanged {
		triggerPriceMonitorRefreshAfterCostMonitor()
	}
	previousState := monitor.State
	switch {
	case outcome.tripped:
		notifyChannelCostMonitor(i18n.MsgChannelCostMonitorNotifyTrip, channel, outcome.ratio)
	case outcome.updated:
		notifyChannelCostMonitor(i18n.MsgChannelCostMonitorNotifyAutoCost, channel, outcome.ratio)
	case outcome.state == model.ChannelCostMonitorStateConfirm && previousState != model.ChannelCostMonitorStateConfirm:
		notifyChannelCostMonitor(i18n.MsgChannelCostMonitorNotifyConfirm, channel, outcome.ratio)
	case outcome.failCount == 3:
		notifyChannelCostMonitor(i18n.MsgChannelCostMonitorNotifyError, channel, outcome.ratio)
	case previousState == model.ChannelCostMonitorStateError && (outcome.state == model.ChannelCostMonitorStateOK || outcome.state == model.ChannelCostMonitorStateLocked || outcome.state == model.ChannelCostMonitorStateUpdated):
		notifyChannelCostMonitor(i18n.MsgChannelCostMonitorNotifyRecovered, channel, outcome.ratio)
	case monitor.BaselineFingerprint != "" && monitor.BaselineFingerprint != priceMonitorRatioSourceFingerprint(channel):
		notifyChannelCostMonitor(i18n.MsgChannelCostMonitorNotifyBaseline, channel, outcome.ratio)
	}
}

func triggerPriceMonitorRefreshAfterCostMonitor() {
	if !common.IsMasterNode {
		return
	}
	gopool.Go(func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				common.SysError(fmt.Sprintf("panic during price monitor refresh after cost monitor: %v", recovered))
			}
		}()
		if _, err := refreshPriceMonitorSnapshotInPlace(); err != nil {
			common.SysError("price monitor refresh after cost monitor failed: " + err.Error())
		}
	})
}

func notifyChannelCostMonitor(messageKey string, channel *model.Channel, ratio float64) {
	service.NotifyChannelWatchers(dto.NotifyTypeChannelUpdate, func(lang string) (string, string) {
		params := map[string]any{"Name": channel.Name, "Id": channel.Id, "Ratio": ratio}
		return i18n.Translate(lang, i18n.MsgChannelCostMonitorNotifySubject, params), i18n.Translate(lang, messageKey, params)
	})
}

func recordChannelCostMonitorSystemAudit(action string, channel *model.Channel, params map[string]any) {
	if params == nil {
		params = map[string]any{}
	}
	params["channel_id"] = channel.Id
	params["channel_name"] = channel.Name
	model.RecordAuditLog(nil, model.AuditLog{
		Username:   "system",
		ActorRole:  common.RoleRootUser,
		Category:   model.AuditCategoryOperation,
		Action:     action,
		Success:    true,
		AuthMethod: "system",
		Other: model.AuditOther{Op: &model.AuditOperation{
			Action: action,
			Params: params,
		}},
	})
}
