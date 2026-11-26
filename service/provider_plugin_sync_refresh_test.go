package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestManagementAndScheduledHooksUseRefreshedCredential(t *testing.T) {
	useNodeSync(t)
	plugin := registerScheduledPlugin(t, `
export function refresh() {
  return {credential: {access: "renewed"}, expiresAt: utils.unixNow() + 3600};
}
export function scheduled(ctx) {
  if (ctx.credential.access !== "renewed") throw new Error("stale credential");
  return {next: 120, balance: {amount: 17, currency: "USD"}};
}`)
	for _, operation := range []string{"model-list", "scheduled"} {
		t.Run(operation, func(t *testing.T) {
			line := expiringLine(t, plugin.Meta.Key, "fixture", operation, time.Now().Add(10*time.Second).Unix())
			channel := createProviderChannel(t, plugin.Meta.Key, "https://vendor.example", line, false)
			if operation == "model-list" {
				selected, err := PluginModelListKey(context.Background(), channel, plugin)
				require.NoError(t, err)
				require.NotEqual(t, line, selected)
				require.Equal(t, storedChannel(t, channel.Id).Key, selected)
			} else {
				_, _, _, err := runScheduledPlugin(context.Background(), channel, plugin, 0, line, "timer")
				require.NoError(t, err)
				require.Equal(t, 17.0, storedChannel(t, channel.Id).Balance)
			}
			require.JSONEq(t, `{"access":"renewed"}`, string(storedCredential(t, channel.Id, 0).Data))
		})
	}
}
