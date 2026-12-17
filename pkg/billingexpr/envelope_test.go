package billingexpr

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestAnalyzeFixedRequest(t *testing.T) {
	amount, ok := AnalyzeFixedRequest(`tier("request", fixed(0.05))`)
	require.True(t, ok)
	require.InDelta(t, 0.05, amount, 1e-12)

	amount, ok = AnalyzeFixedRequest(`v1:tier("request", fixed(0))`)
	require.True(t, ok)
	require.InDelta(t, 0, amount, 1e-12)

	for _, expr := range []string{
		``,
		`p * 2 + c * 4`,
		`tier("image", fixed(0.04)) * image_count`,
		`(tier("request", fixed(0.05))) * (header("x-tier") == "fast" ? 2 : 1)`,
		`hour("UTC") < 8 ? tier("a", fixed(0.01)) : tier("b", fixed(0.02))`,
		`tier("request", fixed(-1))`,
		`v2:tier("request", fixed(0.05))`,
		`tier("request", fixed(0.05)) ||| when(true) * 2`,
	} {
		_, ok = AnalyzeFixedRequest(expr)
		require.False(t, ok, expr)
	}
}

func TestAnalyzeDynamicEnvelope_MultiplierRules(t *testing.T) {
	source := `(len <= 200000 ? tier("standard", p * 3 + c * 15 + cr * 0.3) : tier("long", p * 6 + c * 22.5 + cr * 0.6)) * (param("service_tier") == "flex" ? 0.5 : 1) * (header("x-priority") == "high" ? 1.5 : 1)`
	env, err := AnalyzeDynamicEnvelope(source)
	require.NoError(t, err)
	require.Equal(t, "token", env.Kind)
	require.False(t, env.TimeOnly)
	require.Len(t, env.Branches, 1)

	branch := env.Branches[0]
	require.Equal(t, "token", branch.Kind)
	require.NotNil(t, branch.Standard)
	require.Len(t, branch.Standard.Segments, 2)
	require.True(t, branch.BoundsProven)
	require.InDelta(t, 0.5, branch.MinMultiplier, 1e-12)
	require.InDelta(t, 1.5, branch.MaxMultiplier, 1e-12)
	require.Equal(t, "×0.5", branch.MinLabel)
	require.Equal(t, "×1.5", branch.MaxLabel)

	// Must not pollute the relay global compilation cache.
	cacheMu.RLock()
	_, cached := cache[ExprHashString(source)]
	cacheMu.RUnlock()
	require.False(t, cached)
}

func TestAnalyzeDynamicEnvelope_FixedWithMultiplier(t *testing.T) {
	source := `(tier("request", fixed(0.1))) * (header("x-discount") == "vip" ? 0.5 : 1)`
	env, err := AnalyzeDynamicEnvelope(source)
	require.NoError(t, err)
	require.Equal(t, "request", env.Kind)
	require.Len(t, env.Branches, 1)
	require.NotNil(t, env.Branches[0].FixedPrice)
	require.InDelta(t, 0.1, *env.Branches[0].FixedPrice, 1e-12)
	require.True(t, env.Branches[0].BoundsProven)
	require.InDelta(t, 0.5, env.Branches[0].MinMultiplier, 1e-12)
	require.InDelta(t, 1.0, env.Branches[0].MaxMultiplier, 1e-12)
}

func TestAnalyzeDynamicEnvelope_CorrelatedMultipliersStayReachable(t *testing.T) {
	source := `(tier("base", p * 2 + c * 4)) * (param("x") == "a" ? 0.5 : 1) * (param("x") == "a" ? 2 : 1)`
	env, err := AnalyzeDynamicEnvelope(source)
	require.NoError(t, err)
	require.Len(t, env.Branches, 1)
	branch := env.Branches[0]
	require.True(t, branch.BoundsProven)
	require.InDelta(t, 1, branch.MinMultiplier, 1e-12)
	require.InDelta(t, 1, branch.MaxMultiplier, 1e-12)
	require.NotContains(t, branch.MinLabel, "×0.5")
	require.NotContains(t, branch.MaxLabel, "×2")

	// The same probe with different conditions cannot be proven by a product.
	overlap := `(tier("base", p * 2 + c * 4)) * (param("x") == "a" ? 0.5 : 1) * (param("x") == "b" ? 2 : 1)`
	env, err = AnalyzeDynamicEnvelope(overlap)
	require.NoError(t, err)
	require.Len(t, env.Branches, 1)
	require.False(t, env.Branches[0].BoundsProven)
	require.InDelta(t, 1, env.Branches[0].MinMultiplier, 1e-12)
	require.InDelta(t, 1, env.Branches[0].MaxMultiplier, 1e-12)
}

func TestAnalyzeDynamicEnvelope_SamplesMonthEndDays(t *testing.T) {
	source := `day("UTC") >= 29 ? tier("month_end", p * 1) : tier("normal", p * 5)`
	env, err := AnalyzeDynamicEnvelope(source)
	require.NoError(t, err)
	require.True(t, env.TimeOnly)
	sawLate := false
	for _, sample := range env.TimeSamples {
		if sample.At.Day() >= 29 {
			sawLate = true
		}
		require.NotEqual(t, time.March, sample.At.Month(), "an invalid calendar day must not roll into March")
	}
	require.True(t, sawLate)

	// June has no 31st, so a bare day==31 constraint needs a 31-day month.
	endOfMonth := `day("UTC") == 31 ? tier("end", p * 1) : tier("normal", p * 5)`
	env, err = AnalyzeDynamicEnvelope(endOfMonth)
	require.NoError(t, err)
	saw31 := false
	for _, sample := range env.TimeSamples {
		require.NotEqual(t, time.March, sample.At.Month())
		if sample.At.Day() == 31 {
			saw31 = true
			require.Equal(t, 31, sample.At.UTC().Day())
		}
	}
	require.True(t, saw31)
	resolved, err := env.ResolveAt(time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	require.Equal(t, "end", resolved.Name)
	require.True(t, resolved.BoundsProven)
	require.InDelta(t, 1, resolved.Standard.Segments[0].Prices["p"], 1e-12)
}

func TestAnalyzeDynamicEnvelope_TimeBranchesAndMatchedEvaluation(t *testing.T) {
	deepSeek := `weekday("Asia/Shanghai") >= 1 && weekday("Asia/Shanghai") <= 5 && ((hour("Asia/Shanghai") >= 9 && hour("Asia/Shanghai") < 12) || (hour("Asia/Shanghai") >= 14 && hour("Asia/Shanghai") < 18)) ? tier("peak", p * 1.32 + cr * 0.044 + c * 3.96) : tier("off_peak", p * 0.66 + cr * 0.022 + c * 1.98)`
	env, err := AnalyzeDynamicEnvelope(deepSeek)
	require.NoError(t, err)
	require.Equal(t, "token", env.Kind)
	require.True(t, env.TimeOnly)
	require.Len(t, env.Branches, 2)
	require.NotEmpty(t, env.TimeSamples)

	shanghai, err := time.LoadLocation("Asia/Shanghai")
	require.NoError(t, err)

	peakAt := time.Date(2026, 12, 14, 10, 0, 0, 0, shanghai) // Monday 10:00
	peakBranch, err := env.ResolveAt(peakAt)
	require.NoError(t, err)
	require.Equal(t, "peak", peakBranch.Name)
	require.InDelta(t, 1.32, peakBranch.Standard.Segments[0].Prices["p"], 1e-12)

	lunchAt := time.Date(2026, 12, 14, 12, 30, 0, 0, shanghai) // Monday 12:30
	offPeakBranch, err := env.ResolveAt(lunchAt)
	require.NoError(t, err)
	require.Equal(t, "off_peak", offPeakBranch.Name)
	require.InDelta(t, 0.66, offPeakBranch.Standard.Segments[0].Prices["p"], 1e-12)

	weekendAt := time.Date(2026, 12, 19, 10, 0, 0, 0, shanghai) // Saturday 10:00
	weekendBranch, err := env.ResolveAt(weekendAt)
	require.NoError(t, err)
	require.Equal(t, "off_peak", weekendBranch.Name)

	// Extracted samples must witness both peak and off_peak branches.
	seen := map[string]bool{}
	for _, sample := range env.TimeSamples {
		resolved, resolveErr := env.ResolveAt(sample.At)
		require.NoError(t, resolveErr)
		seen[resolved.Name] = true
	}
	require.True(t, seen["peak"])
	require.True(t, seen["off_peak"])
}

func TestAnalyzeDynamicEnvelope_RejectsUnsupported(t *testing.T) {
	for _, expr := range []string{
		``,
		`tier("image", fixed(0.04)) * image_count`,
		`p * 2 + c * 4`, // static standard is handled by AnalyzeStandard, not dynamic envelope
		`tier("request", fixed(0.05))`,
		`u("seconds") * 0.1`,
		`p * 2 + 5`,
		`v2:(p * 2) * (hour("UTC") < 8 ? 0.5 : 1)`,
		`tier("a", p * 2) ||| when(true) * 0.5`,
	} {
		_, err := AnalyzeDynamicEnvelope(expr)
		require.Error(t, err, expr)
	}
}
