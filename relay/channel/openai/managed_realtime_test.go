package openai

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/requestplugin"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/config"
	"github.com/QuantumNous/new-api/setting/request_plugin_setting"
	hosttypes "github.com/QuantumNous/new-api/types"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// TestRealtimeStreamRoundAccounting retains completed rounds and releases
// failed rounds without effective delivery, even with confirmed usage.
// 参数 t：测试上下文；不建立实际 WebSocket，不操作真实额度。
func TestRealtimeStreamRoundAccounting(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("GET", "/v1/realtime", nil)
	info := &relaycommon.RelayInfo{RelayFormat: types.RelayFormatOpenAIRealtime, ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "gpt-4o"}}
	service.BeginStreamAttempt(c, info)
	info.StreamSession.ObserveWebSocketHandshake(&http.Response{StatusCode: http.StatusSwitchingProtocols}, nil)
	a := newRealtimeStreamAccounting()
	require.NoError(t, info.StreamSession.ObserveEvent("", []byte(`{"type":"response.done","response":{"status":"completed","usage":{"input_tokens":10,"output_tokens":2,"input_token_details":{"text_tokens":10},"output_token_details":{"text_tokens":2}}}}`)))
	info.StreamSession.CommitDelivery([]byte(`{"type":"response.output_text.delta","delta":"hi"}`))
	_, _, err := a.finishRound(c, info, &dto.RealtimeUsage{})
	require.NoError(t, err)
	require.Equal(t, 12, a.usage.TotalTokens)
	require.False(t, info.StreamResult.DiagnosticAvailable)
	info.StreamSession = relaycommon.NewStreamSession(types.RelayFormatOpenAIRealtime)
	info.StreamSession.ResponseGate = info.StreamResponseGate
	info.StreamResult = nil
	info.StreamFinalUsage = nil
	require.NoError(t, info.StreamSession.ObserveEvent("", []byte(`{"usage":{"input_tokens":100,"output_tokens":5}}`)))
	info.StreamSession.EndRead(io.EOF)
	_, _, err = a.finishRound(c, info, &dto.RealtimeUsage{})
	require.NoError(t, err)
	require.Equal(t, 12, a.usage.TotalTokens)
	require.True(t, info.StreamResult.DiagnosticAvailable)
	require.True(t, a.remember("r1"))
	require.False(t, a.remember("r1"))
}

// realtimeEndBilling 统计轮间收尾的资金调用，避免通过真实余额验证重复预留或退款。
type realtimeEndBilling struct {
	reserves, settles, refunds int           // 仅由处理器所有者累加，结果通过完成通道交回测试。
	reserveErr                 error         // 非 nil 时模拟已有预留失败补发路径。
	reserved                   chan struct{} // 每次预留完成的有界通知，不参与业务同步。
}

// Reserve 记录目标 target 的预留调用并返回夹具错误，不访问真实资金。
func (b *realtimeEndBilling) Reserve(target int) error {
	b.reserves++
	select {
	case b.reserved <- struct{}{}:
	default: // 额外调用仍计数，通知已满时不阻塞测试连接清理。
	}
	return b.reserveErr
}

// Settle 记录最终额度 quota 的结算次数，本处理器测试期望没有直接结算。
func (b *realtimeEndBilling) Settle(quota int) error { b.settles++; return nil }

// Refund 记录上下文 c 对应的退款调用，本处理器测试期望没有轮间退款。
func (b *realtimeEndBilling) Refund(c *gin.Context) { b.refunds++ }

// NeedsRefund 无参数，测试资金替身始终声明没有待退款资金。
func (b *realtimeEndBilling) NeedsRefund() bool { return false }

// GetPreConsumedQuota 无参数，返回零预扣，仅用于满足既有资金接口。
func (b *realtimeEndBilling) GetPreConsumedQuota() int { return 0 }

// realtimeEndTimeout 以原子标记模拟已确认的受管超时，允许测试线程取消标准 context 而不跨线程修改 Gin。
type realtimeEndTimeout struct {
	expired atomic.Bool // true 表示超时控制器已经触发，而非用户主动取消。
	writes  int         // 仅由处理器所有者统计专用错误写入通道调用。
}

// RelayTimeoutKind 无参数；已过期返回 total，未过期返回空串。
func (c *realtimeEndTimeout) RelayTimeoutKind() string {
	if c.expired.Load() {
		return "total"
	}
	return ""
}

// WriteTerminalError 同步执行 write 错误写入回调并记录一次调用，不恢复普通响应写入。
func (c *realtimeEndTimeout) WriteTerminalError(write func()) { c.writes++; write() }

// TestRealtimeStreamBetweenRoundsTermination 验证真实 WS 轮间异常只补一次 error，不重计或退回已完成轮次。
// 参数 t：测试上下文；通过本地握手、完成消息和预留通知协调，不连接真实上游或资金数据库。
func TestRealtimeStreamBetweenRoundsTermination(t *testing.T) {
	const originalError = `{"type":"error","error":{"type":"server_error","code":"fixture","message":"provider-original"}}`
	type terminationResult struct {
		usage      *dto.RealtimeUsage           // 所有完成轮次的选定用量。
		outcome    *relaycommon.StreamOutcome   // 最终公开状态与错误来源。
		diagnostic relaycommon.StreamDiagnostic // 经日志保存规则处理的私有诊断。
		reason     relaycommon.StreamEndReason  // 最终流状态原因。
		err        error                        // 测试代理建立连接时的失败。
	}
	for _, tc := range []struct {
		name, ending string // 用例名及上游/客户端结束方式。
		rounds       int    // 已正常完成的轮次数量。
		wantErrors   int    // 下游应收到的错误消息数。
		wantReserves int    // 预留次数；轮间故障不应额外调用。
		upstreamFail bool   // 是否生成上游异常诊断资格。
		clientGone   bool   // 是否应分类为客户端断开。
	}{
		{"abrupt after one", "abrupt", 1, 1, 1, true, false},
		{"abrupt after two", "abrupt", 2, 1, 2, true, false},
		{"normal close", "normal", 1, 0, 1, false, false},
		{"going away", "going away", 1, 0, 1, false, false},
		{"native error", "native error", 1, 1, 2, true, false},
		{"client close", "client close", 1, 0, 1, false, true},
		{"context canceled", "cancel", 1, 0, 1, false, true},
		{"managed timeout", "timeout", 1, 1, 1, true, false},
		{"reservation error", "reservation error", 1, 1, 1, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			billing := &realtimeEndBilling{reserved: make(chan struct{}, 4)}
			if tc.ending == "reservation error" {
				billing.reserveErr = errors.New("reserve fixture error")
			}
			timeout := &realtimeEndTimeout{}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ws, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
				if err != nil {
					return
				}
				defer ws.Close()
				for i := 0; i < tc.rounds; i++ {
					if err := ws.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.text.delta","delta":"hi"}`)); err != nil {
						return
					}
					data := fmt.Sprintf(`{"type":"response.done","response":{"id":"r%d","status":"completed","usage":{"input_tokens":10,"output_tokens":2}}}`, i)
					if err := ws.WriteMessage(websocket.TextMessage, []byte(data)); err != nil {
						return
					}
				}
				switch tc.ending {
				case "abrupt":
					return // 不发送关闭帧，模拟已完成轮次后的异常断链。
				case "normal":
					_ = ws.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
				case "going away":
					_ = ws.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseGoingAway, ""))
				case "native error":
					_ = ws.WriteMessage(websocket.TextMessage, []byte(originalError))
				default:
					_ = ws.SetReadDeadline(time.Now().Add(2 * time.Second))
					_, _, _ = ws.ReadMessage() // 由处理器关闭上游释放，不主动制造第二个终止原因。
				}
			}))
			defer upstream.Close()
			result := make(chan terminationResult, 1)
			proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				client, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
				if err != nil {
					return
				}
				defer client.Close()
				target, handshake, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(upstream.URL, "http"), nil)
				if err != nil {
					result <- terminationResult{err: err}
					return
				}
				c, _ := gin.CreateTestContext(w)
				c.Request = r.WithContext(ctx)
				if tc.ending == "timeout" {
					common.SetContextKey(c, constant.ContextKeyRelayTimeoutControl, timeout)
				}
				info := &relaycommon.RelayInfo{RelayFormat: types.RelayFormatOpenAIRealtime, ClientWs: client, TargetWs: target, Billing: billing, ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "gpt-4o"}}
				service.BeginStreamAttempt(c, info)
				info.StreamSession.ObserveWebSocketHandshake(handshake, nil)
				info.StreamSession.BindUpstream(target)
				_, usage := managedRealtimeHandler(c, info)
				otherLog := model.NewLogOther()
				service.AppendStreamLogInfo(info, otherLog)
				other := otherLog.Snapshot()
				result <- terminationResult{usage: usage, outcome: info.StreamResult, diagnostic: other["stream_diagnostic"].(relaycommon.StreamDiagnostic), reason: info.StreamStatus.EndReason}
			}))
			defer proxy.Close()
			client, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(proxy.URL, "http"), nil)
			require.NoError(t, err)
			defer client.Close()
			_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
			var body strings.Builder
			errorsSeen, roundsSeen := 0, 0
			for {
				kind, raw, err := client.ReadMessage()
				if err != nil {
					break
				}
				require.Equal(t, websocket.TextMessage, kind)
				require.True(t, gjson.ValidBytes(raw), "Realtime 错误必须是 JSON，而非 SSE")
				body.Write(raw)
				switch gjson.GetBytes(raw, "type").String() {
				case "response.done":
					roundsSeen++
					if roundsSeen == tc.rounds && (tc.ending == "cancel" || tc.ending == "timeout" || tc.ending == "client close") {
						select {
						case <-billing.reserved: // 先确认 finishRound 已选定用量，随后触发轮间取消。
						case <-time.After(time.Second):
							require.FailNow(t, "completed round did not reserve")
						}
						if tc.ending == "client close" {
							_ = client.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
						} else {
							timeout.expired.Store(tc.ending == "timeout")
							cancel()
						}
					}
				case "error":
					errorsSeen++
					if tc.ending == "native error" {
						require.Equal(t, originalError, string(raw))
					} else {
						wantCode := "upstream_stream_error"
						if tc.ending == "timeout" {
							wantCode = "relay_timeout" // 我方时限切断，与非流式 504 及消费日志一致
						}
						require.Equal(t, wantCode, gjson.GetBytes(raw, "error.code").String())
						require.Equal(t, "server_error", gjson.GetBytes(raw, "error.type").String())
					}
				}
			}
			select {
			case got := <-result:
				require.NoError(t, got.err)
				require.Equal(t, tc.wantErrors, errorsSeen)
				require.Equal(t, tc.rounds, roundsSeen)
				require.Equal(t, tc.rounds*10, got.usage.InputTokens)
				require.Equal(t, tc.rounds*2, got.usage.OutputTokens)
				require.Equal(t, tc.rounds*12, got.usage.TotalTokens)
				require.Equal(t, tc.wantReserves, billing.reserves, "轮间错误不额外预留或虚构新计费轮次")
				require.Zero(t, billing.settles)
				require.Zero(t, billing.refunds)
				require.Equal(t, tc.clientGone, got.outcome.ClientGone)
				require.Equal(t, tc.upstreamFail || tc.clientGone || tc.ending == "reservation error", got.outcome.Failed)
				require.Equal(t, tc.upstreamFail, got.outcome.DiagnosticAvailable)
				require.Equal(t, "upstream", got.outcome.UsageSource)
				evidence := got.diagnostic.DeliveryEvidence
				require.NotNil(t, evidence)
				require.True(t, evidence.Accepted)
				require.True(t, evidence.ReceivedResponse)
				require.True(t, evidence.Effective)
				require.Positive(t, evidence.DeliveredOutputEstimate)
				allRoundsComplete := tc.ending != "native error"
				require.Equal(t, allRoundsComplete, got.diagnostic.UsageFinal)
				require.Equal(t, allRoundsComplete, evidence.ProtocolComplete)
				require.Equal(t, tc.wantErrors > 0, evidence.ErrorDelivered)
				if tc.upstreamFail {
					require.True(t, got.outcome.Failed)
					require.NotEmpty(t, got.diagnostic.Error)
					require.NotNil(t, got.diagnostic.DownstreamBodyBase64)
					require.Equal(t, base64.StdEncoding.EncodeToString([]byte(body.String())), *got.diagnostic.DownstreamBodyBase64)
					require.Equal(t, tc.rounds*10, got.diagnostic.UsageEvidence["input_tokens"])
				} else {
					require.Nil(t, got.diagnostic.DownstreamBodyBase64)
				}
				if tc.ending == "timeout" {
					require.Equal(t, relaycommon.StreamEndReasonTimeout, got.reason)
					require.Equal(t, 1, timeout.writes)
				}
			case <-time.After(2 * time.Second):
				require.FailNow(t, "stream workers did not finish")
			}
		})
	}
}

// TestRealtimeStreamWebSocketRounds 验证多轮实际 WS 转发、不在第一轮关闭上游、失败原样透传且只累计可收费轮次。
// 参数 t：测试上下文，承载断言与测试资源清理。
func TestRealtimeStreamWebSocketRounds(t *testing.T) {
	for _, failedSecond := range []bool{false, true} {
		t.Run(map[bool]string{true: "failed second", false: "two complete"}[failedSecond], func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ws, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
				if err != nil {
					return
				}
				defer ws.Close()
				_ = ws.WriteMessage(1, []byte(`{"type":"response.text.delta","delta":"hi"}`))
				_ = ws.WriteMessage(1, []byte(`{"type":"response.done","response":{"id":"r1","status":"completed","usage":{"input_tokens":10,"output_tokens":2}}}`))
				if failedSecond {
					_ = ws.WriteMessage(1, []byte(`{"type":"response.done","response":{"id":"r2","status":"failed","usage":{"input_tokens":100,"output_tokens":9},"error":{"message":"provider-error"}}}`))
				} else {
					_ = ws.WriteMessage(1, []byte(`{"type":"response.text.delta","delta":"hello"}`))
					_ = ws.WriteMessage(1, []byte(`{"type":"response.done","response":{"id":"r2","status":"completed","usage":{"input_tokens":12,"output_tokens":3}}}`))
				}
				_ = ws.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
			}))
			defer upstream.Close()
			result := make(chan *dto.RealtimeUsage, 1)
			diagnostics := make(chan relaycommon.StreamDiagnostic, 1)
			proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				client, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
				if err != nil {
					return
				}
				target, handshake, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(upstream.URL, "http"), nil)
				if err != nil {
					_ = client.Close()
					return
				}
				c, _ := gin.CreateTestContext(w)
				c.Request = r
				info := &relaycommon.RelayInfo{RelayFormat: types.RelayFormatOpenAIRealtime, ClientWs: client, TargetWs: target, ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "gpt-4o"}}
				service.BeginStreamAttempt(c, info)
				info.StreamSession.ObserveWebSocketHandshake(handshake, err)
				info.StreamSession.BindUpstream(target)
				_, usage := managedRealtimeHandler(c, info)
				otherLog := model.NewLogOther()
				service.AppendStreamLogInfo(info, otherLog)
				other := otherLog.Snapshot()
				diagnostics <- other["stream_diagnostic"].(relaycommon.StreamDiagnostic)
				if info.StreamResult.DiagnosticAvailable != failedSecond {
					// 由主测试 goroutine 断言，避免 HTTP 工作者内 Fatal 中断连接清理。
					result <- nil
					return
				}
				result <- usage
			}))
			defer proxy.Close()
			client, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(proxy.URL, "http"), nil)
			require.NoError(t, err)
			defer client.Close()
			_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
			var body strings.Builder
			for {
				_, b, err := client.ReadMessage()
				if err != nil {
					break
				}
				body.Write(b)
			}
			select {
			case u := <-result:
				diagnostic := <-diagnostics
				require.NotNil(t, u, "only the failed upstream round has diagnostic eligibility")
				evidence := diagnostic.DeliveryEvidence
				require.NotNil(t, evidence)
				require.True(t, evidence.Accepted)
				require.True(t, evidence.ReceivedResponse)
				require.True(t, evidence.Effective)
				require.Equal(t, !failedSecond, evidence.ProtocolComplete)
				require.Equal(t, !failedSecond, diagnostic.UsageFinal)
				require.Equal(t, failedSecond, evidence.ErrorDelivered)
				outputEstimate := service.EstimateTokenByModel("gpt-4o", "hi")
				if !failedSecond {
					outputEstimate += service.EstimateTokenByModel("gpt-4o", "hello")
				}
				require.Equal(t, outputEstimate, evidence.ReceivedOutputEstimate)
				require.Equal(t, outputEstimate, evidence.DeliveredOutputEstimate)
				if failedSecond {
					require.Contains(t, string(diagnostic.BodyHead)+string(diagnostic.BodyTail), "provider-error")
					require.NotNil(t, diagnostic.DownstreamBodyBase64)
					require.Equal(t, base64.StdEncoding.EncodeToString([]byte(body.String())), *diagnostic.DownstreamBodyBase64)
					require.Equal(t, 12, u.TotalTokens)
					require.Contains(t, body.String(), "provider-error")
					require.NotContains(t, body.String(), "upstream_stream_error")
				} else {
					require.Empty(t, diagnostic.ResponseHeaders)
					require.Empty(t, diagnostic.BodyHead)
					require.Empty(t, diagnostic.BodyTail)
					require.Nil(t, diagnostic.DownstreamBodyBase64)
					require.Equal(t, 27, u.TotalTokens)
					require.Contains(t, body.String(), "hello")
				}
			case <-time.After(2 * time.Second):
				require.FailNow(t, "stream workers did not finish")
			}
		})
	}
}

// TestRealtimeStreamEmptyClose 上游尚无完整轮次就正常关闭 WS 时，保留不完整流错误和零结算，而不是覆盖成成功。
// 参数 t：测试上下文，承载断言与测试资源清理。
func TestRealtimeStreamEmptyClose(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer ws.Close()
		_ = ws.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
	}))
	defer upstream.Close()
	result := make(chan *relaycommon.StreamOutcome, 1)
	diagnostics := make(chan relaycommon.StreamDiagnostic, 1)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		client, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		target, handshake, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(upstream.URL, "http"), nil)
		if err != nil {
			_ = client.Close()
			return
		}
		c, _ := gin.CreateTestContext(w)
		c.Request = r
		info := &relaycommon.RelayInfo{RelayFormat: types.RelayFormatOpenAIRealtime, ClientWs: client, TargetWs: target, ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "gpt-4o"}}
		service.BeginStreamAttempt(c, info)
		info.StreamSession.ObserveWebSocketHandshake(handshake, err)
		info.StreamSession.BindUpstream(target)
		_, _ = managedRealtimeHandler(c, info)
		otherLog := model.NewLogOther()
		service.AppendStreamLogInfo(info, otherLog)
		other := otherLog.Snapshot()
		diagnostics <- other["stream_diagnostic"].(relaycommon.StreamDiagnostic)
		result <- info.StreamResult
	}))
	defer proxy.Close()
	client, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(proxy.URL, "http"), nil)
	require.NoError(t, err)
	defer client.Close()
	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, raw, err := client.ReadMessage()
	require.NoError(t, err)
	require.Contains(t, string(raw), `"type":"error"`)
	select {
	case outcome := <-result:
		diagnostic := <-diagnostics
		evidence := diagnostic.DeliveryEvidence
		require.NotNil(t, evidence)
		require.True(t, evidence.Accepted)
		require.False(t, evidence.ReceivedResponse)
		require.False(t, evidence.ProtocolComplete)
		require.False(t, evidence.Effective)
		require.True(t, evidence.ErrorDelivered)
		require.Zero(t, evidence.ReceivedOutputEstimate)
		require.Zero(t, evidence.DeliveredOutputEstimate)
		require.False(t, diagnostic.UsageFinal)
		require.NotNil(t, diagnostic.DownstreamBodyBase64)
		require.Equal(t, base64.StdEncoding.EncodeToString(raw), *diagnostic.DownstreamBodyBase64)
		require.True(t, outcome.Failed)
		require.Equal(t, "none", outcome.UsageSource)
		require.NotEmpty(t, outcome.Diagnostic.Error)
	case <-time.After(2 * time.Second):
		require.FailNow(t, "stream workers did not finish")
	}
}

func TestRealtimeTerminalErrorDeliveryRequiresSuccessfulWebSocketWrite(t *testing.T) {
	for _, closed := range []bool{false, true} {
		t.Run(fmt.Sprintf("closed=%t", closed), func(t *testing.T) {
			connections := make(chan *websocket.Conn, 1)
			done := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
				if err != nil {
					return
				}
				defer conn.Close()
				connections <- conn
				<-done
			}))
			defer server.Close()
			defer close(done)
			client, handshake, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
			require.NoError(t, err)
			defer client.Close()
			var downstream *websocket.Conn
			select {
			case downstream = <-connections:
			case <-time.After(2 * time.Second):
				require.FailNow(t, "websocket handshake did not finish")
			}
			if closed {
				require.NoError(t, downstream.Close())
			}
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest("GET", "/v1/realtime", nil)
			info := &relaycommon.RelayInfo{RelayFormat: types.RelayFormatOpenAIRealtime, ClientWs: downstream, ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "gpt-4o"}}
			service.BeginStreamAttempt(c, info)
			info.StreamSession.ObserveWebSocketHandshake(handshake, nil)
			info.StreamSession.Fail("upstream_error", errors.New("fixture upstream failure"))
			_ = service.FinalizeStreamUsage(c, info, &dto.Usage{})
			require.NotNil(t, info.StreamResult.Diagnostic.DeliveryEvidence)
			require.Equal(t, !closed, info.StreamResult.Diagnostic.DeliveryEvidence.ErrorDelivered)
			require.Equal(t, !closed, info.StreamSession.Snapshot().ErrorDelivered)
			require.NoError(t, client.SetReadDeadline(time.Now().Add(2*time.Second)))
			_, raw, readErr := client.ReadMessage()
			if closed {
				require.Error(t, readErr)
				return
			}
			require.NoError(t, readErr)
			require.Equal(t, "error", gjson.GetBytes(raw, "type").String())
		})
	}
}

func (b *realtimeEndBilling) ReserveBeforeSubmit(target int) error { return b.Reserve(target) }

type realtimePluginBilling struct {
	realtimeEndBilling
	targets []int
}

func (b *realtimePluginBilling) Reserve(target int) error {
	b.reserves++
	b.targets = append(b.targets, target)
	return nil
}

// TestManagedRealtimePluginsMultiRoundSettlementAndStop 验证严格 Realtime 配合请求插件：
// 1. 入口改写与拒绝、回复放行脱敏、释放后按累计预留计算增量额度并精确上报（含免费/零用量轮次）；
// 2. 插件拦停标记 reply_stopped 且保留 TargetWs 供后续轮次继续使用；
// 3. ClientEvent/ServerEvent/ServerDone 写失败后立即退出，不再继续结算或覆盖首个写错误。
func TestManagedRealtimePluginsMultiRoundSettlementAndStop(t *testing.T) {
	const pluginSrc = `export const meta = {apiVersion: 1, key: "rp-rt-e2e", name: "RT E2E", version: "1.0.0", author: {name: "Test"},
  configSchema: {type: "object", properties: {url: {type: "string", title: "URL", format: "url"}, stop: {type: "string", title: "Stop"}, word: {type: "string", title: "Word"}}}};
export function ingress(ctx, req) {
  const body = req.body;
  const ops = [];
  if (typeof body.instructions === "string") {
    if (body.instructions.includes("forbidden")) return {action: "reject", code: "blocked.rt", message: "Forbidden input"};
    if (body.instructions.includes("secret_in")) ops.push({op: "replace", path: "/instructions", value: body.instructions.replaceAll("secret_in", "[redacted]")});
  }
  (body.input || []).forEach((item, i) => (item.content || []).forEach((part, k) => {
    if (typeof part.text === "string" && part.text.includes("forbidden")) ops.push({op: "remove", path: "/input/" + i});
  }));
  if ((body.input || []).some(item => (item.content || []).some(p => typeof p.text === "string" && p.text.includes("forbidden")))) {
    return {action: "reject", code: "blocked.rt", message: "Forbidden input"};
  }
  return {action: "continue", effects: ops.length ? [{type: "json.patch", ops}] : []};
}
export function reply(ctx, res) {
  const cfg = ctx.config || {};
  const result = {action: "continue", mask: [], hold: 0};
  for (const output of res.outputs) {
    if (cfg.stop && output.text.includes(cfg.stop)) {
      return {action: "stop", code: "reply.blocked", message: "Blocked reply"};
    }
    if (cfg.word) {
      for (let i = output.text.indexOf(cfg.word); i >= 0; i = output.text.indexOf(cfg.word, i + 1)) {
        result.mask.push({index: output.index, start: i, end: i + cfg.word.length, category: "word"});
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

	runSession := func(t *testing.T, instanceJSON string, modelRatio float64, upHandler func(*websocket.Conn), clientFn func(*websocket.Conn, *gin.Context)) ([]string, *realtimePluginBilling, *relaycommon.RelayInfo, relaycommon.StreamEndReason) {
		t.Helper()
		require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{request_plugin_setting.InstancesOption: instanceJSON}))
		t.Cleanup(func() {
			require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{request_plugin_setting.InstancesOption: "[]"}))
		})
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ws, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer ws.Close()
			upHandler(ws)
		}))
		defer upstream.Close()

		billing := &realtimePluginBilling{}
		done := make(chan struct {
			info   *relaycommon.RelayInfo
			reason relaycommon.StreamEndReason
		}, 1)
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
			c.Set(common.RequestIdKey, "req-rt")
			requestplugin.StartRealtime(c)

			strict := true
			info := &relaycommon.RelayInfo{
				RelayFormat:  types.RelayFormatOpenAIRealtime,
				ClientWs:     client,
				TargetWs:     target,
				Billing:      billing,
				UserSetting:     dto.UserSetting{StreamProtocolValidation: &strict},
				PriceData:       hosttypes.PriceData{ModelRatio: modelRatio, GroupRatioInfo: hosttypes.GroupRatioInfo{GroupRatio: 1}},
				ChannelMeta:     &relaycommon.ChannelMeta{UpstreamModelName: "gpt-4o", ChannelId: 7, ChannelType: 1},
				OriginModelName: "gpt-4o",
			}
			service.BeginStreamAttempt(c, info)
			info.StreamSession.ObserveWebSocketHandshake(handshake, nil)
			info.StreamSession.BindUpstream(target)
			_, _ = managedRealtimeHandler(c, info)
			done <- struct {
				info   *relaycommon.RelayInfo
				reason relaycommon.StreamEndReason
			}{info: info, reason: info.StreamStatus.EndReason}
		}))
		defer proxy.Close()

		client, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(proxy.URL, "http"), nil)
		require.NoError(t, err)
		defer client.Close()
		clientFn(client, nil)

		_ = client.SetReadDeadline(time.Now().Add(3 * time.Second))
		var received []string
		for {
			_, msg, err := client.ReadMessage()
			if err != nil {
				break
			}
			received = append(received, string(msg))
		}
		select {
		case res := <-done:
			return received, billing, res.info, res.reason
		case <-time.After(3 * time.Second):
			require.FailNow(t, "managedRealtimeHandler did not finish")
			return nil, nil, nil, ""
		}
	}

	t.Run("multi-round cumulative reservation, exact reports and zero-usage round", func(t *testing.T) {
		reports := make(chan string, 8)
		reportSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			reports <- string(b)
			w.WriteHeader(http.StatusOK)
		}))
		defer reportSrv.Close()

		var upstreamSeen []string
		inst := fmt.Sprintf(`[{"id":"rt","name":"RT","plugin":"rp-rt-e2e","enabled":true,"global":true,"config":{"url":%q,"word":"secret_out"}}]`, reportSrv.URL)
		received, billing, _, _ := runSession(t, inst, 10, func(ws *websocket.Conn) {
			for i := 0; i < 4; i++ {
				_, msg, err := ws.ReadMessage()
				if err != nil {
					return
				}
				upstreamSeen = append(upstreamSeen, string(msg))
				if strings.Contains(string(msg), "round1") {
					_ = ws.WriteMessage(1, []byte(`{"type":"response.created","response":{"id":"r1"}}`))
					_ = ws.WriteMessage(1, []byte(`{"type":"response.output_text.delta","response_id":"r1","item_id":"item_1","output_index":0,"content_index":0,"delta":"hello secret_out"}`))
					_ = ws.WriteMessage(1, []byte(`{"type":"response.done","response":{"id":"r1","status":"completed","usage":{"total_tokens":120,"input_tokens":100,"output_tokens":20,"input_token_details":{"text_tokens":100},"output_token_details":{"text_tokens":20}}}}`))
				} else if strings.Contains(string(msg), "round2_zero") {
					_ = ws.WriteMessage(1, []byte(`{"type":"response.created","response":{"id":"r2"}}`))
					_ = ws.WriteMessage(1, []byte(`{"type":"response.done","response":{"id":"r2","status":"completed","usage":{"total_tokens":0,"input_tokens":0,"output_tokens":0,"input_token_details":{"text_tokens":0},"output_token_details":{"text_tokens":0}}}}`))
				} else if strings.Contains(string(msg), "round3") {
					_ = ws.WriteMessage(1, []byte(`{"type":"response.created","response":{"id":"r3"}}`))
					_ = ws.WriteMessage(1, []byte(`{"type":"response.output_text.delta","response_id":"r3","item_id":"item_3","output_index":0,"content_index":0,"delta":"done"}`))
					_ = ws.WriteMessage(1, []byte(`{"type":"response.done","response":{"id":"r3","status":"completed","usage":{"total_tokens":60,"input_tokens":50,"output_tokens":10,"input_token_details":{"text_tokens":50},"output_token_details":{"text_tokens":10}}}}`))
					_ = ws.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
					return
				}
			}
		}, func(client *websocket.Conn, _ *gin.Context) {
			// Ingress rewrite & reject
			_ = client.WriteMessage(1, []byte(`{"type":"session.update","session":{"instructions":"my secret_in"}}`))
			_ = client.WriteMessage(1, []byte(`{"type":"conversation.item.create","item":{"type":"message","role":"user","content":[{"type":"input_text","text":"forbidden"}]}}`))
			_ = client.WriteMessage(1, []byte(`{"type":"response.create","response":{"instructions":"round1"}}`))
			_ = client.WriteMessage(1, []byte(`{"type":"response.create","response":{"instructions":"round2_zero"}}`))
			_ = client.WriteMessage(1, []byte(`{"type":"response.create","response":{"instructions":"round3"}}`))
		})

		joined := strings.Join(received, "\n")
		require.Contains(t, joined, "Forbidden input")
		require.NotContains(t, strings.Join(upstreamSeen, "\n"), "forbidden")
		require.Contains(t, strings.Join(upstreamSeen, "\n"), "[redacted]")
		require.NotContains(t, strings.Join(upstreamSeen, "\n"), "secret_in")
		require.NotContains(t, joined, "secret_out")

		// Reserve must receive monotonically non-decreasing cumulative targets, not double debits.
		infoRef := &relaycommon.RelayInfo{PriceData: hosttypes.PriceData{ModelRatio: 10, GroupRatioInfo: hosttypes.GroupRatioInfo{GroupRatio: 1}}, ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "gpt-4o"}}
		u1 := &dto.RealtimeUsage{InputTokens: 100, OutputTokens: 20, TotalTokens: 120}
		u1.InputTokenDetails.TextTokens, u1.OutputTokenDetails.TextTokens = 100, 20
		q1 := service.CalculateRealtimeStreamQuota(infoRef, u1)
		u1Plus3 := &dto.RealtimeUsage{InputTokens: 150, OutputTokens: 30, TotalTokens: 180}
		u1Plus3.InputTokenDetails.TextTokens, u1Plus3.OutputTokenDetails.TextTokens = 150, 30
		q13 := service.CalculateRealtimeStreamQuota(infoRef, u1Plus3)
		require.Equal(t, []int{q1, q1, q13}, billing.targets)

		// Verify exact per-round usage & incremental quota in plugin reports.
		// Reports are emitted asynchronously per round; key by the originating response id
		// so a later round whose report lands first does not swap the assertions.
		byResponse := make(map[string]gjson.Result, 3)
		for i := 0; i < 3; i++ {
			select {
			case raw := <-reports:
				parsed := gjson.Parse(raw)
				var rid string
				parsed.Get("response.events").ForEach(func(_, ev gjson.Result) bool {
					if id := ev.Get("data.response.id").Str; id != "" {
						rid = id
						return false
					}
					return true
				})
				require.NotEmpty(t, rid, "report missing response id: %s", raw)
				byResponse[rid] = parsed
			case <-time.After(2 * time.Second):
				require.FailNow(t, "missing realtime plugin report")
			}
		}
		require.Len(t, byResponse, 3)

		r1Report := byResponse["r1"]
		require.Equal(t, int64(100), r1Report.Get("usage.promptTokens").Int())
		require.Equal(t, int64(20), r1Report.Get("usage.completionTokens").Int())
		require.Equal(t, int64(q1), r1Report.Get("cost.quota").Int())

		r2Report := byResponse["r2"]
		require.Equal(t, int64(0), r2Report.Get("usage.promptTokens").Int())
		require.Equal(t, int64(0), r2Report.Get("usage.completionTokens").Int())
		require.Equal(t, int64(0), r2Report.Get("cost.quota").Int())

		r3Report := byResponse["r3"]
		require.Equal(t, int64(50), r3Report.Get("usage.promptTokens").Int())
		require.Equal(t, int64(10), r3Report.Get("usage.completionTokens").Int())
		require.Equal(t, int64(q13-q1), r3Report.Get("cost.quota").Int())
	})

	t.Run("reply stop marks reply_stopped and keeps connection open for next round", func(t *testing.T) {
		var sawCancel bool
		var round1DoneReason string
		inst := `[{"id":"rt","name":"RT","plugin":"rp-rt-e2e","enabled":true,"global":true,"config":{"stop":"blocked_word"}}]`
		received, _, _, _ := runSession(t, inst, 0, func(ws *websocket.Conn) {
			// Expect response.create 1 -> emit blocked delta -> wait response.cancel -> emit cancelled response.done -> expect response.create 2 -> emit clean round 2
			for {
				_, msg, err := ws.ReadMessage()
				if err != nil {
					return
				}
				switch gjson.GetBytes(msg, "type").Str {
				case "response.create":
					if strings.Contains(string(msg), "first") {
						_ = ws.WriteMessage(1, []byte(`{"type":"response.created","response":{"id":"r1"}}`))
						_ = ws.WriteMessage(1, []byte(`{"type":"response.output_text.delta","response_id":"r1","item_id":"item_1","output_index":0,"content_index":0,"delta":"blocked_word"}`))
					} else if strings.Contains(string(msg), "second") {
						_ = ws.WriteMessage(1, []byte(`{"type":"response.created","response":{"id":"r2"}}`))
						_ = ws.WriteMessage(1, []byte(`{"type":"response.output_text.delta","response_id":"r2","item_id":"item_2","output_index":0,"content_index":0,"delta":"good answer"}`))
						_ = ws.WriteMessage(1, []byte(`{"type":"response.done","response":{"id":"r2","status":"completed","usage":{"total_tokens":7,"input_tokens":5,"output_tokens":2,"input_token_details":{"text_tokens":5},"output_token_details":{"text_tokens":2}}}}`))
						_ = ws.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
						return
					}
				case "response.cancel":
					sawCancel = true
					_ = ws.WriteMessage(1, []byte(`{"type":"response.done","response":{"id":"r1","status":"cancelled"}}`))
				}
			}
		}, func(client *websocket.Conn, _ *gin.Context) {
			_ = client.WriteMessage(1, []byte(`{"type":"response.create","response":{"instructions":"first"}}`))
			// Wait slightly or read client events until Blocked reply arrives, then send second round on SAME WebSocket!
			_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
			for {
				_, msg, err := client.ReadMessage()
				if err != nil {
					break
				}
				if strings.Contains(string(msg), "Blocked reply") {
					round1DoneReason = "blocked_received"
					_ = client.WriteMessage(1, []byte(`{"type":"response.create","response":{"instructions":"second"}}`))
					break
				}
			}
		})
		require.True(t, sawCancel)
		require.Equal(t, "blocked_received", round1DoneReason)
		require.Contains(t, strings.Join(received, "\n"), "good answer")
		require.NotContains(t, strings.Join(received, "\n"), "blocked_word")
	})

	t.Run("reply stop marks reply_stopped on single round end and allows free model zero quota", func(t *testing.T) {
		reports := make(chan string, 4)
		reportSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			reports <- string(b)
			w.WriteHeader(http.StatusOK)
		}))
		defer reportSrv.Close()

		// Free model (modelRatio=0) with confirmed tokens delivers exact usage and zero quota.
		instFree := fmt.Sprintf(`[{"id":"rt","name":"RT","plugin":"rp-rt-e2e","enabled":true,"global":true,"config":{"url":%q}}]`, reportSrv.URL)
		_, freeBilling, _, _ := runSession(t, instFree, 0, func(ws *websocket.Conn) {
			for {
				_, msg, err := ws.ReadMessage()
				if err != nil {
					return
				}
				if strings.Contains(string(msg), "free_round") {
					_ = ws.WriteMessage(1, []byte(`{"type":"response.created","response":{"id":"rf"}}`))
					_ = ws.WriteMessage(1, []byte(`{"type":"response.output_text.delta","response_id":"rf","item_id":"item_1","output_index":0,"content_index":0,"delta":"free answer"}`))
					_ = ws.WriteMessage(1, []byte(`{"type":"response.done","response":{"id":"rf","status":"completed","usage":{"total_tokens":30,"input_tokens":20,"output_tokens":10,"input_token_details":{"text_tokens":20},"output_token_details":{"text_tokens":10}}}}`))
					_ = ws.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
					return
				}
			}
		}, func(client *websocket.Conn, _ *gin.Context) {
			_ = client.WriteMessage(1, []byte(`{"type":"response.create","response":{"instructions":"free_round"}}`))
		})
		require.Equal(t, []int{0}, freeBilling.targets)
		select {
		case raw := <-reports:
			rep := gjson.Parse(raw)
			require.Equal(t, int64(20), rep.Get("usage.promptTokens").Int())
			require.Equal(t, int64(10), rep.Get("usage.completionTokens").Int())
			require.Equal(t, int64(0), rep.Get("cost.quota").Int())
		case <-time.After(2 * time.Second):
			require.FailNow(t, "missing free model report")
		}

		// Single-round reply stop ends with StreamEndReasonReplyStopped.
		instStop := `[{"id":"rt","name":"RT","plugin":"rp-rt-e2e","enabled":true,"global":true,"config":{"stop":"blocked_word"}}]`
		_, _, infoStop, reasonStop := runSession(t, instStop, 0, func(ws *websocket.Conn) {
			for {
				_, msg, err := ws.ReadMessage()
				if err != nil {
					return
				}
				switch gjson.GetBytes(msg, "type").Str {
				case "response.create":
					_ = ws.WriteMessage(1, []byte(`{"type":"response.created","response":{"id":"rs"}}`))
					_ = ws.WriteMessage(1, []byte(`{"type":"response.output_text.delta","response_id":"rs","item_id":"item_1","output_index":0,"content_index":0,"delta":"blocked_word"}`))
				case "response.cancel":
					_ = ws.WriteMessage(1, []byte(`{"type":"response.done","response":{"id":"rs","status":"cancelled"}}`))
					_ = ws.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
					return
				}
			}
		}, func(client *websocket.Conn, _ *gin.Context) {
			_ = client.WriteMessage(1, []byte(`{"type":"response.create","response":{"instructions":"stop_me"}}`))
		})
		require.Equal(t, relaycommon.StreamEndReasonReplyStopped, reasonStop)
		require.True(t, infoStop.StreamResult.Failed)
	})

	t.Run("write failure in ServerEvent exits without double settle", func(t *testing.T) {
		inst := `[{"id":"rt","name":"RT","plugin":"rp-rt-e2e","enabled":true,"global":true,"config":{"stop":"blocked_word"}}]`
		require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{request_plugin_setting.InstancesOption: inst}))
		t.Cleanup(func() {
			require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{request_plugin_setting.InstancesOption: "[]"}))
		})
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ws, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer ws.Close()
			_ = ws.WriteMessage(1, []byte(`{"type":"response.created","response":{"id":"r1"}}`))
			_ = ws.WriteMessage(1, []byte(`{"type":"response.output_text.delta","response_id":"r1","item_id":"item_1","output_index":0,"content_index":0,"delta":"blocked_word"}`))
			_ = ws.WriteMessage(1, []byte(`{"type":"response.done","response":{"id":"r1","status":"completed"}}`))
		}))
		defer upstream.Close()

		billing := &realtimePluginBilling{}
		finished := make(chan relaycommon.StreamEndReason, 1)
		proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			client, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
			if err != nil {
				return
			}
			// Force client write failure on downstream send
			_ = client.Close()
			target, handshake, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(upstream.URL, "http"), nil)
			if err != nil {
				return
			}
			c, _ := gin.CreateTestContext(w)
			c.Request = r
			requestplugin.StartRealtime(c)
			strict := true
			info := &relaycommon.RelayInfo{RelayFormat: types.RelayFormatOpenAIRealtime, ClientWs: client, TargetWs: target, Billing: billing,
				UserSetting: dto.UserSetting{StreamProtocolValidation: &strict}, ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "gpt-4o"}}
			service.BeginStreamAttempt(c, info)
			info.StreamSession.ObserveWebSocketHandshake(handshake, nil)
			_, _ = managedRealtimeHandler(c, info)
			finished <- info.StreamStatus.EndReason
		}))
		defer proxy.Close()

		client, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(proxy.URL, "http"), nil)
		require.NoError(t, err)
		client.Close()
		select {
		case reason := <-finished:
			require.Equal(t, relaycommon.StreamEndReasonClientGone, reason)
			require.Equal(t, 1, billing.reserves)
		case <-time.After(3 * time.Second):
			require.FailNow(t, "write failure did not exit cleanly")
		}
	})
}
