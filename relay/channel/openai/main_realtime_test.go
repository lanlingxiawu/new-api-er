package openai

import (
	"context"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/requestplugin"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/config"
	"github.com/QuantumNous/new-api/setting/request_plugin_setting"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestRealtimeMainContextEndReason(t *testing.T) {
	for _, deadline := range []bool{false, true} {
		t.Run(map[bool]string{false: "cancelled", true: "deadline"}[deadline], func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ws, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
				if err != nil {
					return
				}
				defer ws.Close()
				_, _, _ = ws.ReadMessage()
			}))
			defer upstream.Close()
			type result struct {
				reason relaycommon.StreamEndReason
				usage  *dto.RealtimeUsage
				err    error
			}
			finished := make(chan result, 1)
			proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				client, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
				if err != nil {
					finished <- result{err: err}
					return
				}
				defer client.Close()
				target, handshake, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(upstream.URL, "http"), nil)
				if err != nil {
					finished <- result{err: err}
					return
				}
				ctx, cancel := context.WithCancel(r.Context())
				cancel()
				if deadline {
					ctx, cancel = context.WithDeadline(r.Context(), time.Now().Add(-time.Second))
					defer cancel()
				}
				c, _ := gin.CreateTestContext(w)
				c.Request = r.WithContext(ctx)
				disabled := false
				info := &relaycommon.RelayInfo{RelayFormat: types.RelayFormatOpenAIRealtime, ClientWs: client, TargetWs: target,
					UserSetting: dto.UserSetting{StreamProtocolValidation: &disabled}, ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "gpt-4o"}}
				service.BeginStreamAttempt(c, info)
				info.StreamSession.ObserveWebSocketHandshake(handshake, nil)
				_, usage := OpenaiRealtimeHandler(c, info)
				finished <- result{reason: info.StreamStatus.EndReason, usage: usage}
			}))
			defer proxy.Close()
			client, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(proxy.URL, "http"), nil)
			require.NoError(t, err)
			defer client.Close()
			select {
			case got := <-finished:
				require.NoError(t, got.err)
				require.Zero(t, got.usage.TotalTokens)
				expected := relaycommon.StreamEndReasonClientGone
				if deadline {
					expected = relaycommon.StreamEndReasonTimeout
				}
				require.Equal(t, expected, got.reason)
			case <-time.After(3 * time.Second):
				require.FailNow(t, "cancelled realtime owner did not stop")
			}
		})
	}
}

func TestRealtimeMainPolicyPreservesWireAndCountsEveryTerminal(t *testing.T) {
	for _, ending := range []string{"normal", "abrupt", "invalid JSON", "provider error"} {
		t.Run(ending, func(t *testing.T) {
			frames := []string{
				`{"type":"response.done","response":{"id":"one","usage":{"total_tokens":12,"input_tokens":10,"output_tokens":2}}}`,
				`{"type":"response.done","response":{"id":"one","usage":{"total_tokens":12,"input_tokens":10,"output_tokens":2}}}`,
				`{"type":"response.done","response":{"id":"two","usage":{"total_tokens":15,"input_tokens":11,"output_tokens":4}}}`,
			}
			if ending == "provider error" {
				frames = append([]string{`{"type":"error","error":{"type":"invalid_request_error","message":"recoverable fixture"}}`}, frames...)
			}
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ws, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
				if err != nil {
					return
				}
				defer ws.Close()
				for _, frame := range frames {
					if ws.WriteMessage(websocket.TextMessage, []byte(frame)) != nil {
						return
					}
				}
				if ending == "normal" || ending == "provider error" {
					_ = ws.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(1000, ""))
				}
				if ending == "invalid JSON" {
					_ = ws.WriteMessage(websocket.TextMessage, []byte("{"))
				}
			}))
			defer upstream.Close()
			type result struct {
				usage     *dto.RealtimeUsage
				outcome   *relaycommon.StreamOutcome
				hasErrors bool
				endReason relaycommon.StreamEndReason
				err       error
			}
			finished := make(chan result, 1)
			billing := &realtimeEndBilling{reserveErr: errors.New("main must not use cumulative reservations")}
			proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				client, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
				if err != nil {
					finished <- result{err: err}
					return
				}
				defer client.Close()
				target, handshake, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(upstream.URL, "http"), nil)
				if err != nil {
					finished <- result{err: err}
					return
				}
				c, _ := gin.CreateTestContext(w)
				c.Request = r
				disabled := false
				info := &relaycommon.RelayInfo{RelayFormat: types.RelayFormatOpenAIRealtime, ClientWs: client, TargetWs: target, Billing: billing,
					UserSetting: dto.UserSetting{StreamProtocolValidation: &disabled}, ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "gpt-4o"}}
				info.UsePrice = true // Fixed-price main skips the per-round debit; real wallet cases live in service tests.
				service.BeginStreamAttempt(c, info)
				info.StreamSession.ObserveWebSocketHandshake(handshake, nil)
				_, usage := OpenaiRealtimeHandler(c, info)
				finished <- result{usage: usage, outcome: info.StreamResult, hasErrors: info.StreamStatus.HasErrors() || info.StreamStatus.EndError != nil, endReason: info.StreamStatus.EndReason}
			}))
			defer proxy.Close()
			client, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(proxy.URL, "http"), nil)
			require.NoError(t, err)
			defer client.Close()
			require.NoError(t, client.SetReadDeadline(time.Now().Add(3*time.Second)))
			var got []string
			for {
				_, data, err := client.ReadMessage()
				if err != nil {
					break
				}
				got = append(got, string(data))
			}
			require.Equal(t, frames, got)
			select {
			case result := <-finished:
				require.NoError(t, result.err)
				require.Nil(t, result.outcome)
				require.Equal(t, ending != "normal", result.hasErrors)
				expectedReason := relaycommon.StreamEndReasonNone
				switch ending {
				case "abrupt":
					expectedReason = relaycommon.StreamEndReasonScannerErr
				case "invalid JSON":
					expectedReason = relaycommon.StreamEndReasonHandlerStop
				}
				require.Equal(t, expectedReason, result.endReason)
				require.Equal(t, 39, result.usage.TotalTokens, "main accumulates repeated response.done IDs")
				require.Equal(t, 31, result.usage.InputTokens)
				require.Equal(t, 8, result.usage.OutputTokens)
				require.Zero(t, billing.reserves)
				require.Zero(t, billing.settles)
			case <-time.After(3 * time.Second):
				require.FailNow(t, "realtime owner did not stop")
			}
		})
	}
}

func TestRealtimeMainUsageRangeIsAtomic(t *testing.T) {
	for _, round := range []*dto.RealtimeUsage{
		{TotalTokens: -1},
		{TotalTokens: math.MaxInt},
		{TotalTokens: 3, OutputTokenDetails: dto.OutputTokenDetails{AudioTokens: -1}},
	} {
		total := &dto.RealtimeUsage{TotalTokens: 1, InputTokens: 1}
		before := *total
		require.Error(t, addRealtimeUsage(total, round))
		require.Equal(t, before, *total)
	}
	total := &dto.RealtimeUsage{TotalTokens: math.MaxInt - 1}
	require.NoError(t, addRealtimeUsage(total, &dto.RealtimeUsage{TotalTokens: 1}))
	require.Equal(t, math.MaxInt, total.TotalTokens)
}

// TestMainRealtimePluginsPreWssConsumeAmountAndWriteExit verifies mainRealtimeHandler
// integrates requestplugin ingress rewrite/reject, ServerEvent reply/report (with
// PreWssConsumeQuotaAmount), and exits immediately on plugin write failure.
func TestMainRealtimePluginsPreWssConsumeAmountAndWriteExit(t *testing.T) {
	const pluginSrc = `export const meta = {apiVersion: 1, key: "rp-rt-main", name: "RT Main", version: "1.0.0", author: {name: "Test"},
  configSchema: {type: "object", properties: {url: {type: "string", title: "URL", format: "url"}, word: {type: "string", title: "Word"}}}};
export function ingress(ctx, req) {
  const body = req.body;
  const ops = [];
  if (typeof body.instructions === "string") {
    if (body.instructions.includes("forbidden")) return {action: "reject", code: "blocked.rt", message: "Main Forbidden"};
    if (body.instructions.includes("secret_in")) ops.push({op: "replace", path: "/instructions", value: body.instructions.replaceAll("secret_in", "[redacted]")});
  }
  return {action: "continue", effects: ops.length ? [{type: "json.patch", ops}] : []};
}
export function reply(ctx, res) {
  const result = {action: "continue", mask: [], hold: 0};
  const word = (ctx.config && ctx.config.word) || "";
  if (word) {
    for (const output of res.outputs) {
      for (let i = output.text.indexOf(word); i >= 0; i = output.text.indexOf(word, i + 1)) {
        result.mask.push({index: output.index, start: i, end: i + word.length, category: "word"});
      }
    }
  }
  return result;
}
export function report(ctx, record) {
  if (ctx.config && ctx.config.url) {
    utils.fetch({url: ctx.config.url, method: "POST", body: JSON.stringify(record)});
  }
}`
	require.NoError(t, i18n.Init())
	plugin, err := jsplugin.DefaultRegistry.Register(pluginSrc, jsplugin.Options{})
	require.NoError(t, err)
	t.Cleanup(func() { _ = jsplugin.DefaultRegistry.Unregister(plugin.Meta.Key) })

	reports := make(chan string, 4)
	reportSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		reports <- string(b)
		w.WriteHeader(http.StatusOK)
	}))
	defer reportSrv.Close()

	inst := `[{"id":"rtm","name":"RTM","plugin":"rp-rt-main","enabled":true,"global":true,"config":{"url":"` + reportSrv.URL + `","word":"secret_out"}}]`
	require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{request_plugin_setting.InstancesOption: inst}))
	t.Cleanup(func() {
		require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{request_plugin_setting.InstancesOption: "[]"}))
	})

	var upstreamSeen []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer ws.Close()
		for {
			_, msg, err := ws.ReadMessage()
			if err != nil {
				return
			}
			upstreamSeen = append(upstreamSeen, string(msg))
			if strings.Contains(string(msg), "go") {
				_ = ws.WriteMessage(1, []byte(`{"type":"response.created","response":{"id":"r1"}}`))
				_ = ws.WriteMessage(1, []byte(`{"type":"response.output_text.delta","response_id":"r1","item_id":"item_1","output_index":0,"content_index":0,"delta":"hi secret_out"}`))
				_ = ws.WriteMessage(1, []byte(`{"type":"response.done","response":{"id":"r1","status":"completed","usage":{"total_tokens":16,"input_tokens":12,"output_tokens":4,"input_token_details":{"text_tokens":12},"output_token_details":{"text_tokens":4}}}}`))
				_ = ws.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
				return
			}
		}
	}))
	defer upstream.Close()

	done := make(chan *dto.RealtimeUsage, 1)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		client, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer client.Close()
		target, handshake, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(upstream.URL, "http"), nil)
		if err != nil {
			return
		}
		c, _ := gin.CreateTestContext(w)
		c.Request = r
		c.Set("group", "default")
		c.Set("id", 5)
		c.Set("username", "alice")
		c.Set("token_id", 9)
		c.Set("token_name", "ci")
		c.Set(common.RequestIdKey, "req-rt-main")
		requestplugin.StartRealtime(c)
		disabled := false
		info := &relaycommon.RelayInfo{RelayFormat: types.RelayFormatOpenAIRealtime, ClientWs: client, TargetWs: target,
			UserSetting: dto.UserSetting{StreamProtocolValidation: &disabled}, ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "gpt-4o", ChannelId: 7, ChannelType: 1}}
		info.UsePrice = true
		service.BeginStreamAttempt(c, info)
		info.StreamSession.ObserveWebSocketHandshake(handshake, nil)
		_, usage := OpenaiRealtimeHandler(c, info)
		done <- usage
	}))
	defer proxy.Close()

	client, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(proxy.URL, "http"), nil)
	require.NoError(t, err)
	defer client.Close()
	_ = client.WriteMessage(1, []byte(`{"type":"response.create","response":{"instructions":"forbidden"}}`))
	_ = client.WriteMessage(1, []byte(`{"type":"response.create","response":{"instructions":"secret_in go"}}`))

	_ = client.SetReadDeadline(time.Now().Add(3 * time.Second))
	var received []string
	for {
		_, msg, err := client.ReadMessage()
		if err != nil {
			break
		}
		received = append(received, string(msg))
	}
	usage := <-done
	require.Equal(t, 16, usage.TotalTokens)
	joined := strings.Join(received, "\n")
	require.Contains(t, joined, "Main Forbidden")
	require.NotContains(t, joined, "secret_out")
	require.Contains(t, strings.Join(upstreamSeen, "\n"), "[redacted]")
	require.NotContains(t, strings.Join(upstreamSeen, "\n"), "forbidden")

	select {
	case raw := <-reports:
		rep := gjson.Parse(raw)
		require.Equal(t, int64(12), rep.Get("usage.promptTokens").Int())
		require.Equal(t, int64(4), rep.Get("usage.completionTokens").Int())
		require.Equal(t, int64(0), rep.Get("cost.quota").Int())
	case <-time.After(2 * time.Second):
		require.FailNow(t, "missing main realtime plugin report")
	}
}
