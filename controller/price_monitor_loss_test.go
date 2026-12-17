package controller

import (
	"testing"

	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/stretchr/testify/require"
)

func priceMonitorLossHeaders() []PriceMonitorSourceHeader {
	return []PriceMonitorSourceHeader{
		{Key: priceMonitorPlatformKey, Type: priceMonitorPlatformKey},
		{Key: "official", Type: priceSourceOfficial},
		{Key: "models-dev", Type: priceSourceModelsDev},
		{Key: "channel-a", Type: priceSourceChannel},
		{Key: "channel-b", Type: priceSourceChannel},
	}
}

func priceMonitorLossContexts(sellFactor, configured float64) map[string]priceMonitorLossContext {
	return map[string]priceMonitorLossContext{
		"channel-a": {ChannelId: 1, SellFactor: sellFactor, Configured: configured, Valid: true},
		"channel-b": {ChannelId: 2, SellFactor: sellFactor, Configured: configured, Valid: true},
	}
}

func TestPriceMonitorMeasuredFactorPerToken(t *testing.T) {
	platform := PriceMonitorPriceCell{
		Mode:   priceMonitorModeToken,
		Input:  floatPointer(10),
		Output: floatPointer(20),
		Lanes:  []PriceMonitorPriceLane{{Key: priceMonitorLaneCacheRead, Price: floatPointer(5)}},
	}
	tests := []struct {
		name     string
		source   PriceMonitorPriceCell
		expected float64
		ok       bool
	}{
		{"input drives the max", PriceMonitorPriceCell{Mode: priceMonitorModeToken, Input: floatPointer(13), Output: floatPointer(20)}, 1.3, true},
		{"output drives the max", PriceMonitorPriceCell{Mode: priceMonitorModeToken, Input: floatPointer(10), Output: floatPointer(30)}, 1.5, true},
		{"lane drives the max", PriceMonitorPriceCell{Mode: priceMonitorModeToken, Input: floatPointer(10), Output: floatPointer(20), Lanes: []PriceMonitorPriceLane{{Key: priceMonitorLaneCacheRead, Price: floatPointer(10)}}}, 2, true},
		{"all equal", PriceMonitorPriceCell{Mode: priceMonitorModeToken, Input: floatPointer(10), Output: floatPointer(20)}, 1, true},
		{"cheaper", PriceMonitorPriceCell{Mode: priceMonitorModeToken, Input: floatPointer(5), Output: floatPointer(10)}, 0.5, true},
		{"source output missing skips that dimension", PriceMonitorPriceCell{Mode: priceMonitorModeToken, Input: floatPointer(11)}, 1.1, true},
		{"lane absent on platform is skipped", PriceMonitorPriceCell{Mode: priceMonitorModeToken, Input: floatPointer(10), Output: floatPointer(20), Lanes: []PriceMonitorPriceLane{{Key: priceMonitorLaneAudioInput, Price: floatPointer(999)}}}, 1, true},
		{"different billing mode is not comparable", PriceMonitorPriceCell{Mode: priceMonitorModeRequest, Price: floatPointer(9)}, 0, false},
		{"unavailable source is not comparable", PriceMonitorPriceCell{UnavailableReason: priceMonitorUnavailableMissing}, 0, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			factor, ok := priceMonitorMeasuredFactor(platform, test.source)
			require.Equal(t, test.ok, ok)
			if test.ok {
				require.InDelta(t, test.expected, factor, 1e-9)
			}
		})
	}

	_, ok := priceMonitorMeasuredFactor(PriceMonitorPriceCell{UnavailableReason: priceMonitorUnavailableSourceFailed}, PriceMonitorPriceCell{Mode: priceMonitorModeToken, Input: floatPointer(1)})
	require.False(t, ok, "an unavailable platform cell is not comparable")

	_, ok = priceMonitorMeasuredFactor(
		PriceMonitorPriceCell{Mode: priceMonitorModeToken, Input: floatPointer(0), Output: floatPointer(0)},
		PriceMonitorPriceCell{Mode: priceMonitorModeToken, Input: floatPointer(5), Output: floatPointer(5)},
	)
	require.False(t, ok, "a platform value of 0 cannot be a divisor, so no dimension is comparable")
}

func TestPriceMonitorMeasuredFactorRequestAndTiered(t *testing.T) {
	requestPlatform := PriceMonitorPriceCell{Mode: priceMonitorModeRequest, Price: floatPointer(0.5)}
	factor, ok := priceMonitorMeasuredFactor(requestPlatform, PriceMonitorPriceCell{Mode: priceMonitorModeRequest, Price: floatPointer(0.75)})
	require.True(t, ok)
	require.InDelta(t, 1.5, factor, 1e-9)

	tieredPlatform := PriceMonitorPriceCell{
		Mode: priceMonitorModeExpression,
		Tiers: []PriceMonitorPriceTier{
			{Range: "low", ConditionVariable: "len", ConditionOperator: "<=", ConditionValue: floatPointer(200000), Input: 1, Output: 5},
			{Range: "high", ConditionVariable: "len", ConditionOperator: ">", ConditionValue: floatPointer(200000), Input: 2, Output: 10},
		},
	}
	tieredSource := PriceMonitorPriceCell{
		Mode: priceMonitorModeExpression,
		Tiers: []PriceMonitorPriceTier{
			{Range: "low", ConditionVariable: "len", ConditionOperator: "<=", ConditionValue: floatPointer(200000), Input: 1, Output: 5},
			{Range: "high", ConditionVariable: "len", ConditionOperator: ">", ConditionValue: floatPointer(200000), Input: 2, Output: 14},
		},
	}
	factor, ok = priceMonitorMeasuredFactor(tieredPlatform, tieredSource)
	require.True(t, ok)
	require.InDelta(t, 1.4, factor, 1e-9, "the most expensive tier dimension wins")

	_, ok = priceMonitorMeasuredFactor(tieredPlatform, PriceMonitorPriceCell{Mode: priceMonitorModeExpression, Dynamic: true, Tiers: tieredSource.Tiers})
	require.False(t, ok, "dynamic expressions are not comparable")

	_, ok = priceMonitorMeasuredFactor(tieredPlatform, PriceMonitorPriceCell{Mode: priceMonitorModeExpression, Tiers: tieredSource.Tiers[:1]})
	require.False(t, ok, "an incomplete tier partition without catch-all is not comparable")

	mismatched := []PriceMonitorPriceTier{
		{Range: "low", ConditionVariable: "len", ConditionOperator: "<=", ConditionValue: floatPointer(128000), Input: 9, Output: 9},
		{Range: "high", ConditionVariable: "len", ConditionOperator: ">", ConditionValue: floatPointer(128000), Input: 9, Output: 9},
	}
	factor, ok = priceMonitorMeasuredFactor(tieredPlatform, PriceMonitorPriceCell{Mode: priceMonitorModeExpression, Tiers: mismatched})
	require.True(t, ok, "complete len partitions with different thresholds are compared over union intervals")
	require.InDelta(t, 9.0, factor, 1e-9, "input 9 / 1 on [0, 128000] wins")

	nonLen := []PriceMonitorPriceTier{
		{Range: "low", ConditionVariable: "c", ConditionOperator: "<=", ConditionValue: floatPointer(1000), Input: 9, Output: 9},
		{Range: "high", ConditionVariable: "c", ConditionOperator: ">", ConditionValue: floatPointer(1000), Input: 9, Output: 9},
	}
	_, ok = priceMonitorMeasuredFactor(tieredPlatform, PriceMonitorPriceCell{Mode: priceMonitorModeExpression, Tiers: nonLen})
	require.False(t, ok, "non-len tier conditions remain incomparable")
}

func TestPriceMonitorLossKinds(t *testing.T) {
	tests := []struct {
		name       string
		measured   float64
		configured float64
		sellFactor float64
		expected   []string
	}{
		{"both below sell factor", 0.9, 0.9, 1.0, nil},
		{"only measured above", 1.2, 0.9, 1.0, []string{priceMonitorLossKindMeasured}},
		{"only configured above", 0.9, 1.2, 1.0, []string{priceMonitorLossKindConfigured}},
		{"both above", 1.2, 1.3, 1.0, []string{priceMonitorLossKindMeasured, priceMonitorLossKindConfigured}},
		{"group ratio below one exposes a measured loss", 0.85, 1.0, 0.7, []string{priceMonitorLossKindMeasured, priceMonitorLossKindConfigured}},
		{"measured equal to sell factor is not a loss", 1.0, 1.0, 1.0, nil},
		{"within tolerance is not a loss", 1.0 + 1e-12, 0.5, 1.0, nil},
		{"outside tolerance is a loss", 1.0 + 1e-6, 0.5, 1.0, []string{priceMonitorLossKindMeasured}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			require.Equal(t, test.expected, priceMonitorLossKinds(test.measured, test.configured, test.sellFactor))
		})
	}
}

func TestApplyPriceMonitorLossVerdicts(t *testing.T) {
	headers := priceMonitorLossHeaders()
	platform := PriceMonitorPriceCell{Mode: priceMonitorModeToken, Input: floatPointer(1), Output: floatPointer(2)}
	pricier := PriceMonitorPriceCell{Mode: priceMonitorModeToken, Input: floatPointer(0.85), Output: floatPointer(0.5), Different: true, InputDifferent: true, OutputDifferent: true}
	cheaper := PriceMonitorPriceCell{Mode: priceMonitorModeToken, Input: floatPointer(0.1), Output: floatPointer(0.2), Different: true, InputDifferent: true, OutputDifferent: true}

	items := []PriceMonitorMatrixItem{
		{Model: "loss", Prices: map[string]PriceMonitorPriceCell{
			priceMonitorPlatformKey: platform,
			"official":              pricier,
			"models-dev":            pricier,
			"channel-a":             pricier,
			"channel-b":             cheaper,
		}},
		{Model: "safe", Prices: map[string]PriceMonitorPriceCell{
			priceMonitorPlatformKey: platform,
			"channel-a":             cheaper,
		}},
	}
	// configured 0.5 低于售价系数，隔离出纯 measured 命中。
	applyPriceMonitorLossVerdicts(headers, items, priceMonitorLossContexts(0.7, 0.5))

	flagged := items[0].Prices["channel-a"]
	require.Equal(t, []string{priceMonitorLossKindMeasured}, flagged.LossKinds)
	require.InDelta(t, 0.7, *flagged.SellFactor, 1e-9)
	require.InDelta(t, 0.85, *flagged.MeasuredFactor, 1e-9)
	require.InDelta(t, 0.5, *flagged.ConfiguredFactor, 1e-9)

	require.Empty(t, items[0].Prices["channel-b"].LossKinds, "a cheaper channel is not a loss")
	require.Empty(t, items[0].Prices["official"].LossKinds, "official prices are not our procurement cost")
	require.Empty(t, items[0].Prices["models-dev"].LossKinds)
	require.Empty(t, items[0].Prices[priceMonitorPlatformKey].LossKinds)
	require.Empty(t, items[1].Prices["channel-a"].LossKinds)
}

func TestApplyPriceMonitorLossVerdictsConfiguredOnly(t *testing.T) {
	headers := priceMonitorLossHeaders()
	platform := PriceMonitorPriceCell{Mode: priceMonitorModeToken, Input: floatPointer(1)}
	source := PriceMonitorPriceCell{Mode: priceMonitorModeToken, Input: floatPointer(0.5), Different: true, InputDifferent: true}
	items := []PriceMonitorMatrixItem{{Model: "configured-only", Prices: map[string]PriceMonitorPriceCell{
		priceMonitorPlatformKey: platform,
		"channel-a":             source,
	}}}

	applyPriceMonitorLossVerdicts(headers, items, priceMonitorLossContexts(0.7, 1.2))

	cell := items[0].Prices["channel-a"]
	// 只有成本系数口径的亏损：改价不改变毛利率，前端不提供改价入口（入口只看 measured）。
	require.Equal(t, []string{priceMonitorLossKindConfigured}, cell.LossKinds)
}

func TestApplyPriceMonitorLossVerdictsSkipsSourcesWithoutContext(t *testing.T) {
	headers := priceMonitorLossHeaders()
	platform := PriceMonitorPriceCell{Mode: priceMonitorModeToken, Input: floatPointer(1)}
	pricier := PriceMonitorPriceCell{Mode: priceMonitorModeToken, Input: floatPointer(5), Different: true, InputDifferent: true}
	items := []PriceMonitorMatrixItem{{Model: "model", Prices: map[string]PriceMonitorPriceCell{
		priceMonitorPlatformKey: platform,
		"channel-a":             pricier,
		"channel-b":             pricier,
	}}}

	contexts := map[string]priceMonitorLossContext{
		"channel-a": {ChannelId: 1, SellFactor: 0, Configured: 1, Valid: true},
		"channel-b": {ChannelId: 2, SellFactor: 1, Configured: 1, Valid: false},
	}
	applyPriceMonitorLossVerdicts(headers, items, contexts)

	require.Empty(t, items[0].Prices["channel-a"].LossKinds, "a zero sell factor cannot be a divisor")
	require.Empty(t, items[0].Prices["channel-b"].LossKinds, "an invalid context is skipped")
}

func TestQueryPriceMonitorMatrixLossRisk(t *testing.T) {
	headers := priceMonitorLossHeaders()
	platform := PriceMonitorPriceCell{Mode: priceMonitorModeToken, Input: floatPointer(1), Output: floatPointer(2)}
	pricier := PriceMonitorPriceCell{Mode: priceMonitorModeToken, Input: floatPointer(0.85), Output: floatPointer(0.5), Different: true, InputDifferent: true, OutputDifferent: true}
	cheaper := PriceMonitorPriceCell{Mode: priceMonitorModeToken, Input: floatPointer(0.1), Output: floatPointer(0.2), Different: true, InputDifferent: true, OutputDifferent: true}

	items := []PriceMonitorMatrixItem{
		{Model: "channel-a-loses", Prices: map[string]PriceMonitorPriceCell{
			priceMonitorPlatformKey: platform,
			"official":              pricier,
			"channel-a":             pricier,
			"channel-b":             cheaper,
		}},
		{Model: "no-loss", Prices: map[string]PriceMonitorPriceCell{
			priceMonitorPlatformKey: platform,
			"channel-a":             cheaper,
		}},
	}
	applyPriceMonitorLossVerdicts(headers, items, priceMonitorLossContexts(0.7, 0.5))
	snapshot := PriceMonitorSnapshot{SourceHeaders: headers, MatrixItems: items}

	result := queryPriceMonitorMatrix(snapshot, priceMonitorQuery{Comparison: "loss_risk", Page: 1, PageSize: 20})
	require.Len(t, result.Items, 1)
	require.Equal(t, "channel-a-loses", result.Items[0].Model)
	require.Equal(t, "loss_risk", result.AppliedFilters.Comparison)
	require.Equal(t, []string{priceMonitorPlatformKey, "channel-a"}, priceMonitorHeaderKeys(result.SourceHeaders))
	require.Equal(t, []string{priceMonitorPlatformKey, "channel-a"}, priceMonitorSortedPriceKeys(result.Items[0]))

	require.Equal(t, 1, countPriceMonitorComparisonModels(headers, items).LossRisk)
}

func TestPriceMonitorLossRiskDoesNotDisturbAbovePlatform(t *testing.T) {
	headers := priceMonitorLossHeaders()
	platform := PriceMonitorPriceCell{Mode: priceMonitorModeToken, Input: floatPointer(1), Output: floatPointer(2)}
	// 比平台便宜但仍亏损（分组倍率 0.7）——above_platform 不该命中，loss_risk 该命中。
	cheaperButLosing := PriceMonitorPriceCell{Mode: priceMonitorModeToken, Input: floatPointer(0.85), Output: floatPointer(2), Different: true, InputDifferent: true}
	// 比平台贵但仍有利润（分组倍率 1.0 时 measured 1.1 > 1.0 会亏，这里用 0.7 的上下文使其亏损；
	// 用 above_platform 独立断言其命中）。
	pricier := PriceMonitorPriceCell{Mode: priceMonitorModeToken, Input: floatPointer(1.1), Output: floatPointer(2), Different: true, InputDifferent: true}

	build := func() []PriceMonitorMatrixItem {
		return []PriceMonitorMatrixItem{
			{Model: "cheaper-but-losing", Prices: map[string]PriceMonitorPriceCell{
				priceMonitorPlatformKey: platform,
				"channel-a":             cheaperButLosing,
			}},
			{Model: "pricier", Prices: map[string]PriceMonitorPriceCell{
				priceMonitorPlatformKey: platform,
				"channel-a":             pricier,
			}},
		}
	}

	withoutLoss := build()
	baseline := queryPriceMonitorMatrix(PriceMonitorSnapshot{SourceHeaders: headers, MatrixItems: withoutLoss}, priceMonitorQuery{Comparison: "above_platform", Page: 1, PageSize: 20})
	baselineCounts := countPriceMonitorComparisonModels(headers, withoutLoss)

	withLoss := build()
	applyPriceMonitorLossVerdicts(headers, withLoss, priceMonitorLossContexts(0.7, 0.5))
	annotated := queryPriceMonitorMatrix(PriceMonitorSnapshot{SourceHeaders: headers, MatrixItems: withLoss}, priceMonitorQuery{Comparison: "above_platform", Page: 1, PageSize: 20})
	annotatedCounts := countPriceMonitorComparisonModels(headers, withLoss)

	require.Len(t, baseline.Items, 1)
	require.Equal(t, "pricier", baseline.Items[0].Model, "only the pricier channel is above platform")
	require.Equal(t, len(baseline.Items), len(annotated.Items))
	require.Equal(t, baseline.Items[0].Model, annotated.Items[0].Model)
	require.Equal(t, baselineCounts.AbovePlatform, annotatedCounts.AbovePlatform, "loss detection must not move the above_platform count")
	require.Equal(t, 1, baselineCounts.AbovePlatform)
	require.Equal(t, 2, annotatedCounts.LossRisk, "both models lose money once the 0.7 group ratio is applied")
}

func TestPriceMonitorSellFactorUsesResolveGroupRatioPriority(t *testing.T) {
	restoreGroupRatio := ratio_setting.GroupRatio2JSONString()
	restoreGroupGroupRatio := ratio_setting.GroupGroupRatio2JSONString()
	t.Cleanup(func() {
		require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(restoreGroupRatio))
		require.NoError(t, ratio_setting.UpdateGroupGroupRatioByJSONString(restoreGroupGroupRatio))
	})

	require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(`{"default":1,"vip":0.9,"free":0,"unrelated":1}`))
	require.NoError(t, ratio_setting.UpdateGroupGroupRatioByJSONString(`{"bulk":{"vip":0.6},"other":{"unrelated":0.1}}`))
	userGroups := priceMonitorConfiguredUserGroups()

	factor, ok := priceMonitorSellFactor([]string{"default"}, userGroups)
	require.True(t, ok)
	require.InDelta(t, 1, factor, 1e-9, "an unconfigured group pair falls back to the global group ratio")

	factor, ok = priceMonitorSellFactor([]string{"vip"}, userGroups)
	require.True(t, ok)
	require.InDelta(t, 0.6, factor, 1e-9, "the group-group ratio wins over the global group ratio")

	factor, ok = priceMonitorSellFactor([]string{"default", "vip"}, userGroups)
	require.True(t, ok)
	require.InDelta(t, 0.6, factor, 1e-9, "the lowest reachable ratio across the channel's groups wins")

	_, ok = priceMonitorSellFactor([]string{"free"}, userGroups)
	require.False(t, ok, "a free group is skipped, matching calcCostQuota treating groupRatio 0 as a giveaway")

	_, ok = priceMonitorSellFactor(nil, userGroups)
	require.False(t, ok)

	factor, ok = priceMonitorSellFactor([]string{"unrelated"}, userGroups)
	require.True(t, ok)
	require.InDelta(t, 0.1, factor, 1e-9, "a configured pair still applies when the channel serves that group")
}

func TestPriceMonitorSellFactorIgnoresUnreachableGroupPairs(t *testing.T) {
	restoreGroupRatio := ratio_setting.GroupRatio2JSONString()
	restoreGroupGroupRatio := ratio_setting.GroupGroupRatio2JSONString()
	t.Cleanup(func() {
		require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(restoreGroupRatio))
		require.NoError(t, ratio_setting.UpdateGroupGroupRatioByJSONString(restoreGroupGroupRatio))
	})

	require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(`{"served":1,"not-served":1}`))
	require.NoError(t, ratio_setting.UpdateGroupGroupRatioByJSONString(`{"bulk":{"not-served":0.2}}`))

	factor, ok := priceMonitorSellFactor([]string{"served"}, priceMonitorConfiguredUserGroups())
	require.True(t, ok)
	require.InDelta(t, 1, factor, 1e-9, "a discount on a group the channel does not serve must not lower the sell factor")
}

// The real upstream cost is the upstream list price times the upstream group
// ratio our key is billed at. Measured loss uses it; without a known ratio it
// falls back to list price.
func TestPriceMonitorLossUsesUpstreamGroupRatio(t *testing.T) {
	headers := []PriceMonitorSourceHeader{
		{Key: priceMonitorPlatformKey, Type: priceMonitorPlatformKey},
		{Key: "channel-a", Type: priceSourceChannel},
	}
	newItems := func() []PriceMonitorMatrixItem {
		return []PriceMonitorMatrixItem{{
			Model: "m",
			Prices: map[string]PriceMonitorPriceCell{
				priceMonitorPlatformKey: {Mode: priceMonitorModeToken, Input: floatPointer(10)},
				// upstream list price 12 vs our 10: 1.2 at list price
				"channel-a": {Mode: priceMonitorModeToken, Input: floatPointer(12), Different: true, InputDifferent: true},
			},
		}}
	}
	ratio := func(v float64) *float64 { return &v }

	t.Run("a discounted upstream group removes a false measured loss", func(t *testing.T) {
		items := newItems()
		contexts := map[string]priceMonitorLossContext{"channel-a": {ChannelId: 1, SellFactor: 1, Configured: 0.5, Valid: true, UpstreamRatio: ratio(0.5)}}
		applyPriceMonitorLossVerdicts(headers, items, contexts)
		require.Empty(t, items[0].Prices["channel-a"].LossKinds, "12 × 0.5 = 6 per 10 sold: no loss")
	})

	t.Run("a marked-up upstream group reveals a loss the list price hides", func(t *testing.T) {
		items := newItems()
		items[0].Prices["channel-a"] = PriceMonitorPriceCell{Mode: priceMonitorModeToken, Input: floatPointer(9), Different: true, InputDifferent: true}
		contexts := map[string]priceMonitorLossContext{"channel-a": {ChannelId: 1, SellFactor: 1, Configured: 1, Valid: true, UpstreamRatio: ratio(1.5)}}
		applyPriceMonitorLossVerdicts(headers, items, contexts)
		cell := items[0].Prices["channel-a"]
		require.Equal(t, []string{priceMonitorLossKindMeasured}, cell.LossKinds)
		require.InDelta(t, 1.35, *cell.MeasuredFactor, 1e-9, "9/10 × 1.5")
		require.NotNil(t, cell.UpstreamFactor)
		require.InDelta(t, 1.5, *cell.UpstreamFactor, 1e-9)
	})

	t.Run("unknown upstream ratio keeps the list-price verdict and says so", func(t *testing.T) {
		items := newItems()
		contexts := map[string]priceMonitorLossContext{"channel-a": {ChannelId: 1, SellFactor: 1, Configured: 1, Valid: true}}
		applyPriceMonitorLossVerdicts(headers, items, contexts)
		cell := items[0].Prices["channel-a"]
		require.Equal(t, []string{priceMonitorLossKindMeasured}, cell.LossKinds)
		require.InDelta(t, 1.2, *cell.MeasuredFactor, 1e-9)
		require.Nil(t, cell.UpstreamFactor)
	})

	t.Run("a free upstream group costs nothing", func(t *testing.T) {
		items := newItems()
		contexts := map[string]priceMonitorLossContext{"channel-a": {ChannelId: 1, SellFactor: 1, Configured: 0, Valid: true, UpstreamRatio: ratio(0)}}
		applyPriceMonitorLossVerdicts(headers, items, contexts)
		require.Empty(t, items[0].Prices["channel-a"].LossKinds)
	})
}
