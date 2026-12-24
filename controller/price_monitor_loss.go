package controller

import (
	"strconv"

	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
)

const (
	priceMonitorLossKindMeasured   = "measured"
	priceMonitorLossKindConfigured = "configured"
)

// priceMonitorLossContext 是一个渠道来源参与亏损判定所需的、与模型无关的上下文。
// 每轮巡检按渠道计算一次，供该渠道下所有模型复用。
type priceMonitorLossContext struct {
	ChannelId  int
	SellFactor float64
	Configured float64
	Valid      bool
	// UpstreamRatio 是渠道密钥在上游的分组倍率（成本系数核对取得）；nil 表示未知。
	// 上游对我们的实际成本 = 上游列表价 × 它，实测亏损按实际成本算。
	UpstreamRatio *float64
}

// upstreamCostFactor 返回上游列表价到实际成本的系数；未知时为 1（按列表价，即原口径）。
func (context priceMonitorLossContext) upstreamCostFactor() float64 {
	if context.UpstreamRatio == nil {
		return 1
	}
	return *context.UpstreamRatio
}

// priceMonitorSellFactor 求「该渠道流量可能拿到的最低售价系数」。
//
// 必须走 ratio_setting.ResolveGroupRatio，而不是自行 min(GetGroupRatio, GetGroupGroupRatio)，
// 否则优先级会与实际计费不一致。第一个参数固定传 nil：本判定不含用户专属倍率，
// 覆盖范围由 UI 显式标注（见 docs/design/price-monitor-loss-detection-and-price-repair.md §3.3）。
//
// usingGroups 只取该渠道实际服务的分组——遍历全部分组组合会把用户根本用不到的组合
// 算进最小值，制造误报。ratio 为 0 表示免费分组，与 calcCostQuota 中 groupRatio == 0
// 视为免费赠送的处理一致，跳过。
func priceMonitorSellFactor(usingGroups []string, userGroups []string) (float64, bool) {
	sellFactor, found := 0.0, false
	for _, usingGroup := range usingGroups {
		if usingGroup == "" {
			continue
		}
		candidates := make([]string, 0, len(userGroups)+1)
		candidates = append(candidates, "")
		candidates = append(candidates, userGroups...)
		for _, userGroup := range candidates {
			ratio, _ := ratio_setting.ResolveGroupRatio(nil, userGroup, usingGroup)
			if ratio <= 0 {
				continue
			}
			if !found || ratio < sellFactor {
				sellFactor, found = ratio, true
			}
		}
	}
	return sellFactor, found
}

// buildPriceMonitorLossContexts 为每个渠道来源建立判定上下文。sourceNames 把渠道 ID
// 映射到矩阵里的来源键，与 buildPriceMonitorMatrix 使用的键保持一致；channelCosts
// 以渠道 ID 为键提供上游分组倍率。
func buildPriceMonitorLossContexts(channels []*model.Channel, sourceNames map[int]string, channelCosts map[string]PriceMonitorChannelCost) map[string]priceMonitorLossContext {
	contexts := make(map[string]priceMonitorLossContext, len(channels))
	userGroups := priceMonitorConfiguredUserGroups()
	for _, channel := range channels {
		if channel == nil {
			continue
		}
		sourceName, ok := sourceNames[channel.Id]
		if !ok || sourceName == "" {
			continue
		}
		sellFactor, found := priceMonitorSellFactor(channel.GetGroups(), userGroups)
		if !found {
			// 渠道没有分组或分组倍率全为 0，退化为现状口径。
			sellFactor = 1
		}
		// 成本系数取核对结果里的同一个值，判定与核对不会各读一次、读到不同的值。
		cost, hasCost := channelCosts[strconv.Itoa(channel.Id)]
		configured := cost.CostRatio
		if !hasCost {
			configured = model.GetChannelCostRatio(channel.Id)
		}
		contexts[sourceName] = priceMonitorLossContext{
			ChannelId:     channel.Id,
			SellFactor:    sellFactor,
			Configured:    configured,
			Valid:         true,
			UpstreamRatio: cost.effectiveUpstreamRatio(),
		}
	}
	return contexts
}

func priceMonitorConfiguredUserGroups() []string {
	groupGroupRatio := ratio_setting.GetGroupGroupRatioCopy()
	userGroups := make([]string, 0, len(groupGroupRatio))
	for userGroup := range groupGroupRatio {
		if userGroup != "" {
			userGroups = append(userGroups, userGroup)
		}
	}
	return userGroups
}

// 亏损明细里非分项维度的键；分项维度沿用分项自己的键（cache_read 等）。
const (
	priceMonitorLossLineInput  = "input"
	priceMonitorLossLineOutput = "output"
	priceMonitorLossLinePrice  = "price"
)

// priceMonitorMeasuredFactor 求「上游报价相对平台列表价的最高倍数」。
// 基于统一规范化报价引擎，供单测和诊断复用。
func priceMonitorMeasuredFactor(platform, source PriceMonitorPriceCell) (float64, bool) {
	eval := evaluatePriceMonitorQuotesLoss(
		"",
		priceMonitorNormalizeQuote(platform, true),
		priceMonitorNormalizeQuote(source, false),
		1,
		1,
		"",
	)
	if !eval.Comparable || eval.MeasuredFactor == nil {
		return 0, false
	}
	return *eval.MeasuredFactor, true
}

// priceMonitorLossKinds 判定命中的风险类型。
//
// 两类风险的修复动作完全相反，因此绝不能合成一个 max()：
//   - measured：上游报价 C 固定，抬高平台价 P 能真实止损。
//   - configured：cost = revenue / g * r，成本正比于收入，P 是 profit = P*(g-r) 的公因子，
//     改价不改变毛利率，只会等比放大绝对亏损额。正确动作是调分组倍率或修正成本系数。
func priceMonitorLossKinds(measured, configured, sellFactor float64) []string {
	kinds := make([]string, 0, 2)
	if measured > sellFactor && !nearlyEqual(measured, sellFactor) {
		kinds = append(kinds, priceMonitorLossKindMeasured)
	}
	if configured > sellFactor && !nearlyEqual(configured, sellFactor) {
		kinds = append(kinds, priceMonitorLossKindConfigured)
	}
	if len(kinds) == 0 {
		return nil
	}
	return kinds
}

// applyPriceMonitorLossVerdicts 把亏损判定写进矩阵中所有渠道单元格。
// 基于统一比对引擎：支持静态按量/阶梯跨模式、静态 fixed()、平台 0 价、动态包络/纯时段匹配，
// 且 configured 亏损判定独立于价格可比性（动态或不可比模型同样检查）。
func applyPriceMonitorLossVerdicts(headers []PriceMonitorSourceHeader, items []PriceMonitorMatrixItem, contexts map[string]priceMonitorLossContext) {
	for i := range items {
		applyPriceMonitorRowLossVerdicts(headers, &items[i], contexts)
	}
}

func applyPriceMonitorRowLossVerdicts(headers []PriceMonitorSourceHeader, item *PriceMonitorMatrixItem, contexts map[string]priceMonitorLossContext) bool {
	platform, ok := item.Prices[priceMonitorPlatformKey]
	if !ok {
		return false
	}
	platformQuote := priceMonitorNormalizeQuote(platform, true)
	rowHasLoss := false
	for _, header := range headers {
		if header.Type != priceSourceChannel {
			continue
		}
		context, hasContext := contexts[header.Key]
		if !hasContext || !context.Valid || context.SellFactor <= 0 {
			continue
		}
		source, hasCell := item.Prices[header.Key]
		if !hasCell || source.UnavailableReason != "" {
			continue
		}
		eval := evaluatePriceMonitorQuotesLoss(
			item.Model,
			platformQuote,
			priceMonitorNormalizeQuote(source, false),
			context.SellFactor,
			context.upstreamCostFactor(),
			header.Key,
		)
		hasMeasuredLoss := eval.hasLoss() || (eval.MeasuredFactor != nil && *eval.MeasuredFactor > context.SellFactor && !nearlyEqual(*eval.MeasuredFactor, context.SellFactor))
		hasConfiguredLoss := context.Configured > context.SellFactor && !nearlyEqual(context.Configured, context.SellFactor)
		if !hasMeasuredLoss && !hasConfiguredLoss {
			continue
		}
		kinds := make([]string, 0, 2)
		if hasMeasuredLoss {
			kinds = append(kinds, priceMonitorLossKindMeasured)
		}
		if hasConfiguredLoss {
			kinds = append(kinds, priceMonitorLossKindConfigured)
		}
		source.LossKinds = kinds
		source.LossLines = eval.Lines
		source.SellFactor = floatPointer(context.SellFactor)
		if eval.MeasuredFactor != nil && !eval.HasZeroPlatformLoss {
			source.MeasuredFactor = floatPointer(*eval.MeasuredFactor)
		}
		source.ConfiguredFactor = floatPointer(context.Configured)
		if context.UpstreamRatio != nil {
			source.UpstreamFactor = floatPointer(*context.UpstreamRatio)
		}
		item.Prices[header.Key] = source
		rowHasLoss = true
	}
	return rowHasLoss
}
