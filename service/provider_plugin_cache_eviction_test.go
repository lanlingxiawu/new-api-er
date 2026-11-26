package service

import (
	"strconv"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/stretchr/testify/require"
)

func TestPluginTokenCacheEvictsExpiredFirst(t *testing.T) {
	cache := pluginTokenCache{tokens: make(map[string]*cachedPluginToken)}
	for n := range pluginTokenCacheLimit {
		cache.store(strconv.Itoa(n), jsplugin.ExchangedToken{})
	}
	const expiredKey = "1"
	cache.store(expiredKey, jsplugin.ExchangedToken{ExpiresAt: time.Now().Unix() - 1})
	cache.store("next", jsplugin.ExchangedToken{})
	require.NotContains(t, cache.tokens, expiredKey)
	require.Contains(t, cache.tokens, "0")
	cache.store("later", jsplugin.ExchangedToken{})
	require.NotContains(t, cache.tokens, "0")
	require.Len(t, cache.eviction, pluginTokenCacheLimit)
}
