package providerplugin

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
)

const wsPluginSrc = `
export const meta = {
  apiVersion: 1, key: "ws-gate-test", name: "WS Gate Test", version: "1.0.0", author: {name: "Test"},
  relay: [{incoming_path: "/v1/chat/completions", upstream_path: "/ws", converter: "plugin"}],
};
export function convertRequest(ctx, req) {
  return {websocket: {path: "/ws", messages: [{text: JSON.stringify(req.body)}]}};
}
export function convertResponse(ctx, res) {
  return {status: res.status, body: JSON.parse(res.body)};
}
export function convertStreamEvent(ctx, ev) {
  const msg = JSON.parse(ev.data);
  if (msg.err) {
    return {error: {status: 502, message: msg.err, type: "upstream_error"}};
  }
  return {events: [{data: JSON.stringify({id: "1", choices: [{index: 0, delta: {content: msg.text}}]})}]};
}
`

// TestOpenWebSocketObservesStreamGate verifies openWebSocket activates StreamSession
// and StreamResponseGate on a 200 stream and leaves them closed on upstream errors.
func TestOpenWebSocketObservesStreamGate(t *testing.T) {
	oldTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 5
	t.Cleanup(func() { constant.StreamingTimeout = oldTimeout })

	plugin, err := jsplugin.NewRegistry().Register(wsPluginSrc, jsplugin.Options{})
	require.NoError(t, err)

	for _, failUpstream := range []bool{false, true} {
		name := "200 activates gate"
		if failUpstream {
			name = "upstream error keeps gate closed"
		}
		t.Run(name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ws, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
				if err != nil {
					return
				}
				defer ws.Close()
				_, _, err = ws.ReadMessage()
				if err != nil {
					return
				}
				if failUpstream {
					_ = ws.WriteMessage(websocket.TextMessage, []byte(`{"err":"bad upstream"}`))
					return
				}
				_ = ws.WriteMessage(websocket.TextMessage, []byte(`{"text":"hello"}`))
				_ = ws.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
			}))
			defer upstream.Close()

			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{}`))
			strict := true
			info := &relaycommon.RelayInfo{
				IsStream:       true,
				RelayFormat:    types.RelayFormatOpenAI,
				RelayMode:      relayconstant.RelayModeChatCompletions,
				RequestURLPath: "/v1/chat/completions",
				UserSetting:    dto.UserSetting{StreamProtocolValidation: &strict},
				ChannelMeta: &relaycommon.ChannelMeta{
					ChannelType:          constant.ChannelTypeTaskPlugin,
					ChannelId:            910_002,
					ChannelBaseUrl:       upstream.URL,
					UpstreamModelName:    "test-model",
					ChannelOtherSettings: dto.ChannelOtherSettings{AdvancedCustom: plugin.Meta.ChannelRelayConfig(nil, nil)},
				},
			}
			gate := &relaycommon.StreamResponseGate{}
			session := relaycommon.NewStreamSession(types.RelayFormatOpenAI)
			session.ResponseGate = gate
			session.BindContext(c.Request.Context())
			info.StreamResponseGate = gate
			info.StreamSession = session

			adaptor := &Adaptor{plugin: plugin}
			adaptor.Init(info)

			converted := jsplugin.ConvertedRequest{
				WebSocket: &jsplugin.WebSocketRequest{
					Path:     "/ws",
					Messages: []jsplugin.WebSocketMessage{{Text: `{"prompt":"hi"}`}},
				},
			}
			rawResp, err := adaptor.openWebSocket(c, info, converted)
			require.NoError(t, err)
			resp, ok := rawResp.(*http.Response)
			require.True(t, ok)
			defer resp.Body.Close()
			_, _ = io.ReadAll(resp.Body)

			if failUpstream {
				require.Equal(t, http.StatusBadGateway, resp.StatusCode)
				require.False(t, gate.AllowsStream())
				require.False(t, session.Snapshot().Accepted)
			} else {
				require.Equal(t, http.StatusOK, resp.StatusCode)
				require.True(t, gate.AllowsStream())
				require.True(t, session.Snapshot().Accepted)
			}
		})
	}
}
