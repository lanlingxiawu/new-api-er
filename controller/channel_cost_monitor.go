package controller

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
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
	state     string
	err       error
	updated   bool
	tripped   bool
	skipped   bool
	ratio     float64
	failCount int
}

type channelCostMonitorCollector struct {
	official *priceMonitorOfficialResolver
	sub2api  *priceMonitorSub2APIRun
	timeout  time.Duration
}

func newChannelCostMonitorCollector() *channelCostMonitorCollector {
	return &channelCostMonitorCollector{
		official: &priceMonitorOfficialResolver{timeout: channelCostMonitorRequestTimeout, accounts: map[string]*priceMonitorAccount{}},
		sub2api:  newPriceMonitorSub2APIRun(),
		timeout:  channelCostMonitorRequestTimeout,
	}
}

type channelCostMonitorObservation struct {
	Platform       string                             `json:"platform"`
	Ratio          float64                            `json:"ratio"`
	Groups         []string                           `json:"groups,omitempty"`
	PeakMultiplier *float64                           `json:"peak_multiplier,omitempty"`
	PeakWindow     string                             `json:"peak_window,omitempty"`
	NextKeyCursor  int                                `json:"next_key_cursor,omitempty"`
	Keys           []channelCostMonitorKeyObservation `json:"keys,omitempty"`
}

type channelCostMonitorKeyObservation struct {
	Index          int      `json:"index"`
	Group          string   `json:"group,omitempty"`
	Ratio          *float64 `json:"ratio,omitempty"`
	Reason         string   `json:"reason,omitempty"`
	PeakMultiplier *float64 `json:"peak_multiplier,omitempty"`
	PeakWindow     string   `json:"peak_window,omitempty"`
}

func (c *channelCostMonitorCollector) collect(ctx context.Context, monitor *model.ChannelCostMonitor, channel *model.Channel) channelCostMonitorCollection {
	if channel.Type == constant.ChannelTypeSub2API && monitor.Platform != model.ChannelCostMonitorPlatformSub2API {
		return channelCostMonitorCollection{reason: "platform_mismatch"}
	}
	if channel.Type != constant.ChannelTypeSub2API && monitor.Platform == model.ChannelCostMonitorPlatformSub2API {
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

type channelCostMonitorIndexedKey struct {
	index int
	key   string
}

func channelCostMonitorEnabledKeys(channel *model.Channel) []channelCostMonitorIndexedKey {
	keys := channel.GetKeys()
	enabled := make([]channelCostMonitorIndexedKey, 0, len(keys))
	for index, key := range keys {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		if status, ok := channel.ChannelInfo.MultiKeyStatusList[index]; ok && status != common.ChannelStatusEnabled {
			continue
		}
		enabled = append(enabled, channelCostMonitorIndexedKey{index: index, key: key})
	}
	return enabled
}

func channelCostMonitorKeyWindow(keys []channelCostMonitorIndexedKey, cursor int) ([]channelCostMonitorIndexedKey, int) {
	if len(keys) == 0 {
		return nil, 0
	}
	cursor %= len(keys)
	selected := make([]channelCostMonitorIndexedKey, 0, min(priceMonitorOfficialMaxKeys, len(keys)))
	for offset := 0; offset < len(keys) && len(selected) < priceMonitorOfficialMaxKeys; offset++ {
		selected = append(selected, keys[(cursor+offset)%len(keys)])
	}
	return selected, (cursor + len(selected)) % len(keys)
}

func (c *channelCostMonitorCollector) collectNewAPI(ctx context.Context, monitor *model.ChannelCostMonitor, channel *model.Channel) channelCostMonitorCollection {
	keys := channelCostMonitorEnabledKeys(channel)
	if len(keys) == 0 {
		return channelCostMonitorCollection{reason: priceMonitorRatioReasonNoSource}
	}
	previous := channelCostMonitorObservation{}
	if monitor.BaselineFingerprint == priceMonitorRatioSourceFingerprint(channel) && monitor.Observation != "" {
		_ = common.UnmarshalJsonStr(monitor.Observation, &previous)
	}
	known := make(map[int]channelCostMonitorKeyObservation, len(previous.Keys))
	for _, key := range previous.Keys {
		known[key.Index] = key
	}
	selected, nextCursor := channelCostMonitorKeyWindow(keys, previous.NextKeyCursor)
	failure := ""
	groupSet := make(map[string]struct{})
	for _, key := range selected {
		observed := c.official.fetchKeys(ctx, channel, []string{key.key})
		if !observed.ok {
			reason := observed.reason
			if reason == priceMonitorRatioReasonNotSupported {
				reason = "platform_mismatch"
			}
			known[key.index] = channelCostMonitorKeyObservation{Index: key.index, Reason: reason}
			if reason == priceMonitorRatioReasonKeyNotInAccount {
				failure = reason
				continue
			}
			failure = reason
			break
		}
		known[key.index] = channelCostMonitorKeyObservation{Index: key.index, Group: observed.group, Ratio: floatPointer(observed.ratio)}
	}

	detail := channelCostMonitorObservation{Platform: monitor.Platform, NextKeyCursor: nextCursor}
	best := -1.0
	for _, key := range keys {
		observed, ok := known[key.index]
		if !ok {
			continue
		}
		detail.Keys = append(detail.Keys, observed)
		if observed.Group != "" {
			groupSet[observed.Group] = struct{}{}
		}
		if observed.Ratio != nil && *observed.Ratio > best {
			best = *observed.Ratio
			detail.Ratio = best
		}
	}
	for group := range groupSet {
		detail.Groups = append(detail.Groups, group)
	}
	sort.Strings(detail.Groups)
	encoded, err := common.Marshal(detail)
	if err != nil {
		return channelCostMonitorCollection{reason: "unavailable"}
	}
	if failure != "" {
		return channelCostMonitorCollection{reason: failure, observation: string(encoded)}
	}
	if best < 0 {
		return channelCostMonitorCollection{reason: priceMonitorRatioReasonNoSource, observation: string(encoded)}
	}
	return channelCostMonitorCollection{ratio: best, observation: string(encoded)}
}

func (c *channelCostMonitorCollector) collectSub2API(ctx context.Context, monitor *model.ChannelCostMonitor, channel *model.Channel) channelCostMonitorCollection {
	keys := channelCostMonitorEnabledKeys(channel)
	if len(keys) == 0 {
		return channelCostMonitorCollection{reason: priceMonitorRatioReasonNoSource}
	}
	baseURL := strings.TrimRight(strings.TrimSpace(channel.GetBaseURL()), "/")
	if !strings.HasPrefix(baseURL, "http") {
		return channelCostMonitorCollection{reason: "platform_mismatch"}
	}
	client, err := priceMonitorUpstreamHTTPClient(channel.GetSetting().Proxy)
	if err != nil {
		return channelCostMonitorCollection{reason: priceMonitorRatioReasonUnavailable}
	}

	previous := channelCostMonitorObservation{}
	if monitor.BaselineFingerprint == priceMonitorRatioSourceFingerprint(channel) && monitor.Observation != "" {
		_ = common.UnmarshalJsonStr(monitor.Observation, &previous)
	}
	known := make(map[int]channelCostMonitorKeyObservation, len(previous.Keys))
	for _, key := range previous.Keys {
		known[key.Index] = key
	}
	selected, nextCursor := channelCostMonitorKeyWindow(keys, previous.NextKeyCursor)
	host := priceMonitorRatioHost(channel)
	failure := ""
	for _, key := range selected {
		callCtx, cancel := context.WithTimeout(ctx, c.timeout)
		billing, answered, err := c.sub2api.fetchKeyBilling(callCtx, client, host, baseURL, key.key, priceMonitorSub2APIMaxRejectedPerHost)
		cancel()
		if !answered {
			failure = priceMonitorRatioReasonWaiting
			break
		}
		if err != nil {
			reason := sub2apiBillingErrorReason(err)
			if reason == priceMonitorRatioReasonSub2APIUnsupported {
				reason = "platform_mismatch"
			}
			known[key.index] = channelCostMonitorKeyObservation{Index: key.index, Reason: reason}
			if reason == priceMonitorRatioReasonRejected || reason == priceMonitorRatioReasonSub2APINoGroup {
				failure = reason
				continue
			}
			failure = reason
			break
		}
		ratio := billing.ResolvedRateMultiplier
		if math.IsNaN(ratio) || math.IsInf(ratio, 0) || ratio < 0 {
			failure = "ratio_invalid"
			break
		}
		_, peak, window := sub2apiWorstCaseRatio(billing)
		known[key.index] = channelCostMonitorKeyObservation{Index: key.index, Ratio: floatPointer(ratio), PeakMultiplier: peak, PeakWindow: window}
	}

	detail := channelCostMonitorObservation{Platform: monitor.Platform, NextKeyCursor: nextCursor}
	best := -1.0
	for _, key := range keys {
		observed, ok := known[key.index]
		if !ok {
			continue
		}
		detail.Keys = append(detail.Keys, observed)
		if observed.Ratio != nil && *observed.Ratio > best {
			best = *observed.Ratio
			detail.Ratio = best
			detail.PeakMultiplier = observed.PeakMultiplier
			detail.PeakWindow = observed.PeakWindow
		}
	}
	encoded, marshalErr := common.Marshal(detail)
	if marshalErr != nil {
		return channelCostMonitorCollection{reason: "unavailable"}
	}
	if failure != "" {
		return channelCostMonitorCollection{reason: failure, observation: string(encoded)}
	}
	if best < 0 {
		return channelCostMonitorCollection{reason: priceMonitorRatioReasonNoSource, observation: string(encoded)}
	}
	return channelCostMonitorCollection{ratio: best, observation: string(encoded)}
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
		return channelCostMonitorOutcome{state: state, err: ignoreChannelCostMonitorConflict(err), failCount: monitor.FailCount + 1}
	}
	ratio := collection.ratio
	if math.IsNaN(ratio) || math.IsInf(ratio, 0) || ratio < 0 {
		err := model.RecordChannelCostMonitorObservation(monitor, model.ChannelCostMonitorObservationUpdate{
			State:     model.ChannelCostMonitorStateError,
			LastError: "ratio_invalid",
			Now:       now,
		})
		return channelCostMonitorOutcome{state: model.ChannelCostMonitorStateError, err: ignoreChannelCostMonitorConflict(err)}
	}
	fingerprint := priceMonitorRatioSourceFingerprint(channel)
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
			return channelCostMonitorOutcome{state: model.ChannelCostMonitorStateUpdated, err: ignoreChannelCostMonitorConflict(err), updated: err == nil, ratio: ratio}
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
		return channelCostMonitorOutcome{state: state, err: ignoreChannelCostMonitorConflict(err), ratio: ratio}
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
		return channelCostMonitorOutcome{state: state, err: ignoreChannelCostMonitorConflict(err), ratio: ratio}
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
			return channelCostMonitorOutcome{state: model.ChannelCostMonitorStateConfirm, err: ignoreChannelCostMonitorConflict(err), ratio: ratio}
		}
		if math.Abs(delta) <= threshold+1e-9 {
			if monitor.CostLocked {
				err := model.RecordChannelCostMonitorObservation(monitor, model.ChannelCostMonitorObservationUpdate{
					State:       model.ChannelCostMonitorStateLocked,
					Observation: collection.observation,
					Ratio:       &ratio,
					Now:         now,
				})
				return channelCostMonitorOutcome{state: model.ChannelCostMonitorStateLocked, err: ignoreChannelCostMonitorConflict(err), ratio: ratio}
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
			return channelCostMonitorOutcome{state: model.ChannelCostMonitorStateUpdated, err: ignoreChannelCostMonitorConflict(err), updated: err == nil, ratio: ratio}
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
			return channelCostMonitorOutcome{state: model.ChannelCostMonitorStateError, err: err, ratio: ratio}
		}
		if !changed {
			return channelCostMonitorOutcome{state: model.ChannelCostMonitorStateOK, ratio: ratio}
		}
		err = model.RecordChannelCostMonitorObservation(monitor, model.ChannelCostMonitorObservationUpdate{
			State:       model.ChannelCostMonitorStateTripped,
			LastError:   "ratio_increased",
			Observation: collection.observation,
			Ratio:       &ratio,
			Tripped:     true,
			Now:         now,
		})
		return channelCostMonitorOutcome{state: model.ChannelCostMonitorStateTripped, err: ignoreChannelCostMonitorConflict(err), tripped: true, ratio: ratio}
	}
	return channelCostMonitorOutcome{state: model.ChannelCostMonitorStateOK, ratio: ratio}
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
