package controller

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/price_monitor_setting"
)

const channelCostMonitorRequestTimeout = 15 * time.Second

type channelCostMonitorCollection struct {
	ratio       float64
	reason      string
	observation string
}

type channelCostRatioCollector interface {
	collect(ctx context.Context, monitor *model.ChannelCostMonitor, channel *model.Channel) channelCostMonitorCollection
}

type channelCostMonitorOutcome struct {
	state        string
	err          error
	updated      bool
	tripped      bool
	skipped      bool
	rateLimited  bool
	ratioChanged bool
	ratio        float64
	failCount    int
}

type channelCostMonitorCollector struct {
	unified *upstreamRatioCollector
}

func newChannelCostMonitorCollector() *channelCostMonitorCollector {
	return &channelCostMonitorCollector{
		unified: newUpstreamRatioCollector(channelCostMonitorRequestTimeout, nil),
	}
}

type channelCostMonitorObservation struct {
	Platform       string                        `json:"platform"`
	Ratio          float64                       `json:"ratio"`
	WorstCaseRatio *float64                      `json:"worst_case_ratio,omitempty"`
	Group          string                        `json:"group,omitempty"`
	Groups         []string                      `json:"groups,omitempty"`
	PeakMultiplier *float64                      `json:"peak_multiplier,omitempty"`
	PeakWindow     string                        `json:"peak_window,omitempty"`
	NextKeyCursor  int                           `json:"next_key_cursor,omitempty"`
	Keys           []upstreamKeyRatioObservation `json:"keys,omitempty"`
}

func (c *channelCostMonitorCollector) collect(ctx context.Context, monitor *model.ChannelCostMonitor, channel *model.Channel) channelCostMonitorCollection {
	if channel.Type == constant.ChannelTypeSub2API && monitor.Platform != model.ChannelCostMonitorPlatformSub2API {
		return channelCostMonitorCollection{reason: "platform_mismatch"}
	}
	switch monitor.Platform {
	case model.ChannelCostMonitorPlatformNewAPI:
		if !priceMonitorHasAccountCredential(channel) {
			return channelCostMonitorCollection{reason: "credential_missing"}
		}
		return c.collectNewAPI(ctx, monitor, channel)
	case model.ChannelCostMonitorPlatformSub2API:
		return c.collectSub2API(ctx, monitor, channel)
	default:
		return channelCostMonitorCollection{reason: "platform_mismatch"}
	}
}

func channelCostMonitorPreviousRotation(monitor *model.ChannelCostMonitor, channel *model.Channel) upstreamRatioRotationState {
	if monitor.BaselineFingerprint != priceMonitorRatioSourceFingerprint(channel) || monitor.Observation == "" {
		return upstreamRatioRotationState{}
	}
	var previous channelCostMonitorObservation
	if err := common.UnmarshalJsonStr(monitor.Observation, &previous); err != nil {
		return upstreamRatioRotationState{}
	}
	return upstreamRatioRotationState{
		NextKeyCursor: previous.NextKeyCursor,
		Keys:          previous.Keys,
	}
}

func (c *channelCostMonitorCollector) collectNewAPI(ctx context.Context, monitor *model.ChannelCostMonitor, channel *model.Channel) channelCostMonitorCollection {
	observed := c.unified.collectNewAPI(ctx, channel, channelCostMonitorPreviousRotation(monitor, channel))
	return formatChannelCostMonitorCollection(monitor.Platform, observed, priceMonitorRatioReasonNotSupported)
}

func (c *channelCostMonitorCollector) collectSub2API(ctx context.Context, monitor *model.ChannelCostMonitor, channel *model.Channel) channelCostMonitorCollection {
	observed := c.unified.collectSub2API(ctx, channel, channelCostMonitorPreviousRotation(monitor, channel), priceMonitorSub2APIMaxRejectedPerHost)
	return formatChannelCostMonitorCollection(monitor.Platform, observed, priceMonitorRatioReasonSub2APIUnsupported)
}

func formatChannelCostMonitorCollection(platform string, observed priceMonitorRatioObservation, unsupportedReason string) channelCostMonitorCollection {
	detail := channelCostMonitorObservation{
		Platform:       platform,
		Group:          observed.group,
		Groups:         observed.groups,
		PeakMultiplier: observed.peakMultiplier,
		PeakWindow:     observed.peakWindow,
		NextKeyCursor:  observed.nextKeyCursor,
		Keys:           observed.keys,
	}
	if observed.ok {
		detail.Ratio = observed.ratio
		if observed.worstCaseRatio != nil && !nearlyEqual(*observed.worstCaseRatio, observed.ratio) {
			detail.WorstCaseRatio = observed.worstCaseRatio
		}
	}
	encoded, err := common.Marshal(detail)
	if err != nil {
		return channelCostMonitorCollection{reason: priceMonitorRatioReasonUnavailable}
	}
	if !observed.ok {
		reason := observed.reason
		if reason == unsupportedReason {
			reason = "platform_mismatch"
		}
		if reason == "" {
			reason = priceMonitorRatioReasonUnavailable
		}
		return channelCostMonitorCollection{reason: reason, observation: string(encoded)}
	}
	return channelCostMonitorCollection{ratio: observed.ratio, observation: string(encoded)}
}

func processChannelCostMonitor(ctx context.Context, monitor *model.ChannelCostMonitor, channel *model.Channel, collector channelCostRatioCollector) channelCostMonitorOutcome {
	if !price_monitor_setting.GetPriceMonitorSetting().ChannelCostMonitorEnabled {
		return channelCostMonitorOutcome{state: monitor.State, skipped: true}
	}
	collection := collector.collect(ctx, monitor, channel)
	if !price_monitor_setting.GetPriceMonitorSetting().ChannelCostMonitorEnabled {
		return channelCostMonitorOutcome{state: monitor.State, skipped: true}
	}
	now := common.GetTimestamp()
	if collection.reason != "" {
		state := model.ChannelCostMonitorStateError
		if collection.reason == "credential_missing" {
			state = model.ChannelCostMonitorStateNotSetup
		}
		err := model.RecordChannelCostMonitorObservation(monitor, model.ChannelCostMonitorObservationUpdate{
			State:       state,
			LastError:   collection.reason,
			Observation: collection.observation,
			Now:         now,
		})
		return channelCostMonitorOutcome{
			state:       state,
			err:         ignoreChannelCostMonitorConflict(err),
			rateLimited: collection.reason == priceMonitorRatioReasonRateLimited,
			failCount:   monitor.FailCount + 1,
		}
	}
	ratio := collection.ratio
	if !isValidUpstreamRatio(ratio) {
		err := model.RecordChannelCostMonitorObservation(monitor, model.ChannelCostMonitorObservationUpdate{
			State:     model.ChannelCostMonitorStateError,
			LastError: "ratio_invalid",
			Now:       now,
		})
		return channelCostMonitorOutcome{state: model.ChannelCostMonitorStateError, err: ignoreChannelCostMonitorConflict(err)}
	}
	fingerprint := priceMonitorRatioSourceFingerprint(channel)
	ratioChanged := monitor.LastSuccessAt == 0 || monitor.BaselineFingerprint != fingerprint || !nearlyEqual(ratio, monitor.LastRatio)
	if monitor.BaselineFingerprint == "" || monitor.BaselineFingerprint != fingerprint {
		if monitor.InitializeCost {
			config, err := model.GetChannelCostConfig(channel.Id)
			if err != nil {
				return channelCostMonitorOutcome{state: model.ChannelCostMonitorStateError, err: err}
			}
			err = model.ApplyChannelCostMonitorUpdate(model.ChannelCostMonitorAutomaticUpdate{
				ChannelId:           channel.Id,
				CostRatio:           ratio,
				ExpectedRevision:    config.Revision,
				ExpectedBaseline:    monitor.BaselineRatio,
				ObservedRatio:       ratio,
				Fingerprint:         monitor.BaselineFingerprint,
				ObservedFingerprint: fingerprint,
				Observation:         collection.observation,
				Now:                 now,
			})
			return channelCostMonitorOutcome{state: model.ChannelCostMonitorStateUpdated, err: ignoreChannelCostMonitorConflict(err), updated: err == nil, ratioChanged: ratioChanged, ratio: ratio}
		}
		state := channelCostMonitorNormalState(monitor)
		err := model.RecordChannelCostMonitorObservation(monitor, model.ChannelCostMonitorObservationUpdate{
			State:         state,
			Observation:   collection.observation,
			Ratio:         &ratio,
			BaselineRatio: &ratio,
			Fingerprint:   fingerprint,
			ResetBaseline: true,
			Now:           now,
		})
		return channelCostMonitorOutcome{state: state, err: ignoreChannelCostMonitorConflict(err), ratioChanged: ratioChanged, ratio: ratio}
	}

	baseline := monitor.BaselineRatio
	if math.Abs(ratio-baseline) <= math.Max(math.Abs(baseline), 1)*1e-9 {
		state := channelCostMonitorNormalState(monitor)
		err := model.RecordChannelCostMonitorObservation(monitor, model.ChannelCostMonitorObservationUpdate{
			State:       state,
			Observation: collection.observation,
			Ratio:       &ratio,
			Now:         now,
		})
		return channelCostMonitorOutcome{state: state, err: ignoreChannelCostMonitorConflict(err), ratioChanged: ratioChanged, ratio: ratio}
	}

	threshold := monitor.ThresholdPercent / 100
	increase := baseline == 0 && ratio > 0
	if baseline > 0 {
		delta := ratio/baseline - 1
		increase = delta > threshold+1e-9
		if delta < -threshold-1e-9 {
			err := model.RecordChannelCostMonitorObservation(monitor, model.ChannelCostMonitorObservationUpdate{
				State:       model.ChannelCostMonitorStateConfirm,
				LastError:   "ratio_decreased",
				Observation: collection.observation,
				Ratio:       &ratio,
				Now:         now,
			})
			return channelCostMonitorOutcome{state: model.ChannelCostMonitorStateConfirm, err: ignoreChannelCostMonitorConflict(err), ratioChanged: ratioChanged, ratio: ratio}
		}
		if math.Abs(delta) <= threshold+1e-9 {
			if monitor.CostLocked {
				err := model.RecordChannelCostMonitorObservation(monitor, model.ChannelCostMonitorObservationUpdate{
					State:       model.ChannelCostMonitorStateLocked,
					Observation: collection.observation,
					Ratio:       &ratio,
					Now:         now,
				})
				return channelCostMonitorOutcome{state: model.ChannelCostMonitorStateLocked, err: ignoreChannelCostMonitorConflict(err), ratioChanged: ratioChanged, ratio: ratio}
			}
			config, err := model.GetChannelCostConfig(channel.Id)
			if err != nil {
				return channelCostMonitorOutcome{state: model.ChannelCostMonitorStateError, err: err}
			}
			newCost := math.Round(config.CostRatio*ratio/baseline*1e6) / 1e6
			err = model.ApplyChannelCostMonitorUpdate(model.ChannelCostMonitorAutomaticUpdate{
				ChannelId:        channel.Id,
				CostRatio:        newCost,
				ExpectedRevision: config.Revision,
				ExpectedBaseline: baseline,
				ObservedRatio:    ratio,
				Fingerprint:      fingerprint,
				Observation:      collection.observation,
				Now:              now,
			})
			return channelCostMonitorOutcome{state: model.ChannelCostMonitorStateUpdated, err: ignoreChannelCostMonitorConflict(err), updated: err == nil, ratioChanged: ratioChanged, ratio: ratio}
		}
	}
	if increase {
		change := 0.0
		if baseline > 0 {
			change = (ratio/baseline - 1) * 100
		}
		reason := fmt.Sprintf("成本监控熔断：上游倍率 %.6g → %.6g（%+.2f%%）", baseline, ratio, change)
		changed, err := model.DisableChannelForCostMonitor(channel.Id, reason)
		if err != nil {
			return channelCostMonitorOutcome{state: model.ChannelCostMonitorStateError, err: err, ratioChanged: ratioChanged, ratio: ratio}
		}
		if !changed {
			return channelCostMonitorOutcome{state: model.ChannelCostMonitorStateOK, ratioChanged: ratioChanged, ratio: ratio}
		}
		err = model.RecordChannelCostMonitorObservation(monitor, model.ChannelCostMonitorObservationUpdate{
			State:       model.ChannelCostMonitorStateTripped,
			LastError:   "ratio_increased",
			Observation: collection.observation,
			Ratio:       &ratio,
			Tripped:     true,
			Now:         now,
		})
		return channelCostMonitorOutcome{state: model.ChannelCostMonitorStateTripped, err: ignoreChannelCostMonitorConflict(err), tripped: true, ratioChanged: ratioChanged, ratio: ratio}
	}
	return channelCostMonitorOutcome{state: model.ChannelCostMonitorStateOK, ratioChanged: ratioChanged, ratio: ratio}
}

func channelCostMonitorNormalState(monitor *model.ChannelCostMonitor) string {
	if monitor.CostLocked {
		return model.ChannelCostMonitorStateLocked
	}
	return model.ChannelCostMonitorStateOK
}

func ignoreChannelCostMonitorConflict(err error) error {
	if errors.Is(err, model.ErrChannelCostMonitorConflict) || errors.Is(err, model.ErrChannelCostRevisionConflict) {
		return nil
	}
	return err
}
