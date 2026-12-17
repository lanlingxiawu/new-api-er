package controller

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/pkg/billingexpr"
)

type priceMonitorQuoteKind string

const (
	priceMonitorQuoteUnavailable    priceMonitorQuoteKind = "unavailable"
	priceMonitorQuoteToken          priceMonitorQuoteKind = "token"
	priceMonitorQuoteRequest        priceMonitorQuoteKind = "request"
	priceMonitorQuoteDynamic        priceMonitorQuoteKind = "dynamic"
	priceMonitorQuoteDynamicUnknown priceMonitorQuoteKind = "dynamic_unknown"
)

var priceMonitorOrderedTokenVars = []string{"p", "c", "cr", "cc", "cc1h", "cc12h", "img_cr", "img", "img_o", "ai", "ao"}

type priceMonitorQuote struct {
	Kind         priceMonitorQuoteKind
	Standard     *billingexpr.StandardAnalysis
	QuotedVars   map[string]bool
	IsTokenExpr  bool
	RequestPrice *float64
	Envelope     *billingexpr.DynamicEnvelope
	Cell         PriceMonitorPriceCell
}

func (q priceMonitorQuote) hasTokenVar(variable string) bool {
	if q.IsTokenExpr {
		return true
	}
	return q.QuotedVars[variable]
}

// explicitTokenVar reports a variable the quote actually prices. Expression
// quotes are not treated as pricing every token lane: an unused lane falls
// back to p or c on both sides and must not make equal prices look different.
func (q priceMonitorQuote) explicitTokenVar(variable string) bool {
	if q.Standard != nil && q.Standard.UsedVars[variable] {
		return true
	}
	return q.QuotedVars[variable]
}

// priceMonitorNormalizeQuote converts any PriceMonitorPriceCell into a single
// canonical comparison model shared by matrix diffing, above_platform,
// loss_risk, and pre-save preview_price validation.
func priceMonitorNormalizeQuote(cell PriceMonitorPriceCell, isPlatform bool) priceMonitorQuote {
	if cell.UnavailableReason != "" {
		return priceMonitorQuote{Kind: priceMonitorQuoteUnavailable, Cell: cell}
	}

	// Static per-request (either legacy ModelPrice or tier("request", fixed(X))).
	if cell.Mode == priceMonitorModeRequest && !cell.Dynamic && cell.Price != nil {
		return priceMonitorQuote{
			Kind:         priceMonitorQuoteRequest,
			RequestPrice: floatPointer(*cell.Price),
			Cell:         cell,
		}
	}
	if cell.Expr != "" {
		if amount, ok := billingexpr.AnalyzeFixedRequest(cell.Expr); ok {
			return priceMonitorQuote{
				Kind:         priceMonitorQuoteRequest,
				RequestPrice: floatPointer(amount),
				Cell:         cell,
			}
		}
	}

	// Dynamic expressions: attempt bounded envelope analysis.
	if cell.Dynamic {
		if cell.Expr != "" {
			if env, err := billingexpr.AnalyzeDynamicEnvelope(cell.Expr); err == nil {
				return priceMonitorQuote{
					Kind:     priceMonitorQuoteDynamic,
					Envelope: env,
					Cell:     cell,
				}
			}
		}
		return priceMonitorQuote{Kind: priceMonitorQuoteDynamicUnknown, Cell: cell}
	}

	// Static standard token expression (including flattened single-tier cells
	// whose actualBillingMode() is still tiered_expr, and legacy tier-only cells).
	if cell.actualBillingMode() == priceMonitorModeExpression && (cell.Expr != "" || cell.Standard != nil || len(cell.Tiers) > 0) {
		if cell.Expr != "" || cell.Standard != nil {
			if analysis, err := priceMonitorStandardCellAnalysis(cell); err == nil {
				return priceMonitorQuote{
					Kind:        priceMonitorQuoteToken,
					Standard:    analysis,
					IsTokenExpr: true,
					Cell:        cell,
				}
			}
		}
		if len(cell.Tiers) > 0 {
			if analysis := priceMonitorStandardFromTiers(cell.Tiers); analysis != nil {
				return priceMonitorQuote{
					Kind:        priceMonitorQuoteToken,
					Standard:    analysis,
					IsTokenExpr: true,
					Cell:        cell,
				}
			}
		}
		return priceMonitorQuote{Kind: priceMonitorQuoteDynamicUnknown, Cell: cell}
	}

	// Legacy per-token cell.
	if cell.Mode == priceMonitorModeToken {
		analysis, quoted := priceMonitorStandardFromTokenCell(cell, isPlatform)
		if analysis != nil {
			return priceMonitorQuote{
				Kind:        priceMonitorQuoteToken,
				Standard:    analysis,
				QuotedVars:  quoted,
				IsTokenExpr: false,
				Cell:        cell,
			}
		}
	}

	return priceMonitorQuote{Kind: priceMonitorQuoteDynamicUnknown, Cell: cell}
}

func priceMonitorStandardFromTokenCell(cell PriceMonitorPriceCell, isPlatform bool) (*billingexpr.StandardAnalysis, map[string]bool) {
	prices := map[string]float64{}
	usedVars := map[string]bool{}
	quoted := map[string]bool{}
	if cell.Input != nil {
		prices["p"] = *cell.Input
		usedVars["p"] = true
		quoted["p"] = true
	}
	if cell.Output != nil {
		prices["c"] = *cell.Output
		usedVars["c"] = true
		quoted["c"] = true
	}
	lanes := cell.Lanes
	if isPlatform {
		lanes = priceMonitorComparablePlatformLanes(lanes)
	}
	for _, lane := range lanes {
		if lane.Price == nil {
			continue
		}
		for variable, key := range priceMonitorExpressionLaneKeys {
			if key == lane.Key {
				prices[variable] = *lane.Price
				usedVars[variable] = true
				quoted[variable] = true
				break
			}
		}
	}
	if len(quoted) == 0 {
		return nil, nil
	}
	return &billingexpr.StandardAnalysis{
		SchemaVersion: 1,
		UsedVars:      usedVars,
		Segments:      []billingexpr.StandardSegment{{Min: 0, Prices: prices}},
	}, quoted
}

func priceMonitorStandardFromTiers(tiers []PriceMonitorPriceTier) *billingexpr.StandardAnalysis {
	if len(tiers) == 0 {
		return nil
	}
	segments := make([]billingexpr.StandardSegment, 0, len(tiers))
	usedVars := map[string]bool{"p": true, "c": true}
	var currentMin int64
	allConditionless := true
	for _, tier := range tiers {
		if tier.ConditionVariable != "" || tier.MinContext > 0 || tier.MaxContext != nil {
			allConditionless = false
			break
		}
	}
	for i, tier := range tiers {
		prices := map[string]float64{"p": tier.Input, "c": tier.Output}
		for _, lane := range tier.Lanes {
			if lane.Price == nil {
				continue
			}
			for variable, key := range priceMonitorExpressionLaneKeys {
				if key == lane.Key {
					prices[variable] = *lane.Price
					usedVars[variable] = true
					break
				}
			}
		}
		if tier.ConditionVariable != "" && tier.ConditionVariable != "len" {
			return nil
		}
		seg := billingexpr.StandardSegment{Min: currentMin, Prices: prices}
		if allConditionless && len(tiers) > 1 {
			seg.Min = int64(i)
			if i < len(tiers)-1 {
				upper := int64(i)
				seg.Max = &upper
			}
		} else if tier.MinContext > 0 || tier.MaxContext != nil {
			seg.Min = tier.MinContext
			if tier.MaxContext != nil {
				v := *tier.MaxContext
				seg.Max = &v
			}
		} else if tier.ConditionVariable == "len" && tier.ConditionValue != nil {
			boundary := int64(math.Floor(*tier.ConditionValue))
			switch tier.ConditionOperator {
			case "<=":
				seg.Max = &boundary
				currentMin = boundary + 1
			case "<":
				upper := int64(math.Ceil(*tier.ConditionValue)) - 1
				seg.Max = &upper
				currentMin = upper + 1
			case ">":
				seg.Min = boundary + 1
			case ">=":
				seg.Min = int64(math.Ceil(*tier.ConditionValue))
			default:
				return nil
			}
		} else if i == len(tiers)-1 {
			seg.Max = nil
		}
		segments = append(segments, seg)
	}
	sort.Slice(segments, func(i, j int) bool { return segments[i].Min < segments[j].Min })
	if len(segments) == 0 || segments[0].Min != 0 || segments[len(segments)-1].Max != nil {
		return nil
	}
	for i := 0; i < len(segments)-1; i++ {
		if segments[i].Max == nil || segments[i+1].Min != *segments[i].Max+1 {
			return nil
		}
	}
	return &billingexpr.StandardAnalysis{SchemaVersion: 1, UsedVars: usedVars, Segments: segments}
}

func priceMonitorScaleStandard(analysis *billingexpr.StandardAnalysis, multiplier float64) *billingexpr.StandardAnalysis {
	if analysis == nil {
		return nil
	}
	scaled := &billingexpr.StandardAnalysis{
		SchemaVersion: analysis.SchemaVersion,
		UsedVars:      make(map[string]bool, len(analysis.UsedVars)),
		Segments:      make([]billingexpr.StandardSegment, len(analysis.Segments)),
	}
	for k, v := range analysis.UsedVars {
		scaled.UsedVars[k] = v
	}
	for i, seg := range analysis.Segments {
		segCopy := seg
		if seg.Max != nil {
			v := *seg.Max
			segCopy.Max = &v
		}
		segCopy.Prices = make(map[string]float64, len(seg.Prices))
		for k, v := range seg.Prices {
			segCopy.Prices[k] = v * multiplier
		}
		scaled.Segments[i] = segCopy
	}
	return scaled
}

func priceMonitorBranchQuote(branch billingexpr.DynamicBranch, multiplier float64, cell PriceMonitorPriceCell) priceMonitorQuote {
	if branch.Kind == "request" && branch.FixedPrice != nil {
		value := *branch.FixedPrice * multiplier
		return priceMonitorQuote{
			Kind:         priceMonitorQuoteRequest,
			RequestPrice: &value,
			Cell:         cell,
		}
	}
	if branch.Kind == "token" && branch.Standard != nil {
		return priceMonitorQuote{
			Kind:        priceMonitorQuoteToken,
			Standard:    priceMonitorScaleStandard(branch.Standard, multiplier),
			IsTokenExpr: true,
			Cell:        cell,
		}
	}
	return priceMonitorQuote{Kind: priceMonitorQuoteDynamicUnknown, Cell: cell}
}

func priceMonitorTokenVarToLossKey(variable string) string {
	switch variable {
	case "p":
		return priceMonitorLossLineInput
	case "c":
		return priceMonitorLossLineOutput
	default:
		if key, ok := priceMonitorExpressionLaneKeys[variable]; ok {
			return key
		}
		return variable
	}
}

type priceMonitorLossEvaluation struct {
	Lines               []PriceMonitorLossLine
	Violations          []priceMonitorFloorViolation
	MeasuredFactor      *float64
	HasZeroPlatformLoss bool
	Comparable          bool
	Complete            bool
}

func (e *priceMonitorLossEvaluation) hasLoss() bool {
	return len(e.Lines) > 0 || len(e.Violations) > 0 || e.HasZeroPlatformLoss
}

// evaluatePriceMonitorQuotesLoss runs the unified loss check for both matrix
// loss_risk verdicts and pre-save preview_price validation.
func evaluatePriceMonitorQuotesLoss(modelName string, platform, source priceMonitorQuote, sellFactor, costFactor float64, binding string) priceMonitorLossEvaluation {
	if sellFactor <= 0 || costFactor < 0 || math.IsNaN(sellFactor) || math.IsInf(sellFactor, 0) || math.IsNaN(costFactor) || math.IsInf(costFactor, 0) {
		return priceMonitorLossEvaluation{}
	}
	if platform.Kind == priceMonitorQuoteUnavailable || source.Kind == priceMonitorQuoteUnavailable {
		return priceMonitorLossEvaluation{}
	}

	// Static vs Static.
	if (platform.Kind == priceMonitorQuoteRequest || platform.Kind == priceMonitorQuoteToken) &&
		(source.Kind == priceMonitorQuoteRequest || source.Kind == priceMonitorQuoteToken) {
		return evaluateStaticQuoteLoss(modelName, platform, source, sellFactor, costFactor, binding, "")
	}

	// Dynamic envelope (platform) vs Static (source): check platform worst-case low price.
	if platform.Kind == priceMonitorQuoteDynamic && (source.Kind == priceMonitorQuoteToken || source.Kind == priceMonitorQuoteRequest) {
		agg := priceMonitorLossEvaluation{Complete: false}
		for _, branch := range platform.Envelope.Branches {
			if !branch.BoundsProven {
				continue
			}
			branchQuote := priceMonitorBranchQuote(branch, branch.MinMultiplier, platform.Cell)
			res := evaluateStaticQuoteLoss(modelName, branchQuote, source, sellFactor, costFactor, binding, branch.MinLabel)
			agg.merge(res)
		}
		agg.Complete = false
		return agg
	}

	// Static (platform) vs Dynamic envelope (source): check source worst-case high cost.
	if (platform.Kind == priceMonitorQuoteToken || platform.Kind == priceMonitorQuoteRequest) && source.Kind == priceMonitorQuoteDynamic {
		agg := priceMonitorLossEvaluation{Complete: false}
		for _, branch := range source.Envelope.Branches {
			if !branch.BoundsProven {
				continue
			}
			branchQuote := priceMonitorBranchQuote(branch, branch.MaxMultiplier, source.Cell)
			res := evaluateStaticQuoteLoss(modelName, platform, branchQuote, sellFactor, costFactor, binding, branch.MaxLabel)
			agg.merge(res)
		}
		agg.Complete = false
		return agg
	}

	// Dynamic vs Dynamic.
	if platform.Kind == priceMonitorQuoteDynamic && source.Kind == priceMonitorQuoteDynamic &&
		platform.Envelope.TimeOnly && source.Envelope.TimeOnly {
		agg := priceMonitorLossEvaluation{Complete: false}
		samples := mergeDynamicTimeSamples(platform.Envelope.TimeSamples, source.Envelope.TimeSamples)
		for _, sample := range samples {
			pBranch, pErr := platform.Envelope.ResolveAt(sample.At)
			sBranch, sErr := source.Envelope.ResolveAt(sample.At)
			if pErr != nil || sErr != nil {
				continue
			}
			label := sample.Label
			if pBranch.Name != "" && pBranch.Name == sBranch.Name {
				label = pBranch.Name
			} else if pBranch.Name != "" && sBranch.Name != "" {
				label = pBranch.Name + "/" + sBranch.Name
			}
			res := evaluateStaticQuoteLoss(
				modelName,
				priceMonitorBranchQuote(pBranch, 1, platform.Cell),
				priceMonitorBranchQuote(sBranch, 1, source.Cell),
				sellFactor,
				costFactor,
				binding,
				label,
			)
			agg.merge(res)
		}
		agg.Complete = false
		return agg
	}

	// Identical dynamic expression text with inverted sell/cost factor is guaranteed
	// to lose money on every positive-cost request. The shared multiplier cancels,
	// so the base coefficients are a real below-floor confirmation, not an unknown.
	pExpr := strings.TrimSpace(platform.Cell.Expr)
	sExpr := strings.TrimSpace(source.Cell.Expr)
	if pExpr != "" && pExpr == sExpr && costFactor > sellFactor && !nearlyEqual(costFactor, sellFactor) {
		factor := costFactor
		agg := priceMonitorLossEvaluation{MeasuredFactor: &factor, Comparable: true, Complete: false}
		if platform.Envelope != nil && source.Envelope != nil {
			for _, branch := range platform.Envelope.Branches {
				res := evaluateStaticQuoteLoss(
					modelName,
					priceMonitorBranchQuote(branch, 1, platform.Cell),
					priceMonitorBranchQuote(branch, 1, source.Cell),
					sellFactor,
					costFactor,
					binding,
					branch.Name,
				)
				agg.merge(res)
			}
		}
		if len(agg.Violations) == 0 && !agg.HasZeroPlatformLoss {
			agg.Violations = []priceMonitorFloorViolation{{
				Model:     modelName,
				Field:     "billing_expr",
				Value:     1,
				Floor:     costFactor / sellFactor,
				Binding:   binding,
				Submitted: true,
			}}
			agg.Lines = []PriceMonitorLossLine{{
				Key:  priceMonitorLossLinePrice,
				Cost: costFactor,
				Sell: sellFactor,
			}}
		}
		agg.Complete = false
		return agg
	}

	return priceMonitorLossEvaluation{}
}

func evaluateStaticQuoteLoss(modelName string, platform, source priceMonitorQuote, sellFactor, costFactor float64, binding, scenario string) priceMonitorLossEvaluation {
	if platform.Kind == priceMonitorQuoteRequest && source.Kind == priceMonitorQuoteRequest && platform.RequestPrice != nil && source.RequestPrice != nil {
		pVal := *platform.RequestPrice
		sVal := *source.RequestPrice
		sell := pVal * sellFactor
		cost := sVal * costFactor
		res := priceMonitorLossEvaluation{Comparable: true, Complete: true}
		if pVal > 0 {
			factor := cost / pVal
			res.MeasuredFactor = &factor
		}
		if cost > sell && !nearlyEqual(cost, sell) {
			if pVal <= 0 {
				res.HasZeroPlatformLoss = true
				res.MeasuredFactor = nil
			}
			field := "model_price"
			if scenario != "" {
				field += "@" + scenario
			}
			res.Lines = []PriceMonitorLossLine{{
				Key:      priceMonitorLossLinePrice,
				Scenario: scenario,
				Cost:     cost,
				Sell:     sell,
			}}
			res.Violations = []priceMonitorFloorViolation{{
				Model:     modelName,
				Field:     field,
				Value:     pVal,
				Floor:     cost / sellFactor,
				Binding:   binding,
				Submitted: true,
			}}
		}
		return res
	}

	if platform.Kind != priceMonitorQuoteToken || source.Kind != priceMonitorQuoteToken || platform.Standard == nil || source.Standard == nil {
		return priceMonitorLossEvaluation{}
	}

	res := priceMonitorLossEvaluation{Complete: true}
	var maxFactor *float64
	comparedAny := false
	for _, a := range platform.Standard.Segments {
		for bIdx, b := range source.Standard.Segments {
			start := max(a.Min, b.Min)
			if (a.Max != nil && start > *a.Max) || (b.Max != nil && start > *b.Max) {
				continue
			}
			leftEff := platform.Standard.EffectivePrices(a)
			rightEff := source.Standard.EffectivePrices(b)
			var tierIdx *int
			if len(source.Cell.Tiers) == len(source.Standard.Segments) && len(source.Cell.Tiers) > 0 && a.Min == b.Min && optionalInt64Equal(a.Max, b.Max) {
				idx := bIdx
				tierIdx = &idx
			}
			for _, variable := range priceMonitorOrderedTokenVars {
				leftQuoted := platform.hasTokenVar(variable)
				rightQuoted := source.hasTokenVar(variable)
				if !leftQuoted && !rightQuoted {
					continue
				}
				if !leftQuoted || !rightQuoted {
					res.Complete = false
					continue
				}
				// Skip sub-variables neither side explicitly mentions: their effective
				// prices fall back identically to p/c, which are already compared above,
				// avoiding duplicate loss lines for unused media/cache lanes.
				if variable != "p" && variable != "c" && !platform.Standard.UsedVars[variable] && !source.Standard.UsedVars[variable] {
					continue
				}
				pVal, okL := leftEff[variable]
				sVal, okR := rightEff[variable]
				if !okL || !okR {
					res.Complete = false
					continue
				}
				comparedAny = true
				sell := pVal * sellFactor
				cost := sVal * costFactor
				if pVal > 0 {
					factor := cost / pVal
					if maxFactor == nil || factor > *maxFactor {
						v := factor
						maxFactor = &v
					}
				}
				if cost > sell && !nearlyEqual(cost, sell) {
					if pVal <= 0 {
						res.HasZeroPlatformLoss = true
					}
					lineScenario := scenario
					if tierIdx == nil && start > 0 {
						rangeTag := fmt.Sprintf(">%s", formatCommasInt64(start-1))
						if lineScenario == "" {
							lineScenario = rangeTag
						} else {
							lineScenario = rangeTag + " · " + lineScenario
						}
					}
					res.Lines = append(res.Lines, PriceMonitorLossLine{
						Tier:     tierIdx,
						Key:      priceMonitorTokenVarToLossKey(variable),
						Scenario: lineScenario,
						Cost:     cost,
						Sell:     sell,
					})
					field := strconv.FormatInt(start, 10) + ":" + variable
					if scenario != "" {
						field += "@" + scenario
					}
					res.Violations = append(res.Violations, priceMonitorFloorViolation{
						Model:     modelName,
						Field:     field,
						Value:     pVal,
						Floor:     cost / sellFactor,
						Binding:   binding,
						Submitted: true,
					})
				}
			}
		}
	}
	res.Comparable = comparedAny
	if !res.HasZeroPlatformLoss {
		res.MeasuredFactor = maxFactor
	}
	return res
}

func (e *priceMonitorLossEvaluation) merge(other priceMonitorLossEvaluation) {
	if other.Comparable {
		e.Comparable = true
	}
	if other.HasZeroPlatformLoss {
		e.HasZeroPlatformLoss = true
		e.MeasuredFactor = nil
	} else if !e.HasZeroPlatformLoss && other.MeasuredFactor != nil {
		if e.MeasuredFactor == nil || *other.MeasuredFactor > *e.MeasuredFactor {
			v := *other.MeasuredFactor
			e.MeasuredFactor = &v
		}
	}
	for _, line := range other.Lines {
		merged := false
		for i := range e.Lines {
			if optionalIntEqual(e.Lines[i].Tier, line.Tier) && e.Lines[i].Key == line.Key && e.Lines[i].Scenario == line.Scenario {
				// Keep the worst margin (largest cost - sell).
				if line.Cost-line.Sell > e.Lines[i].Cost-e.Lines[i].Sell {
					e.Lines[i] = line
				}
				merged = true
				break
			}
		}
		if !merged {
			e.Lines = append(e.Lines, line)
		}
	}
	for _, violation := range other.Violations {
		merged := false
		for i := range e.Violations {
			if e.Violations[i].Field == violation.Field && e.Violations[i].Binding == violation.Binding {
				if violation.Floor-violation.Value > e.Violations[i].Floor-e.Violations[i].Value {
					e.Violations[i] = violation
				}
				merged = true
				break
			}
		}
		if !merged {
			e.Violations = append(e.Violations, violation)
		}
	}
}

func mergeDynamicTimeSamples(a, b []billingexpr.DynamicTimeSample) []billingexpr.DynamicTimeSample {
	seen := make(map[int64]bool, len(a)+len(b))
	out := make([]billingexpr.DynamicTimeSample, 0, min(64, len(a)+len(b)))
	for _, list := range [][]billingexpr.DynamicTimeSample{a, b} {
		for _, sample := range list {
			if len(out) >= 64 {
				return out
			}
			unix := sample.At.Unix()
			if seen[unix] {
				continue
			}
			seen[unix] = true
			out = append(out, sample)
		}
	}
	return out
}

func optionalInt64Equal(a, b *int64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func optionalIntEqual(a, b *int) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func formatCommasInt64(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// priceMonitorQuotesStaticHigher reports whether any comparable static price
// dimension of source is strictly more expensive than platform.
func priceMonitorQuotesStaticHigher(platform, source priceMonitorQuote) bool {
	if platform.Kind == priceMonitorQuoteRequest && source.Kind == priceMonitorQuoteRequest && platform.RequestPrice != nil && source.RequestPrice != nil {
		return *source.RequestPrice > *platform.RequestPrice && !nearlyEqual(*source.RequestPrice, *platform.RequestPrice)
	}
	if platform.Kind != priceMonitorQuoteToken || source.Kind != priceMonitorQuoteToken || platform.Standard == nil || source.Standard == nil {
		return false
	}
	for _, a := range platform.Standard.Segments {
		for _, b := range source.Standard.Segments {
			start := max(a.Min, b.Min)
			if (a.Max != nil && start > *a.Max) || (b.Max != nil && start > *b.Max) {
				continue
			}
			leftEff := platform.Standard.EffectivePrices(a)
			rightEff := source.Standard.EffectivePrices(b)
			for _, variable := range priceMonitorOrderedTokenVars {
				if !platform.hasTokenVar(variable) || !source.hasTokenVar(variable) {
					continue
				}
				pVal, okL := leftEff[variable]
				sVal, okR := rightEff[variable]
				if okL && okR && sVal > pVal && !nearlyEqual(sVal, pVal) {
					return true
				}
			}
		}
	}
	return false
}
