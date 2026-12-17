package controller

import (
	"errors"
	"math"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/relayconvert"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

type priceMonitorScenario struct {
	ID             string            `json:"id"`
	UsageSemantics string            `json:"usage_semantics"`
	Usage          dto.Usage         `json:"usage"`
	RequestBody    map[string]any    `json:"request_body"`
	Headers        map[string]string `json:"headers"`
	At             time.Time         `json:"at"`
	PluginKey      string            `json:"plugin_key,omitempty"`
	SchemaVersion  string            `json:"schema_version,omitempty"`
}

type priceMonitorScenarioSide struct {
	SourceKey            string   `json:"source_key"`
	Status               string   `json:"status"`
	AmountUSD            *float64 `json:"amount_usd,omitempty"`
	EffectiveAmountUSD   *float64 `json:"effective_amount_usd,omitempty"`
	DraftEffectiveUSD    *float64 `json:"draft_effective_usd,omitempty"`
	PlatformEffectiveUSD *float64 `json:"platform_effective_usd,omitempty"`
	SellFactor           *float64 `json:"sell_factor,omitempty"`
	UpstreamFactor       *float64 `json:"upstream_factor,omitempty"`
	UpstreamFactorKnown  *bool    `json:"upstream_factor_known,omitempty"`
	Loss                 bool     `json:"loss,omitempty"`
	MatchedRules         string   `json:"matched_rules,omitempty"`
	Reason               string   `json:"reason,omitempty"`
}

type priceMonitorScenarioResult struct {
	ScenarioID string                     `json:"scenario_id"`
	Sides      []priceMonitorScenarioSide `json:"sides"`
}

func validatePriceMonitorScenario(scenario priceMonitorScenario) error {
	if scenario.At.IsZero() || len(scenario.ID) > 128 || len(scenario.Headers) > 32 {
		return errors.New("invalid scenario")
	}
	if scenario.UsageSemantics != "openai" && scenario.UsageSemantics != "claude" && scenario.UsageSemantics != "plugin" {
		return errors.New("unknown usage semantics")
	}
	u := scenario.Usage
	for _, count := range []int{u.PromptTokens, u.CompletionTokens, u.PromptTokensDetails.CachedTokens, u.PromptTokensDetails.CachedCreationTokens, u.PromptTokensDetails.CacheWriteTokens, u.PromptTokensDetails.ImageTokens, u.PromptTokensDetails.AudioTokens, u.CompletionTokenDetails.ImageTokens, u.CompletionTokenDetails.AudioTokens, u.ClaudeCacheCreation5mTokens, u.ClaudeCacheCreation1hTokens} {
		if count < 0 || count > 1_000_000_000 {
			return errors.New("invalid token count")
		}
	}
	for key, value := range scenario.Headers {
		name := strings.ToLower(strings.TrimSpace(key))
		if len(key) > 256 || len(value) > 4096 || name == "authorization" || name == "cookie" || strings.Contains(name, "api-key") {
			return errors.New("invalid scenario header")
		}
	}
	body, err := common.Marshal(scenario.RequestBody)
	if err != nil || len(body) > 65536 {
		return errors.New("scenario body too large")
	}
	return nil
}

func priceMonitorEvaluateCell(key string, cell PriceMonitorPriceCell, scenario priceMonitorScenario) priceMonitorScenarioSide {
	return priceMonitorEvaluateCompiledCell(key, cell, scenario, make(map[string]*billingexpr.PreviewProgram))
}

func priceMonitorEvaluateCompiledCell(key string, cell PriceMonitorPriceCell, scenario priceMonitorScenario, programs map[string]*billingexpr.PreviewProgram) priceMonitorScenarioSide {
	side := priceMonitorScenarioSide{SourceKey: key, Status: "unknown", Reason: "price_monitor.preview_unsupported"}
	if scenario.UsageSemantics == "plugin" || scenario.PluginKey != "" || cell.UnavailableReason != "" {
		return side
	}
	// Static per-request pricing (both legacy ModelPrice and tier("request", fixed(X)))
	// does not depend on token counts or provider usage semantics.
	if cell.Mode == priceMonitorModeRequest && !cell.Dynamic && cell.Price != nil {
		value := *cell.Price
		if value >= 0 && !math.IsNaN(value) && !math.IsInf(value, 0) {
			side.Status = "evaluated"
			side.AmountUSD = &value
			side.Reason = ""
		}
		return side
	}
	cell.Mode = cell.actualBillingMode()
	if cell.Mode == priceMonitorModeRequest && cell.Price != nil {
		value := *cell.Price
		if value >= 0 && !math.IsNaN(value) && !math.IsInf(value, 0) {
			side.Status = "evaluated"
			side.AmountUSD = &value
			side.Reason = ""
		}
		return side
	}
	expression := cell.Expr
	if cell.Mode == priceMonitorModeToken {
		if value, ok := evaluateLegacyTokenCell(cell, scenario); ok {
			side.Status = "evaluated"
			side.AmountUSD = &value
			side.Reason = ""
		}
		return side
	}
	if cell.Mode != priceMonitorModeExpression || expression == "" {
		return side
	}
	program, cached := programs[expression]
	if !cached {
		program, _ = billingexpr.CompilePreview(expression)
		programs[expression] = program
	}
	if program == nil {
		return side
	}
	usage := scenario.Usage
	claude := scenario.UsageSemantics == "claude"
	if claude {
		usage.UsageSemantic = "anthropic"
	} else {
		usage.UsageSemantic = "openai"
	}
	params := service.BuildTieredTokenParams(&usage, claude, program.UsedVars)
	body, err := common.Marshal(scenario.RequestBody)
	if err != nil {
		return side
	}
	input := billingexpr.RequestInput{Headers: scenario.Headers, Body: body}
	// A positive integer request n becomes the scenario's image count; missing or
	// invalid values are omitted and left to RunAt's own range validation.
	if n, ok := scenario.RequestBody["n"].(float64); ok && n > 0 && n <= 1e15 && n == math.Trunc(n) {
		imageCount := int(n)
		input.ImageCount = &imageCount
	}
	result, trace, err := program.RunAt(params, input, scenario.At)
	if err != nil || result < 0 || math.IsNaN(result) || math.IsInf(result, 0) {
		return side
	}
	dollars := result / 1e6
	side.Status = "evaluated"
	side.AmountUSD = &dollars
	side.MatchedRules = trace.MatchedTier
	side.Reason = ""
	return side
}

func EvaluatePriceMonitorPrice(c *gin.Context) {
	var request struct {
		ModelName       string                 `json:"model_name"`
		ExpectedVersion string                 `json:"expected_version"`
		Pricing         model.PricingValues    `json:"pricing"`
		SourceKeys      []string               `json:"source_keys"`
		Scenarios       []priceMonitorScenario `json:"scenarios"`
	}
	if err := common.DecodeJson(c.Request.Body, &request); err != nil {
		common.ApiErrorI18n(c, i18n.MsgInvalidParams)
		return
	}
	if len(request.Scenarios) == 0 || len(request.Scenarios) > 32 || len(request.SourceKeys) > 10 {
		common.ApiErrorI18n(c, i18n.MsgInvalidParams)
		return
	}
	seen := make(map[string]bool)
	for _, scenario := range request.Scenarios {
		if scenario.ID == "" || seen[scenario.ID] || validatePriceMonitorScenario(scenario) != nil {
			common.ApiErrorI18n(c, i18n.MsgInvalidParams)
			return
		}
		seen[scenario.ID] = true
	}
	pricing, err := model.GetModelPricingSnapshot([]string{request.ModelName})
	if err != nil {
		logger.LogError(c, "price monitor scenario pricing failed: "+err.Error())
		common.ApiErrorI18n(c, i18n.MsgRetryLater)
		return
	}
	if len(pricing.Entries) != 1 || pricing.Entries[0].Version != request.ExpectedVersion {
		common.ApiErrorI18n(c, i18n.MsgPricingConfigChanged)
		return
	}
	effective, err := model.PreviewModelPricing(request.ModelName, request.Pricing)
	if err != nil {
		logger.LogWarn(c, "price monitor scenario draft invalid: "+err.Error())
		common.ApiErrorI18n(c, i18n.MsgInvalidParams)
		return
	}
	draft, _ := priceMonitorPricingCell(request.ModelName, effective)
	platform, _ := priceMonitorPricingCell(request.ModelName, pricing.Entries[0].Effective)
	snapshot := getPriceMonitorStore().Get()
	sources := map[string]PriceMonitorPriceCell{}
	for _, row := range snapshot.MatrixItems {
		if row.Model == request.ModelName {
			sources = row.Prices
			break
		}
	}
	sourceTypes := make(map[string]string, len(snapshot.SourceHeaders))
	for _, header := range snapshot.SourceHeaders {
		sourceTypes[header.Key] = header.Type
	}
	contexts, err := priceMonitorDraftContexts(snapshot)
	if err != nil {
		logger.LogError(c, "price monitor scenario context failed: "+err.Error())
		common.ApiErrorI18n(c, i18n.MsgRetryLater)
		return
	}
	programs := make(map[string]*billingexpr.PreviewProgram)
	results := make([]priceMonitorScenarioResult, 0, len(request.Scenarios))
	for _, scenario := range request.Scenarios {
		platformSide := priceMonitorEvaluateCompiledCell("platform", platform, scenario, programs)
		draftSide := priceMonitorEvaluateCompiledCell("draft", draft, scenario, programs)
		result := priceMonitorScenarioResult{ScenarioID: scenario.ID, Sides: []priceMonitorScenarioSide{platformSide, draftSide}}
		for _, key := range request.SourceKeys {
			if key == priceMonitorPlatformKey || key == "draft" {
				continue
			}
			source, ok := sources[key]
			if !ok {
				result.Sides = append(result.Sides, priceMonitorScenarioSide{SourceKey: key, Status: "unknown", Reason: "price_monitor.preview_source_unavailable"})
				continue
			}
			// Remote token expressions do not declare the normalization engine version.
			// Static per-request fixed() has no tokens, so it remains evaluable.
			if source.actualBillingMode() == priceMonitorModeExpression && !(source.Mode == priceMonitorModeRequest && !source.Dynamic) && scenario.UsageSemantics == "claude" {
				result.Sides = append(result.Sides, priceMonitorScenarioSide{SourceKey: key, Status: "unknown", Reason: "price_monitor.preview_semantics_unknown"})
				continue
			}
			evaluated := priceMonitorEvaluateCompiledCell(key, source, scenario, programs)
			if sourceTypes[key] == priceSourceChannel && evaluated.Status == "evaluated" && evaluated.AmountUSD != nil {
				if ctx, hasCtx := contexts[key]; hasCtx && ctx.SellFactor > 0 {
					upstreamFactor := ctx.upstreamCostFactor()
					known := ctx.UpstreamRatio != nil
					effectiveCost := *evaluated.AmountUSD * upstreamFactor
					evaluated.SellFactor = floatPointer(ctx.SellFactor)
					evaluated.UpstreamFactor = floatPointer(upstreamFactor)
					evaluated.UpstreamFactorKnown = &known
					evaluated.EffectiveAmountUSD = floatPointer(effectiveCost)
					if platformSide.Status == "evaluated" && platformSide.AmountUSD != nil {
						evaluated.PlatformEffectiveUSD = floatPointer(*platformSide.AmountUSD * ctx.SellFactor)
					}
					if draftSide.Status == "evaluated" && draftSide.AmountUSD != nil {
						draftSell := *draftSide.AmountUSD * ctx.SellFactor
						evaluated.DraftEffectiveUSD = floatPointer(draftSell)
						if effectiveCost > draftSell && !nearlyEqual(effectiveCost, draftSell) {
							evaluated.Loss = true
						}
					}
				}
			}
			result.Sides = append(result.Sides, evaluated)
		}
		for index := range result.Sides {
			if result.Sides[index].Reason != "" {
				result.Sides[index].Reason = common.TranslateMessage(c, result.Sides[index].Reason)
			}
		}
		results = append(results, result)
	}
	common.ApiSuccess(c, gin.H{"results": results, "coverage": "scenarios_only", "checked_at": snapshot.CheckedAt})
}

func evaluateLegacyTokenCell(cell PriceMonitorPriceCell, scenario priceMonitorScenario) (float64, bool) {
	if cell.Input == nil || cell.Output == nil {
		return 0, false
	}
	validRate := func(v float64) bool {
		return v >= 0 && !math.IsNaN(v) && !math.IsInf(v, 0)
	}
	if !validRate(*cell.Input) || !validRate(*cell.Output) {
		return 0, false
	}
	lanes := make(map[string]float64, len(cell.Lanes))
	for _, lane := range cell.Lanes {
		if lane.Price != nil && validRate(*lane.Price) {
			lanes[lane.Key] = *lane.Price
		}
	}
	u := scenario.Usage
	cached := u.PromptTokensDetails.CachedTokens
	cache5m := u.ClaudeCacheCreation5mTokens
	cache1h := u.ClaudeCacheCreation1hTokens
	if scenario.UsageSemantics != "claude" {
		cache5m = u.PromptTokensDetails.CacheCreationTokensTotal()
		cache1h = 0
	} else {
		// Claude can report only the aggregate cache-write total. Settlement bills
		// the unsplit remainder as a 5-minute write.
		cache5m, cache1h = relayconvert.NormalizeCacheCreationSplit(
			u.PromptTokensDetails.CacheCreationTokensTotal(),
			u.ClaudeCacheCreation5mTokens,
			u.ClaudeCacheCreation1hTokens,
		)
	}
	imgIn := u.PromptTokensDetails.ImageTokens
	audioIn := u.PromptTokensDetails.AudioTokens
	imgOut := u.CompletionTokenDetails.ImageTokens
	audioOut := u.CompletionTokenDetails.AudioTokens

	requireLane := func(tokens int, key string) (float64, bool) {
		if tokens == 0 {
			return 0, true
		}
		price, ok := lanes[key]
		if !ok {
			return 0, false
		}
		return price * float64(tokens), true
	}

	var total float64
	for _, item := range []struct {
		tokens int
		key    string
	}{
		{cached, priceMonitorLaneCacheRead},
		{cache5m, priceMonitorLaneCacheWrite},
		{cache1h, priceMonitorLaneCacheWrite1h},
		{imgIn, priceMonitorLaneImageInput},
		{audioIn, priceMonitorLaneAudioInput},
		{imgOut, priceMonitorLaneImageOutput},
		{audioOut, priceMonitorLaneAudioOutput},
	} {
		part, ok := requireLane(item.tokens, item.key)
		if !ok {
			return 0, false
		}
		total += part
	}

	basePrompt := u.PromptTokens
	if scenario.UsageSemantics == "openai" {
		basePrompt -= cached + cache5m + imgIn + audioIn
	} else {
		basePrompt -= imgIn + audioIn
	}
	baseCompletion := u.CompletionTokens - imgOut - audioOut
	if basePrompt < 0 || baseCompletion < 0 {
		return 0, false
	}
	total += *cell.Input*float64(basePrompt) + *cell.Output*float64(baseCompletion)
	usd := total / 1e6
	if math.IsNaN(usd) || math.IsInf(usd, 0) || usd < 0 {
		return 0, false
	}
	return usd, true
}
