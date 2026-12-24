package controller

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func ensureCostMonitorTestDB(t *testing.T) {
	t.Helper()
	database := model.DB
	if database == nil {
		database = setupModelListControllerTestDB(t)
	}
	require.NoError(t, database.AutoMigrate(&model.ChannelCostMonitor{}, &model.ChannelCostConfig{}))
}

func TestEnabledChannelKeysSingleKeyIgnoresStaleMultiKeyStatus(t *testing.T) {
	channel := &model.Channel{
		Key: "sk-single",
		ChannelInfo: model.ChannelInfo{
			IsMultiKey:         false,
			MultiKeyStatusList: map[int]int{0: common.ChannelStatusManuallyDisabled},
		},
	}
	keys := enabledChannelKeys(channel)
	require.Len(t, keys, 1)
	assert.Equal(t, indexedChannelKey{index: 0, key: "sk-single"}, keys[0])
	assert.Equal(t, []string{"sk-single"}, priceMonitorEnabledKeys(channel))

	channel.ChannelInfo.IsMultiKey = true
	channel.Key = "sk-disabled\nsk-enabled"
	keys = enabledChannelKeys(channel)
	require.Len(t, keys, 1)
	assert.Equal(t, indexedChannelKey{index: 1, key: "sk-enabled"}, keys[0])
}

func TestNormalizeUpstreamAPIBaseURLStripsV1(t *testing.T) {
	assert.Equal(t, "https://up.example", normalizeUpstreamAPIBaseURL("https://up.example/v1"))
	assert.Equal(t, "https://up.example", normalizeUpstreamAPIBaseURL(" https://up.example/v1/ "))
	assert.Equal(t, "https://up.example/api", normalizeUpstreamAPIBaseURL("https://up.example/api/v1/"))
	assert.Equal(t, "https://up.example", normalizeUpstreamAPIBaseURL("https://up.example/"))

	api := &fakeNewAPI{tokens: map[string]string{"abc123456789": "vip"}, groups: testUserGroups}
	newAPIChannel := officialTestChannel(1, api.server(t).URL+"/v1/", "sk-abc123456789")
	collector := newUpstreamRatioCollector(2*time.Second, nil)
	obs := collector.collectNewAPI(context.Background(), newAPIChannel, upstreamRatioRotationState{})
	require.True(t, obs.ok, obs.reason)
	assert.Equal(t, 0.8, obs.ratio)

	subAPI := &fakeSub2API{billing: map[string]string{"sk-sub": sub2apiBilling(1.2, 1.2, "")}}
	subChannel := sub2apiChannel(2, subAPI.server(t).URL+"/v1", "sk-sub")
	subObs := collector.collectSub2API(context.Background(), subChannel, upstreamRatioRotationState{}, priceMonitorSub2APIRatioLimit)
	require.True(t, subObs.ok, subObs.reason)
	assert.Equal(t, 1.2, subObs.ratio)
}

func TestNewAPICollectorSearchRotationCoversCollidingKeys(t *testing.T) {
	tokens := map[string]string{}
	keys := ""
	// All 6 keys share the same 4-char prefix and 4-char suffix so masking collides and forces /api/token/search.
	for index := range 6 {
		key := fmt.Sprintf("pref-mid%02d-suff", index)
		keys += "sk-" + key + "\n"
		group := "default"
		if index == 5 {
			group = "svip"
		}
		tokens[key] = group
	}
	api := &fakeNewAPI{tokens: tokens, groups: testUserGroups}
	channel := officialTestChannel(1, api.server(t).URL, keys)
	monitor := &model.ChannelCostMonitor{ChannelId: channel.Id, Platform: model.ChannelCostMonitorPlatformNewAPI}
	collector := newChannelCostMonitorCollector()

	first := collector.collect(context.Background(), monitor, channel)
	require.Empty(t, first.reason)
	assert.Equal(t, 1.0, first.ratio)
	assert.Equal(t, 5, api.searchCalls, "at most 5 searches per round")

	monitor.Observation = first.observation
	monitor.BaselineFingerprint = priceMonitorRatioSourceFingerprint(channel)
	second := collector.collect(context.Background(), monitor, channel)
	require.Empty(t, second.reason)
	assert.Equal(t, 1.5, second.ratio, "rotation reaches the 6th colliding key on round 2")
	var detail channelCostMonitorObservation
	require.NoError(t, common.UnmarshalJsonStr(second.observation, &detail))
	assert.Len(t, detail.Keys, 6)
}

func TestCollectorPartialKeyFailureDoesNotBlockValidKeys(t *testing.T) {
	t.Run("NewAPI cost monitor succeeds when one key is deleted upstream and another is valid", func(t *testing.T) {
		api := &fakeNewAPI{
			tokens: map[string]string{"valid-key-0001": "svip"},
			groups: testUserGroups,
		}
		channel := officialTestChannel(1, api.server(t).URL, "sk-deleted-key-00\nsk-valid-key-0001")
		monitor := &model.ChannelCostMonitor{ChannelId: channel.Id, Platform: model.ChannelCostMonitorPlatformNewAPI}
		got := newChannelCostMonitorCollector().collect(context.Background(), monitor, channel)
		require.Empty(t, got.reason, "a deleted key must not block ratio collection from valid keys")
		assert.Equal(t, 1.5, got.ratio)
		var detail channelCostMonitorObservation
		require.NoError(t, common.UnmarshalJsonStr(got.observation, &detail))
		require.Len(t, detail.Keys, 2)
		assert.Equal(t, priceMonitorRatioReasonKeyNotInAccount, detail.Keys[0].Reason)
		require.NotNil(t, detail.Keys[1].Ratio)
		assert.Equal(t, 1.5, *detail.Keys[1].Ratio)
	})

	t.Run("Sub2API cost monitor succeeds when one key is 401 and another is valid", func(t *testing.T) {
		isolateSub2APIKeyLimiter(t, time.Now)
		api := &fakeSub2API{billing: map[string]string{"sk-good": sub2apiBilling(2.0, 2.0, "")}}
		channel := sub2apiChannel(2, api.server(t).URL, "sk-revoked\nsk-good")
		monitor := &model.ChannelCostMonitor{ChannelId: channel.Id, Platform: model.ChannelCostMonitorPlatformSub2API}
		got := newChannelCostMonitorCollector().collect(context.Background(), monitor, channel)
		require.Empty(t, got.reason, "a revoked key must not block Sub2API ratio collection or trip")
		assert.Equal(t, 2.0, got.ratio)
		var detail channelCostMonitorObservation
		require.NoError(t, common.UnmarshalJsonStr(got.observation, &detail))
		require.Len(t, detail.Keys, 2)
		assert.Equal(t, priceMonitorRatioReasonRejected, detail.Keys[0].Reason)
		require.NotNil(t, detail.Keys[1].Ratio)
		assert.Equal(t, 2.0, *detail.Keys[1].Ratio)
	})
}

func TestPriceMonitorSub2APIRotatesBeyondFiveKeys(t *testing.T) {
	isolateSub2APIKeyLimiter(t, time.Now)
	billing := map[string]string{}
	keys := ""
	for index := range 6 {
		key := fmt.Sprintf("sk-rot-%d", index)
		keys += key + "\n"
		ratio := 1.0
		if index == 5 {
			ratio = 2.5
		}
		billing[key] = sub2apiBilling(ratio, ratio, "")
	}
	api := &fakeSub2API{billing: billing}
	channel := sub2apiChannel(1, api.server(t).URL, keys)
	names := sourceNamesFor(channel)
	now := time.Unix(1_800_000_000, 0)

	fetcher := newPriceMonitorUpstreamRatioFetcher(2*time.Second, nil)
	first := resolvePriceMonitorUpstreamRatios(context.Background(), []*model.Channel{channel}, names, nil, costTestSetting(0), now, fetcher)
	require.NotNil(t, first["1"].UpstreamRatio)
	assert.Equal(t, 1.0, *first["1"].UpstreamRatio)
	assert.Equal(t, 5, first["1"].NextKeyCursor)

	// Next refresh rotates to key #6 and picks up 2.5.
	second := resolvePriceMonitorUpstreamRatios(context.Background(), []*model.Channel{channel}, names, first, costTestSetting(0), now.Add(7*time.Hour), newPriceMonitorUpstreamRatioFetcher(2*time.Second, nil))
	require.NotNil(t, second["1"].UpstreamRatio)
	assert.Equal(t, 2.5, *second["1"].UpstreamRatio)

	// External channel cost list strips internal rotation fields.
	origCostRatio := priceMonitorRefreshCostRatio
	origConfigured := priceMonitorRefreshConfigured
	t.Cleanup(func() {
		priceMonitorRefreshCostRatio = origCostRatio
		priceMonitorRefreshConfigured = origConfigured
	})
	priceMonitorRefreshCostRatio = func(int) float64 { return 1 }
	priceMonitorRefreshConfigured = func() map[int]bool { return map[int]bool{1: true} }
	listed := priceMonitorChannelCostList(PriceMonitorSnapshot{ChannelCosts: second})
	require.Len(t, listed, 1)
	assert.Zero(t, listed[0].NextKeyCursor)
	assert.Empty(t, listed[0].KeyObservations)
	assert.Empty(t, listed[0].SourceFingerprint)
}

func TestUpstreamRatioInvalidValuesRejectedAndSnapshotMarshals(t *testing.T) {
	_, _, _, _, valid := sub2apiRatioBreakdown(sub2apiKeyBilling{
		ResolvedRateMultiplier: math.NaN(),
	})
	assert.False(t, valid)

	nanPeak := math.NaN()
	_, _, _, _, valid = sub2apiRatioBreakdown(sub2apiKeyBilling{
		ResolvedRateMultiplier: 1.0,
		PeakRateEnabled:        true,
		PeakRateMultiplier:     &nanPeak,
	})
	assert.False(t, valid)

	negPeak := -0.5
	_, _, _, _, valid = sub2apiRatioBreakdown(sub2apiKeyBilling{
		ResolvedRateMultiplier: 1.0,
		PeakRateEnabled:        true,
		PeakRateMultiplier:     &negPeak,
	})
	assert.False(t, valid)

	_, ok := priceMonitorLogItemRatio(map[string]any{"user_group_ratio": math.NaN(), "group_ratio": math.Inf(1)})
	assert.False(t, ok)

	cost := PriceMonitorChannelCost{ChannelId: 1}
	applyPriceMonitorRatioObservation(&cost, priceMonitorRatioObservation{ok: true, ratio: math.NaN()}, time.Unix(1_800_000_000, 0))
	assert.Nil(t, cost.UpstreamRatio)
	assert.Equal(t, priceMonitorRatioReasonUnavailable, cost.Reason)
	_, err := common.Marshal(cost)
	assert.NoError(t, err)
}

func TestSub2APIPeakRatioSplitBetweenCostCheckAndLossFloor(t *testing.T) {
	isolateSub2APIKeyLimiter(t, time.Now)
	api := &fakeSub2API{billing: map[string]string{
		"sk-peak": sub2apiBilling(0.8, 0.8, `"peak_rate_enabled":true,"peak_start":"18:00","peak_end":"23:00","peak_rate_multiplier":2,"timezone":"Asia/Shanghai"`),
	}}
	channel := sub2apiChannel(1, api.server(t).URL, "sk-peak")
	names := sourceNamesFor(channel)
	now := time.Unix(1_800_000_000, 0)

	costs := resolvePriceMonitorUpstreamRatios(context.Background(), []*model.Channel{channel}, names, nil, costTestSetting(0), now, newPriceMonitorUpstreamRatioFetcher(2*time.Second, nil))
	applyPriceMonitorChannelCostStatus(costs, func(int) float64 { return 0.8 }, map[int]bool{1: true})

	cost := costs["1"]
	require.NotNil(t, cost.UpstreamRatio)
	assert.InDelta(t, 0.8, *cost.UpstreamRatio, 1e-9, "cost check aligns with base ratio")
	assert.Equal(t, priceMonitorCostStatusMatch, cost.Status, "cost_ratio 0.8 matches base ratio 0.8 without false cost_low")
	require.NotNil(t, cost.EffectiveUpstreamRatio)
	assert.InDelta(t, 1.6, *cost.EffectiveUpstreamRatio, 1e-9, "effective ratio preserves peak worst case")

	contexts := buildPriceMonitorLossContexts([]*model.Channel{channel}, names, costs)
	ctx := contexts[names[1]]
	require.NotNil(t, ctx.UpstreamRatio)
	assert.InDelta(t, 1.6, *ctx.UpstreamRatio, 1e-9, "loss detection and break-even floor use worst-case peak ratio")
}

func TestChannelCostMonitorAllowsSub2APIOnNonSub2APIChannelType(t *testing.T) {
	ensureCostMonitorTestDB(t)
	isolateSub2APIKeyLimiter(t, time.Now)
	setChannelCostMonitorGlobalEnabledForTest(t, false)
	api := &fakeSub2API{billing: map[string]string{"sk-openai-sub2api": sub2apiBilling(0.9, 0.9, "")}}
	baseURL := api.server(t).URL
	channel := &model.Channel{
		Id:      integrationTestChannelID(),
		Type:    constant.ChannelTypeOpenAI,
		Key:     "sk-openai-sub2api",
		BaseURL: &baseURL,
		Name:    "openai-to-sub2api",
		Status:  common.ChannelStatusEnabled,
		Models:  "gpt-4o",
		Group:   "default",
	}
	require.NoError(t, model.DB.Create(channel).Error)
	t.Cleanup(func() {
		model.DB.Where("channel_id = ?", channel.Id).Delete(&model.ChannelCostMonitor{})
		model.DB.Delete(&model.Channel{}, channel.Id)
	})

	ctx, response := channelCostMonitorCtx(t, "PUT", "/api/channel/:id/cost_monitor", channel.Id, map[string]any{
		"enabled":           true,
		"platform":          model.ChannelCostMonitorPlatformSub2API,
		"threshold_percent": 10,
	})
	UpdateChannelCostMonitor(ctx)
	require.True(t, response().Success, "non-Sub2API channel types may opt into sub2api monitoring")

	monitor, err := model.GetChannelCostMonitor(channel.Id)
	require.NoError(t, err)
	require.NotNil(t, monitor)
	got := newChannelCostMonitorCollector().collect(context.Background(), monitor, channel)
	require.Empty(t, got.reason)
	assert.InDelta(t, 0.9, got.ratio, 1e-9)
}

func TestResolvePriceMonitorUpstreamRatiosReusesFreshCostMonitorAndSyncs(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	channel := sub2apiChannel(7, "https://sub.example", "sk-7")
	fingerprint := priceMonitorRatioSourceFingerprint(channel)
	peak := 2.0
	worst := 1.6
	encodedObs, err := common.Marshal(channelCostMonitorObservation{
		Platform:       model.ChannelCostMonitorPlatformSub2API,
		Ratio:          0.8,
		WorstCaseRatio: &worst,
		PeakMultiplier: &peak,
		PeakWindow:     "18:00-23:00 UTC",
	})
	require.NoError(t, err)
	monitor := &model.ChannelCostMonitor{
		ChannelId:           7,
		Enabled:             true,
		Platform:            model.ChannelCostMonitorPlatformSub2API,
		BaselineFingerprint: fingerprint,
		LastRatio:           0.8,
		LastSuccessAt:       now.Add(-5 * time.Minute).Unix(),
		LastCheckedAt:       now.Add(-5 * time.Minute).Unix(),
		Observation:         string(encodedObs),
	}

	fake := &fakeRatioFetcher{}
	got := resolvePriceMonitorUpstreamRatiosWithMonitors(
		context.Background(),
		[]*model.Channel{channel},
		sourceNamesFor(channel),
		nil,
		map[int]*model.ChannelCostMonitor{7: monitor},
		costTestSetting(0),
		now,
		fake.fetcher(),
	)
	assert.Empty(t, fake.sub2apiCalls, "fresh cost monitor observation avoids duplicate upstream call")
	assert.Empty(t, fake.officialCalls)
	require.NotNil(t, got["7"].UpstreamRatio)
	assert.InDelta(t, 0.8, *got["7"].UpstreamRatio, 1e-9)
	require.NotNil(t, got["7"].EffectiveUpstreamRatio)
	assert.InDelta(t, 1.6, *got["7"].EffectiveUpstreamRatio, 1e-9)
	assert.Equal(t, priceMonitorRatioSourceSub2API, got["7"].RatioSource)

	// Recompute in-place hydrates a newer cost monitor ratio (e.g. jump to 2.0) into an existing snapshot.
	origPricing := priceMonitorRefreshPricingData
	origChannels := priceMonitorRefreshChannels
	origCostRatio := priceMonitorRefreshCostRatio
	origConfigured := priceMonitorRefreshConfigured
	origMonitors := priceMonitorRefreshCostMonitors
	t.Cleanup(func() {
		priceMonitorRefreshPricingData = origPricing
		priceMonitorRefreshChannels = origChannels
		priceMonitorRefreshCostRatio = origCostRatio
		priceMonitorRefreshConfigured = origConfigured
		priceMonitorRefreshCostMonitors = origMonitors
	})
	priceMonitorRefreshPricingData = func() map[string]any {
		return map[string]any{"model_ratio": map[string]any{"gpt-4o": 1.0}}
	}
	priceMonitorRefreshChannels = func() ([]*model.Channel, error) { return []*model.Channel{channel}, nil }
	priceMonitorRefreshCostRatio = func(int) float64 { return 0.8 }
	priceMonitorRefreshConfigured = func() map[int]bool { return map[int]bool{7: true} }
	freshNow := time.Now().Unix()
	newerMonitor := *monitor
	newerMonitor.LastRatio = 2.0
	newerMonitor.LastSuccessAt = freshNow
	newerMonitor.LastCheckedAt = freshNow
	newerMonitor.Observation = `{"platform":"sub2api","ratio":2}`
	priceMonitorRefreshCostMonitors = func([]int) (map[int]*model.ChannelCostMonitor, error) {
		return map[int]*model.ChannelCostMonitor{7: &newerMonitor}, nil
	}

	baseSnapshot := PriceMonitorSnapshot{
		CheckedAt:     freshNow - 600,
		MatrixVersion: priceMonitorMatrixVersion,
		SourceHeaders: []PriceMonitorSourceHeader{
			{Key: priceMonitorPlatformKey, Type: priceMonitorPlatformKey},
			{Key: "sub7(7)", Name: "sub7", Type: priceSourceChannel, ChannelId: 7},
		},
		MatrixItems: []PriceMonitorMatrixItem{
			{
				Model: "gpt-4o",
				Prices: map[string]PriceMonitorPriceCell{
					priceMonitorPlatformKey: {Mode: priceMonitorModeToken, Input: floatPointer(2), Output: floatPointer(2)},
					"sub7(7)":               {Mode: priceMonitorModeToken, Input: floatPointer(2), Output: floatPointer(2)},
				},
			},
		},
		ChannelCosts: map[string]PriceMonitorChannelCost{
			"7": {
				ChannelId:         7,
				SourceKey:         "sub7(7)",
				ChannelName:       "sub7",
				UpstreamRatio:     floatPointer(0.8),
				ObservedAt:        freshNow - 3600,
				SourceFingerprint: fingerprint,
			},
		},
	}

	recomputed, err := recomputePriceMonitorSnapshot(baseSnapshot)
	require.NoError(t, err)
	require.NotNil(t, recomputed.ChannelCosts["7"].UpstreamRatio)
	assert.InDelta(t, 2.0, *recomputed.ChannelCosts["7"].UpstreamRatio, 1e-9)
	assert.Equal(t, priceMonitorCostStatusLow, recomputed.ChannelCosts["7"].Status)
	cell := recomputed.MatrixItems[0].Prices["sub7(7)"]
	assert.Contains(t, cell.LossKinds, priceMonitorLossKindMeasured, "updated upstream ratio immediately flags measured loss")
}

func TestUpdatePriceMonitorChannelCostRatioUpstreamUsesFullFingerprint(t *testing.T) {
	ensureCostMonitorTestDB(t)
	baseURL := "https://adopt.example"
	channel := &model.Channel{
		Id:      integrationTestChannelID(),
		Type:    constant.ChannelTypeOpenAI,
		Key:     "sk-real-secret-key",
		BaseURL: &baseURL,
		Name:    "adopt-fp",
		Status:  common.ChannelStatusEnabled,
		Models:  "gpt-4o",
		Group:   "default",
	}
	require.NoError(t, model.DB.Create(channel).Error)
	t.Cleanup(func() {
		model.DB.Where("channel_id = ?", channel.Id).Delete(&model.ChannelCostMonitor{})
		model.DB.Where("channel_id = ?", channel.Id).Delete(&model.ChannelCostConfig{})
		model.DB.Delete(&model.Channel{}, channel.Id)
	})
	mkChannelCostMonitorForController(t, channel.Id, func(m *model.ChannelCostMonitor) {
		m.BaselineFingerprint = "old-fp"
	})

	ctx, resp := costRatioCtx(t, channel.Id, map[string]any{"cost_ratio": 1.25, "source": "upstream"})
	UpdatePriceMonitorChannelCostRatio(ctx)
	require.True(t, resp().Success)

	stored, err := model.GetChannelCostMonitor(channel.Id)
	require.NoError(t, err)
	require.NotNil(t, stored)
	assert.Equal(t, priceMonitorRatioSourceFingerprint(channel), stored.BaselineFingerprint, "must hash the channel's real key, not empty key from selectAll=false")
}

func TestUpstreamRatioHostGroupingUsesAccountBalanceURLAndStopsOn429(t *testing.T) {
	t.Run("price monitor groups NewAPI channels by AccountBalanceURL and stops host on 429", func(t *testing.T) {
		chA := costTestChannel(1, "https://relay-a.example", true)
		chB := costTestChannel(2, "https://relay-b.example", true)
		for _, ch := range []*model.Channel{chA, chB} {
			s := ch.GetSetting()
			s.AccountBalanceURL = "https://shared-account.example"
			ch.SetSetting(s)
		}
		fake := &fakeRatioFetcher{
			official: map[int]priceMonitorRatioObservation{
				1: {reason: priceMonitorRatioReasonRateLimited},
				2: {ok: true, source: priceMonitorRatioSourceOfficial, group: "vip", ratio: 0.8},
			},
		}
		got := resolvePriceMonitorUpstreamRatios(context.Background(), []*model.Channel{chA, chB}, sourceNamesFor(chA, chB), nil, costTestSetting(8), time.Unix(1_800_000_000, 0), fake.fetcher())
		assert.Len(t, fake.officialCalls, 1, "after 429 on shared AccountBalanceURL host, remaining channels on that host are skipped")
		assert.ElementsMatch(t, []string{priceMonitorRatioReasonRateLimited, priceMonitorRatioReasonWaiting}, []string{got["1"].Reason, got["2"].Reason})
	})

	t.Run("cost monitor task stops remaining channels on the same host after 429", func(t *testing.T) {
		ensureCostMonitorTestDB(t)
		setChannelCostMonitorGlobalEnabledForTest(t, true)
		var requests atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		t.Cleanup(server.Close)

		for index := range 2 {
			ch := officialTestChannel(integrationTestChannelID(), fmt.Sprintf("https://relay-429-%d.example", index), fmt.Sprintf("sk-429-%d", index))
			ch.Status = common.ChannelStatusEnabled
			s := ch.GetSetting()
			s.AccountBalanceURL = server.URL
			s.AccountBalanceToken = fmt.Sprintf("tok-%d", index)
			s.AccountBalanceUserID = fmt.Sprintf("%d", 200+index)
			ch.SetSetting(s)
			require.NoError(t, model.DB.Create(ch).Error)
			t.Cleanup(func() {
				model.DB.Where("channel_id = ?", ch.Id).Delete(&model.ChannelCostMonitor{})
				model.DB.Delete(&model.Channel{}, ch.Id)
			})
			mkChannelCostMonitorForController(t, ch.Id, nil)
		}
		_, err := runChannelCostMonitorTask(context.Background(), nil)
		require.NoError(t, err)
		assert.Equal(t, int32(1), requests.Load(), "second channel on the same rate-limited host must be skipped")
	})
}

func TestLogFallbackMultiKeyAndProxy(t *testing.T) {
	t.Run("falls back to second enabled key when first key has no consume logs", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			if token == "sk-empty" {
				_, _ = w.Write([]byte(`{"success":true,"data":[]}`))
				return
			}
			_, _ = w.Write([]byte(`{"success":true,"data":[{"created_at":100,"type":2,"group":"vip","other":"{\"group_ratio\":0.75}"}]}`))
		}))
		t.Cleanup(server.Close)

		channel := costTestChannel(1, server.URL, false)
		channel.Key = "sk-empty\nsk-active"
		obs := fetchPriceMonitorLogGroupRatio(context.Background(), channel)
		require.True(t, obs.ok, obs.reason)
		assert.InDelta(t, 0.75, obs.ratio, 1e-9)
		assert.Equal(t, "vip", obs.group)
	})

	t.Run("uses configured channel proxy when querying upstream logs", func(t *testing.T) {
		var proxied atomic.Bool
		proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			proxied.Store(true)
			_, _ = w.Write([]byte(`{"success":true,"data":[{"created_at":200,"type":2,"group":"pro","other":"{\"group_ratio\":0.65}"}]}`))
		}))
		t.Cleanup(proxy.Close)

		res, err := service.QueryUpstreamLogs(
			context.Background(),
			"http://upstream.invalid",
			service.UpstreamLogCredential{Token: "sk-proxied", Proxy: proxy.URL},
			service.UpstreamLogFilters{Type: model.LogTypeConsume},
			1,
			50,
		)
		require.NoError(t, err)
		assert.True(t, proxied.Load(), "request must route through configured proxy")
		require.Len(t, res.Items, 1)
		assert.Equal(t, "pro", res.Items[0].Group)
	})
}
