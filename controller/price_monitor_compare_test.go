package controller

import (
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/require"
)

func TestPriceMonitorCompare_StaticFixedRequestEquivalenceAndLoss(t *testing.T) {
	platformData := map[string]any{
		"billing_mode": map[string]any{"search-m": "tiered_expr"},
		"billing_expr": map[string]any{"search-m": `tier("request", fixed(0.05))`},
	}
	sourceSameData := map[string]any{
		"model_price": map[string]any{"search-m": 0.05},
	}
	sourceHigherData := map[string]any{
		"model_price": map[string]any{"search-m": 0.08},
	}

	platform, ok := priceMonitorCell(platformData, "search-m")
	require.True(t, ok)
	require.Equal(t, priceMonitorModeRequest, platform.Mode)
	require.Equal(t, priceMonitorModeExpression, platform.BillingMode)
	require.False(t, platform.Dynamic)

	same, ok := priceMonitorCell(sourceSameData, "search-m")
	require.True(t, ok)
	markPriceMonitorDifferences(platform, &same)
	require.Equal(t, "equal", same.ComparisonStatus)
	require.False(t, same.Different)
	require.False(t, priceMonitorSourceAbovePlatform(platform, same))

	higher, ok := priceMonitorCell(sourceHigherData, "search-m")
	require.True(t, ok)
	markPriceMonitorDifferences(platform, &higher)
	require.Equal(t, "different", higher.ComparisonStatus)
	require.True(t, higher.Different)
	require.True(t, priceMonitorSourceAbovePlatform(platform, higher))

	headers := []PriceMonitorSourceHeader{
		{Key: priceMonitorPlatformKey, Type: priceMonitorPlatformKey},
		{Key: "ch-1", Type: priceSourceChannel},
	}
	items := []PriceMonitorMatrixItem{{
		Model:  "search-m",
		Prices: map[string]PriceMonitorPriceCell{priceMonitorPlatformKey: platform, "ch-1": higher},
	}}
	contexts := map[string]priceMonitorLossContext{
		"ch-1": {ChannelId: 1, SellFactor: 1.0, Configured: 0.5, Valid: true},
	}
	applyPriceMonitorLossVerdicts(headers, items, contexts)
	require.Contains(t, items[0].Prices["ch-1"].LossKinds, priceMonitorLossKindMeasured)
	require.Len(t, items[0].Prices["ch-1"].LossLines, 1)
	require.InDelta(t, 0.08, items[0].Prices["ch-1"].LossLines[0].Cost, 1e-9)
	require.InDelta(t, 0.05, items[0].Prices["ch-1"].LossLines[0].Sell, 1e-9)
}

func TestPriceMonitorCompare_CrossModeAndZeroPlatformLoss(t *testing.T) {
	// Platform is multi-tier expression; channel is flat per_token with higher long-context or input price.
	platformData := map[string]any{
		"billing_mode": map[string]any{"m1": "tiered_expr"},
		"billing_expr": map[string]any{"m1": `len <= 200000 ? tier("std", p * 2 + c * 10) : tier("long", p * 4 + c * 20)`},
	}
	platform, ok := priceMonitorCell(platformData, "m1")
	require.True(t, ok)
	channel := tokenCell(3, 12) // higher than platform's std tier ($2/$10)
	markPriceMonitorDifferences(platform, &channel)
	require.True(t, priceMonitorSourceAbovePlatform(platform, channel))

	headers := []PriceMonitorSourceHeader{
		{Key: priceMonitorPlatformKey, Type: priceMonitorPlatformKey},
		{Key: "ch-1", Type: priceSourceChannel},
	}
	items := []PriceMonitorMatrixItem{{
		Model:  "m1",
		Prices: map[string]PriceMonitorPriceCell{priceMonitorPlatformKey: platform, "ch-1": channel},
	}}
	contexts := map[string]priceMonitorLossContext{
		"ch-1": {ChannelId: 1, SellFactor: 1.0, Configured: 0.5, Valid: true},
	}
	applyPriceMonitorLossVerdicts(headers, items, contexts)
	require.Contains(t, items[0].Prices["ch-1"].LossKinds, priceMonitorLossKindMeasured)
	require.NotEmpty(t, items[0].Prices["ch-1"].LossLines)

	// Zero-priced platform with positive channel cost must report loss and serialize cleanly (no +Inf).
	zeroPlatform := tokenCell(0, 0)
	zeroItems := []PriceMonitorMatrixItem{{
		Model:  "m-free",
		Prices: map[string]PriceMonitorPriceCell{priceMonitorPlatformKey: zeroPlatform, "ch-1": tokenCell(1, 2)},
	}}
	applyPriceMonitorLossVerdicts(headers, zeroItems, contexts)
	cell := zeroItems[0].Prices["ch-1"]
	require.Contains(t, cell.LossKinds, priceMonitorLossKindMeasured)
	require.Nil(t, cell.MeasuredFactor, "zero platform price must not emit +Inf")
	require.NotEmpty(t, cell.LossLines)
	_, err := common.Marshal(cell)
	require.NoError(t, err)
}

func TestPriceMonitorCompare_SamePriceInvertedRatioNotDropped(t *testing.T) {
	localData := map[string]any{
		"model_ratio":      map[string]any{"same-m": 1.5},
		"completion_ratio": map[string]any{"same-m": 5.0},
	}
	channelData := map[string]any{
		"model_ratio":      map[string]any{"same-m": 1.5},
		"completion_ratio": map[string]any{"same-m": 5.0},
	}
	sources := []pricingSource{{name: "ch-1(1)", data: channelData, status: priceMonitorSourceStatusOK}}
	sourceTypes := map[string]string{"ch-1(1)": priceSourceChannel}
	marketplace := map[string]struct{}{"same-m": {}}
	upstream := 0.8
	contexts := map[string]priceMonitorLossContext{
		"ch-1(1)": {ChannelId: 1, SellFactor: 0.5, Configured: 0.8, Valid: true, UpstreamRatio: &upstream},
	}

	headers, items := buildPriceMonitorMatrixWithLoss(localData, sources, marketplace, sourceTypes, contexts)
	require.Len(t, items, 1, "same list price with inverted group/upstream ratio must stay in matrix")
	cell := items[0].Prices["ch-1(1)"]
	require.Contains(t, cell.LossKinds, priceMonitorLossKindMeasured)
	require.Contains(t, cell.LossKinds, priceMonitorLossKindConfigured)

	// Visible in both loss_risk and all filters.
	snapshot := PriceMonitorSnapshot{SourceHeaders: headers, MatrixItems: items}
	require.Equal(t, 1, queryPriceMonitorMatrix(snapshot, priceMonitorQuery{Comparison: "loss_risk"}).Total)
	require.Equal(t, 1, queryPriceMonitorMatrix(snapshot, priceMonitorQuery{Comparison: "all"}).Total)
}

func TestPriceMonitorCompare_DynamicDiscountAndMatchedTimeLoss(t *testing.T) {
	// 1. Platform has 0.5x discount multiplier; channel is static $3/$15.
	platformDiscount, ok := priceMonitorCell(map[string]any{
		"billing_mode": map[string]any{"m-disc": "tiered_expr"},
		"billing_expr": map[string]any{"m-disc": `(tier("std", p * 3 + c * 15)) * (param("tier") == "flex" ? 0.5 : 1)`},
	}, "m-disc")
	require.True(t, ok)
	require.True(t, platformDiscount.Dynamic)

	staticChannel := tokenCell(3, 15)
	markPriceMonitorDifferences(platformDiscount, &staticChannel)
	require.Equal(t, "scenario_only", staticChannel.ComparisonStatus)

	headers := []PriceMonitorSourceHeader{
		{Key: priceMonitorPlatformKey, Type: priceMonitorPlatformKey},
		{Key: "ch-1", Type: priceSourceChannel},
	}
	items := []PriceMonitorMatrixItem{{
		Model:  "m-disc",
		Prices: map[string]PriceMonitorPriceCell{priceMonitorPlatformKey: platformDiscount, "ch-1": staticChannel},
	}}
	contexts := map[string]priceMonitorLossContext{
		"ch-1": {ChannelId: 1, SellFactor: 1.0, Configured: 1.2, Valid: true},
	}
	applyPriceMonitorLossVerdicts(headers, items, contexts)
	resCell := items[0].Prices["ch-1"]
	require.Contains(t, resCell.LossKinds, priceMonitorLossKindMeasured)
	require.Contains(t, resCell.LossKinds, priceMonitorLossKindConfigured)
	require.NotEmpty(t, resCell.LossLines)
	require.Equal(t, "std ×0.5", resCell.LossLines[0].Scenario)
	require.InDelta(t, 3.0, resCell.LossLines[0].Cost, 1e-9)
	require.InDelta(t, 1.5, resCell.LossLines[0].Sell, 1e-9)

	// 2. Both platform and channel have identical DeepSeek peak/off-peak time rules -> NO false positive loss at sellFactor=1, upstream=1.
	deepSeekExpr := `weekday("Asia/Shanghai") >= 1 && weekday("Asia/Shanghai") <= 5 && hour("Asia/Shanghai") >= 9 && hour("Asia/Shanghai") < 18 ? tier("peak", p * 1.32 + c * 3.96) : tier("off_peak", p * 0.66 + c * 1.98)`
	deepSeekHigherPeak := `weekday("Asia/Shanghai") >= 1 && weekday("Asia/Shanghai") <= 5 && hour("Asia/Shanghai") >= 9 && hour("Asia/Shanghai") < 18 ? tier("peak", p * 2.0 + c * 5.0) : tier("off_peak", p * 0.66 + c * 1.98)`

	dsPlatform, _ := priceMonitorCell(map[string]any{"billing_mode": map[string]any{"ds": "tiered_expr"}, "billing_expr": map[string]any{"ds": deepSeekExpr}}, "ds")
	dsSameCh, _ := priceMonitorCell(map[string]any{"billing_mode": map[string]any{"ds": "tiered_expr"}, "billing_expr": map[string]any{"ds": deepSeekExpr}}, "ds")
	dsHigherCh, _ := priceMonitorCell(map[string]any{"billing_mode": map[string]any{"ds": "tiered_expr"}, "billing_expr": map[string]any{"ds": deepSeekHigherPeak}}, "ds")

	neutralCtx := map[string]priceMonitorLossContext{"ch-1": {ChannelId: 1, SellFactor: 1.0, Configured: 0.5, Valid: true}}

	sameItems := []PriceMonitorMatrixItem{{Model: "ds", Prices: map[string]PriceMonitorPriceCell{priceMonitorPlatformKey: dsPlatform, "ch-1": dsSameCh}}}
	applyPriceMonitorLossVerdicts(headers, sameItems, neutralCtx)
	require.Empty(t, sameItems[0].Prices["ch-1"].LossKinds, "matched peak/off-peak times must not false-positive")

	higherItems := []PriceMonitorMatrixItem{{Model: "ds", Prices: map[string]PriceMonitorPriceCell{priceMonitorPlatformKey: dsPlatform, "ch-1": dsHigherCh}}}
	applyPriceMonitorLossVerdicts(headers, higherItems, neutralCtx)
	require.Contains(t, higherItems[0].Prices["ch-1"].LossKinds, priceMonitorLossKindMeasured)
	require.NotEmpty(t, higherItems[0].Prices["ch-1"].LossLines)
	require.Equal(t, "peak", higherItems[0].Prices["ch-1"].LossLines[0].Scenario)
}

func TestPriceMonitorIdenticalDynamicRatioIsBelowFloor(t *testing.T) {
	expr := `(tier("base", p * 2 + c * 4)) * (param("x") == "a" ? 2 : 1)`
	cell, ok := priceMonitorCell(map[string]any{
		"billing_mode": map[string]any{"m": "tiered_expr"},
		"billing_expr": map[string]any{"m": expr},
	}, "m")
	require.True(t, ok)
	require.True(t, cell.Dynamic)

	violations, complete := priceMonitorDraftViolations("m", cell, cell, 1, 1.5, "ch-1")
	require.False(t, complete)
	require.NotEmpty(t, violations)
	foundInput := false
	for _, violation := range violations {
		if strings.Contains(violation.Field, ":p") {
			foundInput = true
			require.InDelta(t, 2, violation.Value, 1e-9)
			require.InDelta(t, 3, violation.Floor, 1e-9)
		}
	}
	require.True(t, foundInput)

	headers := []PriceMonitorSourceHeader{
		{Key: priceMonitorPlatformKey, Type: priceMonitorPlatformKey},
		{Key: "ch-1", Type: priceSourceChannel},
	}
	items := []PriceMonitorMatrixItem{{
		Model:  "m",
		Prices: map[string]PriceMonitorPriceCell{priceMonitorPlatformKey: cell, "ch-1": cell},
	}}
	upstream := 1.5
	applyPriceMonitorLossVerdicts(headers, items, map[string]priceMonitorLossContext{
		"ch-1": {ChannelId: 1, SellFactor: 1, Configured: 1, Valid: true, UpstreamRatio: &upstream},
	})
	require.Contains(t, items[0].Prices["ch-1"].LossKinds, priceMonitorLossKindMeasured)
	require.NotEmpty(t, items[0].Prices["ch-1"].LossLines)
}

func TestPriceMonitorCorrelatedMultipliersDoNotMeasureUnreachableLoss(t *testing.T) {
	expr := `(tier("base", p * 2 + c * 4)) * (param("x") == "a" ? 0.5 : 1) * (param("x") == "a" ? 2 : 1)`
	platform, ok := priceMonitorCell(map[string]any{
		"billing_mode": map[string]any{"m": "tiered_expr"},
		"billing_expr": map[string]any{"m": expr},
	}, "m")
	require.True(t, ok)
	quote := priceMonitorNormalizeQuote(platform, true)
	require.Equal(t, priceMonitorQuoteDynamic, quote.Kind)
	require.Len(t, quote.Envelope.Branches, 1)
	require.True(t, quote.Envelope.Branches[0].BoundsProven)
	require.InDelta(t, 1, quote.Envelope.Branches[0].MinMultiplier, 1e-12)
	require.InDelta(t, 1, quote.Envelope.Branches[0].MaxMultiplier, 1e-12)

	channel := tokenCell(2, 4)
	headers := []PriceMonitorSourceHeader{
		{Key: priceMonitorPlatformKey, Type: priceMonitorPlatformKey},
		{Key: "ch-1", Type: priceSourceChannel},
	}
	items := []PriceMonitorMatrixItem{{
		Model:  "m",
		Prices: map[string]PriceMonitorPriceCell{priceMonitorPlatformKey: platform, "ch-1": channel},
	}}
	upstream := 1.0
	applyPriceMonitorLossVerdicts(headers, items, map[string]priceMonitorLossContext{
		"ch-1": {ChannelId: 1, SellFactor: 1, Configured: 1, Valid: true, UpstreamRatio: &upstream},
	})
	require.NotContains(t, items[0].Prices["ch-1"].LossKinds, priceMonitorLossKindMeasured)
	require.Empty(t, items[0].Prices["ch-1"].LossLines)

	overlap := `(tier("base", p * 2 + c * 4)) * (param("x") == "a" ? 0.5 : 1) * (param("x") == "b" ? 2 : 1)`
	unproven, ok := priceMonitorCell(map[string]any{
		"billing_mode": map[string]any{"m": "tiered_expr"},
		"billing_expr": map[string]any{"m": overlap},
	}, "m")
	require.True(t, ok)
	unprovenQuote := priceMonitorNormalizeQuote(unproven, true)
	require.False(t, unprovenQuote.Envelope.Branches[0].BoundsProven)
	items = []PriceMonitorMatrixItem{{
		Model:  "m",
		Prices: map[string]PriceMonitorPriceCell{priceMonitorPlatformKey: unproven, "ch-1": channel},
	}}
	applyPriceMonitorLossVerdicts(headers, items, map[string]priceMonitorLossContext{
		"ch-1": {ChannelId: 1, SellFactor: 1, Configured: 1, Valid: true, UpstreamRatio: &upstream},
	})
	require.NotContains(t, items[0].Prices["ch-1"].LossKinds, priceMonitorLossKindMeasured)
	require.Empty(t, items[0].Prices["ch-1"].LossLines)
}

func TestPriceMonitorMonthEndTimeInversionIsMeasured(t *testing.T) {
	platformExpr := `day("UTC") >= 29 ? tier("month_end", p * 1) : tier("normal", p * 5)`
	channelExpr := `day("UTC") >= 29 ? tier("month_end", p * 5) : tier("normal", p * 1)`
	platform, ok := priceMonitorCell(map[string]any{
		"billing_mode": map[string]any{"m": "tiered_expr"},
		"billing_expr": map[string]any{"m": platformExpr},
	}, "m")
	require.True(t, ok)
	channel, ok := priceMonitorCell(map[string]any{
		"billing_mode": map[string]any{"m": "tiered_expr"},
		"billing_expr": map[string]any{"m": channelExpr},
	}, "m")
	require.True(t, ok)

	headers := []PriceMonitorSourceHeader{
		{Key: priceMonitorPlatformKey, Type: priceMonitorPlatformKey},
		{Key: "ch-1", Type: priceSourceChannel},
	}
	upstream := 1.0
	contexts := map[string]priceMonitorLossContext{
		"ch-1": {ChannelId: 1, SellFactor: 1, Configured: 1, Valid: true, UpstreamRatio: &upstream},
	}
	items := []PriceMonitorMatrixItem{{
		Model:  "m",
		Prices: map[string]PriceMonitorPriceCell{priceMonitorPlatformKey: platform, "ch-1": channel},
	}}
	applyPriceMonitorLossVerdicts(headers, items, contexts)
	cell := items[0].Prices["ch-1"]
	require.Contains(t, cell.LossKinds, priceMonitorLossKindMeasured)
	require.NotEmpty(t, cell.LossLines)
	require.Equal(t, "month_end", cell.LossLines[0].Scenario)
	require.InDelta(t, 5, cell.LossLines[0].Cost, 1e-9)
	require.InDelta(t, 1, cell.LossLines[0].Sell, 1e-9)

	// A static channel is still checked on every time branch, including month end.
	staticItems := []PriceMonitorMatrixItem{{
		Model: "m",
		Prices: map[string]PriceMonitorPriceCell{
			priceMonitorPlatformKey: platform,
			"ch-1":                  tokenCell(5, 0),
		},
	}}
	applyPriceMonitorLossVerdicts(headers, staticItems, contexts)
	staticCell := staticItems[0].Prices["ch-1"]
	require.Contains(t, staticCell.LossKinds, priceMonitorLossKindMeasured)
	found := false
	for _, line := range staticCell.LossLines {
		if line.Scenario == "month_end" {
			found = true
			require.InDelta(t, 5, line.Cost, 1e-9)
			require.InDelta(t, 1, line.Sell, 1e-9)
		}
	}
	require.True(t, found)
}
