package model

import (
	"context"
	"strings"
	"testing"

	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestTokenLogsByRequestIDsQuery_DoesNotSortInDatabase(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{DryRun: true})
	require.NoError(t, err)

	stmt := tokenLogsByRequestIDsQuery(db, 42, []string{"req-1", "req-2"}, LogTypeConsume).Find(&[]*Log{}).Statement
	sql := strings.ToUpper(stmt.SQL.String())
	assert.Contains(t, sql, "REQUEST_ID IN")
	assert.Contains(t, sql, "TOKEN_ID =")
	assert.Contains(t, sql, "TYPE =")
	assert.NotContains(t, sql, "ORDER BY", "DB-side ORDER BY makes PostgreSQL abandon idx_logs_request_id")
}

func TestGetLogByTokenIdAndRequestIdsWithContext(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&Log{}))

	prevLogDB := LOG_DB
	LOG_DB = db
	t.Cleanup(func() { LOG_DB = prevLogDB })

	rows := []*Log{
		{
			UserId:           1,
			TokenId:          100,
			Type:             LogTypeConsume,
			ModelName:        "gpt-5",
			PromptTokens:     389301,
			CompletionTokens: 1542,
			Quota:            1234,
			RequestId:        "req-a",
			ChannelName:      "secret-upstream-channel",
			CreatedAt:        1700000100,
			Other:            `{"cache_tokens":389298,"admin_info":{"internal":"hidden"},"root_info":{"raw":"secret"}}`,
		},
		{
			UserId:    1,
			TokenId:   100,
			Type:      LogTypeError,
			ModelName: "gpt-5",
			RequestId: "req-a",
			CreatedAt: 1700000050,
		},
		{
			UserId:           1,
			TokenId:          100,
			Type:             LogTypeConsume,
			ModelName:        "claude-sonnet-4-6",
			PromptTokens:     500,
			CompletionTokens: 120,
			RequestId:        "req-b",
			CreatedAt:        1700000200,
		},
		{
			UserId:           2,
			TokenId:          200, // different token
			Type:             LogTypeConsume,
			ModelName:        "gpt-5",
			PromptTokens:     999,
			CompletionTokens: 888,
			RequestId:        "req-other-token",
			CreatedAt:        1700000300,
		},
	}
	for _, r := range rows {
		require.NoError(t, db.Create(r).Error)
	}

	// Multi-ID lookup: returns newest first (req-b, then req-a consume, then req-a error),
	// isolates token 200, and strips sensitive admin_info/root_info/channel_name via formatUserLogs.
	got, err := GetLogByTokenIdAndRequestIdsWithContext(context.Background(), 100, []string{"req-a", "req-b", "req-other-token"}, LogTypeUnknown)
	require.NoError(t, err)
	require.Len(t, got, 3)
	assert.Equal(t, "req-b", got[0].RequestId)
	assert.Equal(t, "req-a", got[1].RequestId)
	assert.Equal(t, LogTypeConsume, got[1].Type)
	assert.Equal(t, "req-a", got[2].RequestId)
	assert.Equal(t, LogTypeError, got[2].Type)
	assert.Empty(t, got[1].ChannelName, "formatUserLogs must strip channel_name")
	assert.NotContains(t, got[1].Other, "admin_info", "formatUserLogs must strip admin_info")
	assert.NotContains(t, got[1].Other, "root_info", "formatUserLogs must strip root_info")
	assert.Contains(t, got[1].Other, `"cache_tokens":389298`)

	// Type filter: only consume logs.
	gotConsume, err := GetLogByTokenIdAndRequestIdsWithContext(context.Background(), 100, []string{"req-a"}, LogTypeConsume)
	require.NoError(t, err)
	require.Len(t, gotConsume, 1)
	assert.Equal(t, 389301, gotConsume[0].PromptTokens)
	assert.Equal(t, 1542, gotConsume[0].CompletionTokens)

	// Cross-token isolation: returns empty non-nil slice.
	gotOther, err := GetLogByTokenIdAndRequestIdsWithContext(context.Background(), 100, []string{"req-other-token"}, LogTypeUnknown)
	require.NoError(t, err)
	assert.NotNil(t, gotOther)
	assert.Empty(t, gotOther)
}
