package router

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/stretchr/testify/require"
)

func TestRelayRetriesRejectedExpiringCredential(t *testing.T) {
	h := newRelayHarness(t)
	const key = "async-rejected"
	registerRotatingPlugin(t, key, "")
	h.upstream.respond = rejectOldCredential(http.StatusUnauthorized, "{}")
	h.install(t, h.pluginChannel(key, credentialFor(t, key, time.Now().Add(25*time.Second).Unix())))

	outcome := h.post(t, "/v1/chat/completions", relayTestBody)
	require.Equal(t, http.StatusOK, outcome.status, outcome.body)
	requests := h.upstream.captured()
	require.Len(t, requestsTo(requests, "/oauth/token"), 1)
	var sent []string
	for _, request := range requests {
		if request.URL != "/oauth/token" {
			sent = append(sent, request.Header.Get("Authorization"))
		}
	}
	require.Equal(t, []string{"Bearer old-access", "Bearer new-access"}, sent)
}

func TestRelayCredentialRefreshDoesNotBlockRequests(t *testing.T) {
	for _, tc := range []struct {
		name         string
		remaining    time.Duration
		refreshFails bool
	}{
		{"valid", 25 * time.Second, false},
		{"expired", -time.Minute, false},
		{"valid-failed-refresh", 25 * time.Second, true},
		{"expired-failed-refresh", -time.Minute, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newRelayHarness(t)
			key := "async-" + tc.name
			registerRotatingPlugin(t, key, "")
			started := make(chan struct{})
			release := make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			t.Cleanup(func() { unblock(); h.waitIdle(t) })
			signal := sync.OnceFunc(func() { close(started) })
			h.upstream.respond = func(w http.ResponseWriter, _ int, request capturedRequest) {
				if request.URL != "/oauth/token" {
					writeChat(w, request)
					return
				}
				signal()
				<-release
				if tc.refreshFails {
					w.WriteHeader(http.StatusBadGateway)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, "{}")
			}
			line := credentialFor(t, key, time.Now().Add(tc.remaining).Unix())
			channel := h.install(t, h.pluginChannel(key, line))
			plugin, ok := service.PluginOfChannel(channel)
			require.True(t, ok)
			var tokenBefore model.Token
			require.NoError(t, model.DB.First(&tokenBefore, h.tokenID).Error)

			// The usual harness.post waits for background workers. Observe the
			// client response directly while the refresh endpoint is held open.
			client := &http.Client{Timeout: 5 * time.Second}
			req, err := http.NewRequest(http.MethodPost, h.gateway.URL+"/v1/chat/completions", strings.NewReader(relayTestBody))
			require.NoError(t, err)
			req.Header.Set("Authorization", "Bearer "+relayTestToken)
			req.Header.Set("Content-Type", "application/json")
			resp, err := client.Do(req)
			require.NoError(t, err)
			body, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			require.NoError(t, err)
			require.NotContains(t, string(body), "old-refresh")
			require.NotContains(t, string(body), "refresh failed with")
			if tc.remaining > 0 {
				require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
			} else {
				require.GreaterOrEqual(t, resp.StatusCode, 400)
			}
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("credential refresh did not start")
			}

			type selection struct {
				line string
				err  error
			}
			const callers = 24
			selected := make(chan selection, callers)
			for range callers {
				go func() {
					value, err := service.RelayPluginCredentialLine(plugin, channel.Id, 0, line)
					selected <- selection{value, err}
				}()
			}
			deadline := time.After(5 * time.Second)
			for range callers {
				select {
				case got := <-selected:
					if tc.remaining > 0 {
						require.NoError(t, got.err)
						require.Equal(t, line, got.line)
					} else {
						require.ErrorIs(t, got.err, service.ErrPluginCredentialRefreshFailed)
						require.Empty(t, got.line)
					}
				case <-deadline:
					t.Fatal("credential selection waited for the refresh")
				}
			}
			unblock()
			h.waitIdle(t)
			requests := h.upstream.captured()
			require.Len(t, requestsTo(requests, "/oauth/token"), 1)
			if tc.remaining > 0 {
				require.Len(t, requests, 2)
				for _, request := range requests {
					if request.URL != "/oauth/token" {
						require.Equal(t, "Bearer old-access", request.Header.Get("Authorization"))
					}
				}
			} else {
				require.Len(t, requests, 1, "expired credentials must not reach the chat endpoint")
				var after model.Token
				require.NoError(t, model.DB.First(&after, h.tokenID).Error)
				require.Equal(t, tokenBefore.RemainQuota, after.RemainQuota)
			}
			stored, err := model.GetChannelById(channel.Id, true)
			require.NoError(t, err)
			if tc.refreshFails {
				require.Equal(t, line, stored.Key)
			} else {
				require.Contains(t, stored.Key, "new-access")
			}
		})
	}
}
