package controller

import (
	"context"
	"math"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
)

// 统一的上游倍率采集层：价格巡检与渠道成本监控共用同一套密钥筛选、地址规范化、
// 主机分组、数值校验、多密钥轮转与部分失败容错逻辑。
// 设计见 docs/design/upstream-ratio-collection-unification.md。

const (
	priceMonitorRatioReasonChallenge = "challenge"
	priceMonitorLogMaxKeyAttempts    = 3
)

type indexedChannelKey struct {
	index int
	key   string
}

type upstreamKeyRatioObservation struct {
	Index          int      `json:"index"`
	Group          string   `json:"group,omitempty"`
	Ratio          *float64 `json:"ratio,omitempty"`
	WorstCaseRatio *float64 `json:"worst_case_ratio,omitempty"`
	Reason         string   `json:"reason,omitempty"`
	PeakMultiplier *float64 `json:"peak_multiplier,omitempty"`
	PeakWindow     string   `json:"peak_window,omitempty"`
}

type upstreamRatioRotationState struct {
	NextKeyCursor int                           `json:"next_key_cursor,omitempty"`
	Keys          []upstreamKeyRatioObservation `json:"keys,omitempty"`
}

// enabledChannelKeys 返回渠道里未被禁用的密钥及原始下标（去空白、去空串）。
// 仅多密钥渠道检查 MultiKeyStatusList，避免单密钥渠道残留历史禁用状态时被误跳过。
func enabledChannelKeys(channel *model.Channel) []indexedChannelKey {
	if channel == nil {
		return nil
	}
	statuses := channel.ChannelInfo.MultiKeyStatusList
	rawKeys := channel.GetKeys()
	keys := make([]indexedChannelKey, 0, len(rawKeys))
	for index, key := range rawKeys {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		if channel.ChannelInfo.IsMultiKey {
			if status, recorded := statuses[index]; recorded && status != common.ChannelStatusEnabled {
				continue
			}
		}
		keys = append(keys, indexedChannelKey{index: index, key: key})
	}
	return keys
}

func isValidUpstreamRatio(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0) && value >= 0
}

// normalizeUpstreamAPIBaseURL 规范化上游接口根地址：去空白、去末尾斜杠与末尾 /v1，
// 避免配置了 https://host/v1 的渠道拼出 /v1/api/token/ 或 /v1/v1/sub2api/billing。
func normalizeUpstreamAPIBaseURL(raw string) string {
	base := strings.TrimRight(strings.TrimSpace(raw), "/")
	if strings.HasSuffix(base, "/v1") {
		base = strings.TrimRight(strings.TrimSuffix(base, "/v1"), "/")
	}
	return base
}

func upstreamRatioBaseURL(channel *model.Channel, useAccountURL bool) string {
	if channel == nil {
		return ""
	}
	raw := ""
	if useAccountURL {
		raw = strings.TrimSpace(channel.GetSetting().AccountBalanceURL)
	}
	if raw == "" {
		raw = channel.GetBaseURL()
	}
	return normalizeUpstreamAPIBaseURL(raw)
}

func upstreamCollectionHost(channel *model.Channel, preferAccountURL bool) string {
	baseURL := upstreamRatioBaseURL(channel, preferAccountURL)
	parsed, err := url.Parse(baseURL)
	if err != nil || parsed.Host == "" {
		return baseURL
	}
	return strings.ToLower(parsed.Host)
}

func upstreamRatioKeyWindow(keys []indexedChannelKey, cursor int) ([]indexedChannelKey, int) {
	if len(keys) == 0 {
		return nil, 0
	}
	if cursor < 0 {
		cursor = 0
	}
	cursor %= len(keys)
	selected := make([]indexedChannelKey, 0, min(priceMonitorOfficialMaxKeys, len(keys)))
	for offset := 0; offset < len(keys) && len(selected) < priceMonitorOfficialMaxKeys; offset++ {
		selected = append(selected, keys[(cursor+offset)%len(keys)])
	}
	return selected, (cursor + len(selected)) % len(keys)
}

// sub2apiRatioBreakdown 拆分 sub2api 的基础倍率与高峰最坏倍率，并校验有限非负。
func sub2apiRatioBreakdown(billing sub2apiKeyBilling) (base, worstCase float64, peak *float64, window string, valid bool) {
	if !isValidUpstreamRatio(billing.ResolvedRateMultiplier) {
		return 0, 0, nil, "", false
	}
	base = billing.ResolvedRateMultiplier
	worstCase = base
	if !billing.PeakRateEnabled || billing.PeakRateMultiplier == nil {
		return base, worstCase, nil, "", true
	}
	p := *billing.PeakRateMultiplier
	if !isValidUpstreamRatio(p) {
		return 0, 0, nil, "", false
	}
	if p > 1 {
		worstCase = base * p
		if !isValidUpstreamRatio(worstCase) {
			return 0, 0, nil, "", false
		}
	}
	if billing.PeakStart != "" && billing.PeakEnd != "" {
		window = billing.PeakStart + "-" + billing.PeakEnd
	}
	window = strings.TrimSpace(window + " " + billing.Timezone)
	return base, worstCase, floatPointer(p), window, true
}

type upstreamRatioCollector struct {
	official *priceMonitorOfficialResolver
	sub2api  *priceMonitorSub2APIRun
	timeout  time.Duration
}

func newUpstreamRatioCollector(timeout time.Duration, sub2apiRun *priceMonitorSub2APIRun) *upstreamRatioCollector {
	if sub2apiRun == nil {
		sub2apiRun = newPriceMonitorSub2APIRun()
	}
	return &upstreamRatioCollector{
		official: &priceMonitorOfficialResolver{timeout: timeout, accounts: map[string]*priceMonitorAccount{}},
		sub2api:  sub2apiRun,
		timeout:  timeout,
	}
}

func (c *upstreamRatioCollector) collectNewAPI(ctx context.Context, channel *model.Channel, previous upstreamRatioRotationState) priceMonitorRatioObservation {
	keys := enabledChannelKeys(channel)
	if len(keys) == 0 {
		return priceMonitorRatioObservation{reason: priceMonitorRatioReasonNoSource}
	}
	baseURL := upstreamRatioBaseURL(channel, true)
	if !strings.HasPrefix(baseURL, "http") {
		return priceMonitorRatioObservation{reason: priceMonitorRatioReasonNotSupported}
	}
	account := c.official.account(channel, baseURL)
	account.mu.Lock()
	defer account.mu.Unlock()
	if !account.loaded {
		c.official.load(ctx, account, channel, baseURL)
	}
	if account.reason != "" {
		return priceMonitorRatioObservation{reason: account.reason}
	}

	known := make(map[int]upstreamKeyRatioObservation, len(previous.Keys))
	for _, item := range previous.Keys {
		known[item.Index] = item
	}

	start := 0
	if previous.NextKeyCursor > 0 {
		start = previous.NextKeyCursor % len(keys)
	}
	nextCursor := start
	searchBudget := priceMonitorOfficialMaxKeys
	keyFailure := ""

	for offset := 0; offset < len(keys); offset++ {
		pos := (start + offset) % len(keys)
		key := keys[pos]
		trimmedKey := strings.TrimPrefix(key.key, "sk-")
		group, reason, needsSearch := c.official.lookupKeyGroupCached(account, trimmedKey)
		if needsSearch {
			if searchBudget <= 0 {
				continue
			}
			searchBudget--
			nextCursor = (pos + 1) % len(keys)
			group, reason = c.official.searchKeyGroup(ctx, account, channel, baseURL, trimmedKey)
		}
		if reason == priceMonitorRatioReasonKeyNotInAccount {
			known[key.index] = upstreamKeyRatioObservation{Index: key.index, Reason: reason}
			if keyFailure == "" {
				keyFailure = reason
			}
			continue
		}
		if reason != "" {
			known[key.index] = upstreamKeyRatioObservation{Index: key.index, Reason: reason}
			return buildNewAPIFailureObservation(keys, known, nextCursor, reason)
		}
		if group == "" {
			selfGroup, selfReason := c.official.resolveSelfGroup(ctx, account, channel, baseURL)
			if selfReason != "" {
				known[key.index] = upstreamKeyRatioObservation{Index: key.index, Reason: selfReason}
				return buildNewAPIFailureObservation(keys, known, nextCursor, selfReason)
			}
			group = selfGroup
		}
		if group == "" {
			known[key.index] = upstreamKeyRatioObservation{Index: key.index, Reason: priceMonitorRatioReasonGroupMissing}
			return buildNewAPIFailureObservation(keys, known, nextCursor, priceMonitorRatioReasonGroupMissing)
		}
		if group == "auto" {
			known[key.index] = upstreamKeyRatioObservation{Index: key.index, Group: group, Reason: priceMonitorRatioReasonAutoGroup}
			return buildNewAPIFailureObservation(keys, known, nextCursor, priceMonitorRatioReasonAutoGroup)
		}
		ratio, exists := account.ratios[group]
		if !exists || !isValidUpstreamRatio(ratio) {
			known[key.index] = upstreamKeyRatioObservation{Index: key.index, Group: group, Reason: priceMonitorRatioReasonGroupMissing}
			return buildNewAPIFailureObservation(keys, known, nextCursor, priceMonitorRatioReasonGroupMissing)
		}
		known[key.index] = upstreamKeyRatioObservation{
			Index:          key.index,
			Group:          group,
			Ratio:          floatPointer(ratio),
			WorstCaseRatio: floatPointer(ratio),
		}
	}

	return aggregateNewAPIObservation(keys, known, nextCursor, keyFailure)
}

func buildNewAPIFailureObservation(keys []indexedChannelKey, known map[int]upstreamKeyRatioObservation, nextCursor int, reason string) priceMonitorRatioObservation {
	detailKeys, groups, _, _ := collectKnownKeySummary(keys, known)
	return priceMonitorRatioObservation{
		reason:        reason,
		groups:        groups,
		keys:          detailKeys,
		nextKeyCursor: nextCursor,
	}
}

func aggregateNewAPIObservation(keys []indexedChannelKey, known map[int]upstreamKeyRatioObservation, nextCursor int, keyFailure string) priceMonitorRatioObservation {
	detailKeys, groups, bestRatio, bestGroup := collectKnownKeySummary(keys, known)
	if bestRatio < 0 {
		reason := keyFailure
		if reason == "" {
			reason = priceMonitorRatioReasonKeyNotInAccount
		}
		return priceMonitorRatioObservation{
			reason:        reason,
			keys:          detailKeys,
			nextKeyCursor: nextCursor,
		}
	}
	obs := priceMonitorRatioObservation{
		ok:             true,
		group:          bestGroup,
		ratio:          bestRatio,
		worstCaseRatio: floatPointer(bestRatio),
		source:         priceMonitorRatioSourceOfficial,
		kind:           priceMonitorUpstreamKindNewAPI,
		keys:           detailKeys,
		nextKeyCursor:  nextCursor,
	}
	if len(groups) > 1 {
		obs.groups = groups
	}
	return obs
}

func collectKnownKeySummary(keys []indexedChannelKey, known map[int]upstreamKeyRatioObservation) (detailKeys []upstreamKeyRatioObservation, groups []string, bestRatio float64, bestGroup string) {
	bestRatio = -1
	groupSet := make(map[string]struct{})
	for _, key := range keys {
		observed, ok := known[key.index]
		if !ok {
			continue
		}
		detailKeys = append(detailKeys, observed)
		if observed.Group != "" && observed.Ratio != nil {
			groupSet[observed.Group] = struct{}{}
		}
		if observed.Ratio != nil && isValidUpstreamRatio(*observed.Ratio) && *observed.Ratio > bestRatio {
			bestRatio = *observed.Ratio
			bestGroup = observed.Group
		}
	}
	if len(groupSet) > 0 {
		groups = make([]string, 0, len(groupSet))
		for group := range groupSet {
			groups = append(groups, group)
		}
		sort.Strings(groups)
	}
	return detailKeys, groups, bestRatio, bestGroup
}

func (c *upstreamRatioCollector) collectSub2API(ctx context.Context, channel *model.Channel, previous upstreamRatioRotationState, rejectLimit int) priceMonitorRatioObservation {
	keys := enabledChannelKeys(channel)
	if len(keys) == 0 {
		return priceMonitorRatioObservation{reason: priceMonitorRatioReasonNoSource}
	}
	baseURL := upstreamRatioBaseURL(channel, false)
	if !strings.HasPrefix(baseURL, "http") {
		return priceMonitorRatioObservation{reason: priceMonitorRatioReasonSub2APIUnsupported}
	}
	host := upstreamCollectionHost(channel, false)
	client, err := priceMonitorUpstreamHTTPClient(channel.GetSetting().Proxy)
	if err != nil {
		return priceMonitorRatioObservation{reason: priceMonitorRatioReasonUnavailable}
	}

	known := make(map[int]upstreamKeyRatioObservation, len(previous.Keys))
	for _, item := range previous.Keys {
		known[item.Index] = item
	}
	selected, nextCursor := upstreamRatioKeyWindow(keys, previous.NextKeyCursor)
	keyFailure := ""
	keyFailureKind := ""
	answeredAny := false
	stoppedByLimit := false

	for idx, key := range selected {
		callCtx, cancel := context.WithTimeout(ctx, c.timeout)
		billing, answered, err := c.sub2api.fetchKeyBilling(callCtx, client, host, baseURL, key.key, rejectLimit)
		cancel()
		if !answered {
			stoppedByLimit = true
			// 未被问到的密钥不推进游标，下轮从它继续。
			if idx < len(selected) {
				for pos, enabled := range keys {
					if enabled.index == key.index {
						nextCursor = pos
						break
					}
				}
			}
			break
		}
		answeredAny = true
		if err != nil {
			reason := sub2apiBillingErrorReason(err)
			kind := ""
			if sub2apiBillingRecognised(err) {
				kind = priceMonitorUpstreamKindSub2API
			}
			known[key.index] = upstreamKeyRatioObservation{Index: key.index, Reason: reason}
			if reason == priceMonitorRatioReasonRejected || reason == priceMonitorRatioReasonSub2APINoGroup {
				if keyFailure == "" || (keyFailureKind == "" && kind != "") {
					keyFailure = reason
					keyFailureKind = kind
				}
				continue
			}
			detailKeys := filterKnownKeys(keys, known)
			return priceMonitorRatioObservation{
				reason:        reason,
				kind:          kind,
				keys:          detailKeys,
				nextKeyCursor: nextCursor,
			}
		}
		base, worstCase, peak, window, valid := sub2apiRatioBreakdown(billing)
		if !valid {
			detailKeys := filterKnownKeys(keys, known)
			return priceMonitorRatioObservation{
				reason:        priceMonitorRatioReasonUnavailable,
				kind:          priceMonitorUpstreamKindSub2API,
				keys:          detailKeys,
				nextKeyCursor: nextCursor,
			}
		}
		known[key.index] = upstreamKeyRatioObservation{
			Index:          key.index,
			Ratio:          floatPointer(base),
			WorstCaseRatio: floatPointer(worstCase),
			PeakMultiplier: peak,
			PeakWindow:     window,
		}
	}

	detailKeys := filterKnownKeys(keys, known)
	bestBase := -1.0
	bestWorst := -1.0
	var bestPeak *float64
	bestWindow := ""
	for _, observed := range detailKeys {
		if observed.Ratio == nil || !isValidUpstreamRatio(*observed.Ratio) {
			continue
		}
		base := *observed.Ratio
		worst := base
		if observed.WorstCaseRatio != nil && isValidUpstreamRatio(*observed.WorstCaseRatio) {
			worst = *observed.WorstCaseRatio
		} else if observed.PeakMultiplier != nil && isValidUpstreamRatio(*observed.PeakMultiplier) && *observed.PeakMultiplier > 1 {
			worst = base * *observed.PeakMultiplier
		}
		if base > bestBase {
			bestBase = base
		}
		if worst > bestWorst || (worst == bestWorst && bestPeak == nil && observed.PeakMultiplier != nil) {
			bestWorst = worst
			bestPeak = observed.PeakMultiplier
			bestWindow = observed.PeakWindow
		}
	}

	if stoppedByLimit && !answeredAny {
		return priceMonitorRatioObservation{
			reason:        priceMonitorRatioReasonWaiting,
			keys:          detailKeys,
			nextKeyCursor: nextCursor,
		}
	}
	if bestBase >= 0 {
		return priceMonitorRatioObservation{
			ok:             true,
			ratio:          bestBase,
			worstCaseRatio: floatPointer(bestWorst),
			source:         priceMonitorRatioSourceSub2API,
			kind:           priceMonitorUpstreamKindSub2API,
			peakMultiplier: bestPeak,
			peakWindow:     bestWindow,
			keys:           detailKeys,
			nextKeyCursor:  nextCursor,
		}
	}
	if stoppedByLimit {
		return priceMonitorRatioObservation{
			reason:        priceMonitorRatioReasonWaiting,
			keys:          detailKeys,
			nextKeyCursor: nextCursor,
		}
	}
	reason := keyFailure
	if reason == "" {
		reason = priceMonitorRatioReasonNoSource
	}
	return priceMonitorRatioObservation{
		reason:        reason,
		kind:          keyFailureKind,
		keys:          detailKeys,
		nextKeyCursor: nextCursor,
	}
}

func filterKnownKeys(keys []indexedChannelKey, known map[int]upstreamKeyRatioObservation) []upstreamKeyRatioObservation {
	result := make([]upstreamKeyRatioObservation, 0, len(keys))
	for _, key := range keys {
		if observed, ok := known[key.index]; ok {
			result = append(result, observed)
		}
	}
	return result
}

func (c *upstreamRatioCollector) collectLog(ctx context.Context, channel *model.Channel, maxAttempts int) (priceMonitorRatioObservation, int) {
	keys := enabledChannelKeys(channel)
	if len(keys) == 0 {
		return priceMonitorRatioObservation{reason: priceMonitorRatioReasonNoSource}, 0
	}
	if maxAttempts <= 0 {
		maxAttempts = 1
	}
	limit := min(maxAttempts, priceMonitorLogMaxKeyAttempts, len(keys))
	proxy := channel.GetSetting().Proxy
	lastReason := priceMonitorRatioReasonNoConsumeLog
	attempts := 0
	for i := 0; i < limit; i++ {
		if ctx.Err() != nil {
			return priceMonitorRatioObservation{reason: priceMonitorRatioReasonUnavailable}, attempts
		}
		callCtx, cancel := context.WithTimeout(ctx, c.timeout)
		result, err := service.QueryUpstreamLogs(callCtx, channel.GetBaseURL(),
			service.UpstreamLogCredential{Token: keys[i].key, Proxy: proxy},
			service.UpstreamLogFilters{Type: model.LogTypeConsume}, 1, 50)
		cancel()
		attempts++
		if err != nil {
			reason := priceMonitorLogErrorReason(err)
			if reason == priceMonitorRatioReasonRejected {
				lastReason = reason
				continue
			}
			return priceMonitorRatioObservation{reason: reason}, attempts
		}
		if obs, ok := extractLogRatioObservation(result.Items); ok {
			return obs, attempts
		}
		lastReason = priceMonitorRatioReasonNoConsumeLog
	}
	return priceMonitorRatioObservation{reason: lastReason}, attempts
}

func extractLogRatioObservation(items []service.UpstreamLogItem) (priceMonitorRatioObservation, bool) {
	var newest *service.UpstreamLogItem
	var newestRatio float64
	for i := range items {
		item := &items[i]
		ratio, ok := priceMonitorLogItemRatio(item.Other)
		if !ok {
			continue
		}
		if newest == nil || item.CreatedAt > newest.CreatedAt {
			newest, newestRatio = item, ratio
		}
	}
	if newest == nil {
		return priceMonitorRatioObservation{}, false
	}
	group := strings.TrimSpace(newest.Group)
	if group == "" {
		if value, ok := newest.Other["group"].(string); ok {
			group = strings.TrimSpace(value)
		}
	}
	return priceMonitorRatioObservation{
		ok:             true,
		source:         priceMonitorRatioSourceLog,
		kind:           priceMonitorUpstreamKindNewAPI,
		group:          group,
		ratio:          newestRatio,
		worstCaseRatio: floatPointer(newestRatio),
	}, true
}

// projectCostMonitorToPriceMonitorCost 把渠道成本监控表里最近一次有效观测投影成
// 价格巡检的渠道成本核对记录，供价格巡检复用新鲜结果并避免重复请求上游。
func projectCostMonitorToPriceMonitorCost(channel *model.Channel, sourceKey string, monitor *model.ChannelCostMonitor, fingerprint string) (PriceMonitorChannelCost, bool) {
	if channel == nil || monitor == nil || !monitor.Enabled || monitor.LastSuccessAt <= 0 {
		return PriceMonitorChannelCost{}, false
	}
	if fingerprint == "" || monitor.BaselineFingerprint != fingerprint || !isValidUpstreamRatio(monitor.LastRatio) {
		return PriceMonitorChannelCost{}, false
	}
	var detail channelCostMonitorObservation
	if strings.TrimSpace(monitor.Observation) != "" {
		_ = common.UnmarshalJsonStr(monitor.Observation, &detail)
	}
	baseRatio := monitor.LastRatio
	worstCase := baseRatio
	if detail.WorstCaseRatio != nil && isValidUpstreamRatio(*detail.WorstCaseRatio) && *detail.WorstCaseRatio > worstCase {
		worstCase = *detail.WorstCaseRatio
	} else if detail.PeakMultiplier != nil && isValidUpstreamRatio(*detail.PeakMultiplier) && *detail.PeakMultiplier > 1 {
		candidate := baseRatio * *detail.PeakMultiplier
		if isValidUpstreamRatio(candidate) && candidate > worstCase {
			worstCase = candidate
		}
	}
	var peakMultiplier *float64
	if detail.PeakMultiplier != nil && isValidUpstreamRatio(*detail.PeakMultiplier) {
		peakMultiplier = floatPointer(*detail.PeakMultiplier)
	}
	group := detail.Group
	if group == "" {
		best := -1.0
		for _, k := range detail.Keys {
			if k.Ratio != nil && isValidUpstreamRatio(*k.Ratio) && *k.Ratio > best && k.Group != "" {
				best = *k.Ratio
				group = k.Group
			}
		}
		if group == "" && len(detail.Groups) > 0 {
			group = detail.Groups[0]
		}
	}
	var groups []string
	if len(detail.Groups) > 1 {
		groups = append([]string(nil), detail.Groups...)
	}
	source := priceMonitorRatioSourceOfficial
	kind := priceMonitorUpstreamKindNewAPI
	if monitor.Platform == model.ChannelCostMonitorPlatformSub2API {
		source = priceMonitorRatioSourceSub2API
		kind = priceMonitorUpstreamKindSub2API
	}
	attemptedAt := monitor.LastSuccessAt
	if monitor.LastCheckedAt > attemptedAt {
		attemptedAt = monitor.LastCheckedAt
	}
	cost := PriceMonitorChannelCost{
		ChannelId:         channel.Id,
		SourceKey:         sourceKey,
		ChannelName:       channel.Name,
		UpstreamGroup:     group,
		UpstreamGroups:    groups,
		UpstreamRatio:     floatPointer(baseRatio),
		RatioSource:       source,
		ObservedAt:        monitor.LastSuccessAt,
		AttemptedAt:       attemptedAt,
		UpstreamKind:      kind,
		SourceFingerprint: fingerprint,
		PeakMultiplier:    peakMultiplier,
		PeakWindow:        detail.PeakWindow,
		NextKeyCursor:     detail.NextKeyCursor,
		KeyObservations:   detail.Keys,
	}
	if !nearlyEqual(worstCase, baseRatio) {
		cost.EffectiveUpstreamRatio = floatPointer(worstCase)
	}
	return cost, true
}
