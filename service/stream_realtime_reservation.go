package service

import (
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
)

// CalculateRealtimeStreamQuota computes the cumulative target quota for a
// strict Realtime session from the accumulated selected usage.
func CalculateRealtimeStreamQuota(info *relaycommon.RelayInfo, usage *dto.RealtimeUsage) int {
	if usage == nil || usage.TotalTokens == 0 {
		return 0
	}
	quota, clamp := calculateAudioQuota(QuotaInfo{InputDetails: TokenDetails{TextTokens: usage.InputTokenDetails.TextTokens, AudioTokens: usage.InputTokenDetails.AudioTokens}, OutputDetails: TokenDetails{TextTokens: usage.OutputTokenDetails.TextTokens, AudioTokens: usage.OutputTokenDetails.AudioTokens}, ModelName: info.UpstreamModelName, UsePrice: info.PriceData.UsePrice, ModelPrice: info.PriceData.ModelPrice, ModelRatio: info.PriceData.ModelRatio, GroupRatio: info.PriceData.GroupRatioInfo.GroupRatio})
	noteQuotaClamp(info, clamp)
	if ok, q, _ := TryTieredSettle(info, billingexpr.TokenParams{P: float64(usage.InputTokens), C: float64(usage.OutputTokens), Len: float64(usage.InputTokens)}); ok {
		quota = q
	}
	return quota
}

// ReserveRealtimeStreamUsage 以累计费用补充同一资金会话预留，替代旧逐轮实际扣款，防止最终重复收费。
// 参数 info 提供同一资金会话及价格，usage 为各轮选定的累计用量；不支持 Reserve 时返回 nil，否则返回追加预留结果。
func ReserveRealtimeStreamUsage(info *relaycommon.RelayInfo, usage *dto.RealtimeUsage) error {
	reserver, ok := info.Billing.(interface{ Reserve(int) error })
	if !ok {
		return nil
	}
	return reserver.Reserve(CalculateRealtimeStreamQuota(info, usage))
}
