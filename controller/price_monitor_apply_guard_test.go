package controller

import (
	"testing"

	"github.com/QuantumNous/new-api/setting/ratio_setting"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const lockedCompletionModel = "claude-sonnet-4-20250514"

// keepPricingRatios 保存并恢复进程内的倍率表：apply_price 成功后会经 updateOptionMap
// 改写全局 modelRatioMap / completionRatioMap。
func keepPricingRatios(t *testing.T) {
	t.Helper()
	prevModel := ratio_setting.ModelRatio2JSONString()
	prevCompletion := ratio_setting.CompletionRatio2JSONString()
	t.Cleanup(func() {
		require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(prevModel))
		require.NoError(t, ratio_setting.UpdateCompletionRatioByJSONString(prevCompletion))
	})
}

// seedPricingRatios 同时写 option 表与进程内倍率表，让保本复算读到的「当前值」与库里一致。
func seedPricingRatios(t *testing.T, modelName, modelRatio, completionRatio string) {
	t.Helper()
	seedApplyPriceOption(t, "ModelRatio", `{"`+modelName+`":`+modelRatio+`}`)
	seedApplyPriceOption(t, "CompletionRatio", `{"`+modelName+`":`+completionRatio+`}`)
	require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(`{"`+modelName+`":`+modelRatio+`}`))
	require.NoError(t, ratio_setting.UpdateCompletionRatioByJSONString(`{"`+modelName+`":`+completionRatio+`}`))
}

func tokenCell(input, output float64) PriceMonitorPriceCell {
	return PriceMonitorPriceCell{Mode: priceMonitorModeToken, Input: floatPointer(input), Output: floatPointer(output)}
}

func applyPriceTestSnapshot(modelName string) PriceMonitorSnapshot {
	return PriceMonitorSnapshot{
		CheckedAt: 100,
		SourceHeaders: []PriceMonitorSourceHeader{
			{Key: priceMonitorPlatformKey, Type: priceMonitorPlatformKey},
			{Key: "channel-a", Type: priceSourceChannel},
		},
		MatrixItems: []PriceMonitorMatrixItem{{
			Model: modelName,
			Prices: map[string]PriceMonitorPriceCell{
				priceMonitorPlatformKey: tokenCell(3, 15),
				"channel-a":             {Mode: priceMonitorModeToken, Input: floatPointer(3), Output: floatPointer(24), Different: true},
			},
		}},
	}
}

// 平台单元格的输出价取计费实际用的补全倍率：锁定模型即使映射表里写了值也按锁定倍率计。
func TestPriceMonitorPlatformCellUsesBilledCompletionRatio(t *testing.T) {
	data := map[string]any{
		"model_ratio":      map[string]any{lockedCompletionModel: 1.5, "unlocked-probe-model": 1.0},
		"completion_ratio": map[string]any{lockedCompletionModel: 1.0, "unlocked-probe-model": 2.0},
	}
	locked, ok := priceMonitorCell(data, lockedCompletionModel)
	require.True(t, ok)
	locked = priceMonitorBilledPlatformCell(locked, data, lockedCompletionModel)
	require.NotNil(t, locked.Output)
	assert.InDelta(t, 3*5, *locked.Output, 1e-9, "a locked completion ratio is what billing uses")

	unlocked, ok := priceMonitorCell(data, "unlocked-probe-model")
	require.True(t, ok)
	unlocked = priceMonitorBilledPlatformCell(unlocked, data, "unlocked-probe-model")
	require.NotNil(t, unlocked.Output)
	assert.InDelta(t, 2*2, *unlocked.Output, 1e-9)
}
