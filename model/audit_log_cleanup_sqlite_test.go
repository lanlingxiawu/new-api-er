package model

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestCleanupPreservesBalanceOnSQLite(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "cleanup.db")), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	require.NoError(t, db.AutoMigrate(&AuditLog{}, &Log{}))
	previous := LOG_DB
	LOG_DB = db
	t.Cleanup(func() { LOG_DB = previous })

	cutoff := int64(1_700_000_000)
	ctx := context.Background()
	for i, action := range balanceAuditActions {
		require.NoError(t, db.Create(&AuditLog{
			EventId: "top-" + action, CreatedAt: cutoff - int64(i) - 1, Action: action, Success: i%2 == 0,
		}).Error)
		require.NoError(t, db.Create(&AuditLog{
			EventId: "nested-" + action, CreatedAt: cutoff - int64(i) - 100,
			Other: AuditOther{Op: &AuditOperation{Action: action}},
		}).Error)
	}
	for i, route := range balanceAuditRoutes {
		require.NoError(t, db.Create(&AuditLog{
			EventId: "route-" + strings.ReplaceAll(route, "/", "_"), CreatedAt: cutoff - 300 - int64(i), Route: route,
		}).Error)
	}
	deletable := []AuditLog{
		{EventId: "login", CreatedAt: cutoff - 1, Action: "login"},
		{EventId: "token", CreatedAt: cutoff - 2, Action: "access_token.use", Route: "/api/user/self"},
		{EventId: "channel", CreatedAt: cutoff - 3, Action: "channel.update", Route: "/api/channel/"},
		{EventId: "manage", CreatedAt: cutoff - 4, Action: "user.manage", Route: "/api/user/manage"},
		{EventId: "generic", CreatedAt: cutoff - 5, Action: "generic", Route: "/api/user/manage"},
		{EventId: "payment", CreatedAt: cutoff - 6, Action: "option.payment_compliance", Route: "/api/option/payment_compliance"},
		{EventId: "nested-manage", CreatedAt: cutoff - 7, Other: AuditOther{Op: &AuditOperation{Action: "user.manage"}}},
		{EventId: "empty", CreatedAt: cutoff - 8},
		{EventId: "boundary", CreatedAt: cutoff, Action: "user.quota_add"},
	}
	require.NoError(t, db.Create(&deletable).Error)
	require.NoError(t, db.Exec("UPDATE audit_logs SET other = ? WHERE event_id = ?", "not-json", "empty").Error)
	_, err = CountOldAuditLog(ctx, db, cutoff)
	require.Error(t, err, "malformed JSON must fail the cleanup instead of deleting every old row")
	require.NoError(t, db.Exec("UPDATE audit_logs SET other = ? WHERE event_id = ?", "{}", "empty").Error)
	require.NoError(t, db.Exec("UPDATE audit_logs SET other = NULL WHERE event_id = ?", "login").Error)

	total, err := CountOldAuditLog(ctx, db, cutoff)
	require.NoError(t, err)
	require.EqualValues(t, len(deletable)-1, total)
	var deleted int64
	for {
		n, err := DeleteOldAuditLogBatch(ctx, db, cutoff, 2)
		require.NoError(t, err)
		if n == 0 {
			break
		}
		require.LessOrEqual(t, n, int64(2))
		deleted += n
	}
	require.EqualValues(t, len(deletable)-1, deleted)
	var remaining int64
	require.NoError(t, db.Model(&AuditLog{}).Where("event_id = ?", "boundary").Count(&remaining).Error)
	require.EqualValues(t, 1, remaining)
	require.NoError(t, db.Model(&AuditLog{}).Where("event_id = ?", "manage").Count(&remaining).Error)
	require.Zero(t, remaining)
	require.NoError(t, db.Model(&AuditLog{}).Where("event_id LIKE ?", "top-%").Count(&remaining).Error)
	require.EqualValues(t, len(balanceAuditActions), remaining)
	require.NoError(t, db.Model(&AuditLog{}).Where("event_id LIKE ?", "nested-%").Count(&remaining).Error)
	require.EqualValues(t, len(balanceAuditActions), remaining)
	require.NoError(t, db.Model(&AuditLog{}).Where("event_id LIKE ?", "route-%").Count(&remaining).Error)
	require.EqualValues(t, len(balanceAuditRoutes), remaining)

	for _, logType := range []int{LogTypeUnknown, LogTypeTopup, LogTypeConsume, LogTypeManage, LogTypeSystem, LogTypeError, LogTypeRefund} {
		require.NoError(t, db.Create(&Log{UserId: 7, CreatedAt: cutoff - 1, Type: logType}).Error)
	}
	require.NoError(t, db.Create(&Log{UserId: 7, CreatedAt: cutoff, Type: LogTypeConsume}).Error)
	counted, err := CountOldLog(ctx, cutoff)
	require.NoError(t, err)
	require.EqualValues(t, 6, counted)
	removed, err := DeleteOldLogBatch(ctx, cutoff, 3)
	require.NoError(t, err)
	require.EqualValues(t, 3, removed)
	removed, err = DeleteOldLogBatch(ctx, cutoff, 10)
	require.NoError(t, err)
	require.EqualValues(t, 3, removed)
	removed, err = DeleteOldLogBatch(ctx, cutoff, 10)
	require.NoError(t, err)
	require.Zero(t, removed)
	var types []int
	require.NoError(t, db.Model(&Log{}).Order("id").Pluck("type", &types).Error)
	require.Equal(t, []int{LogTypeTopup, LogTypeConsume}, types)

	clause, args := OldAuditLogCleanupQuery(db.Dialector.Name(), cutoff)
	var plan []struct{ Detail string }
	require.NoError(t, db.Raw("EXPLAIN QUERY PLAN SELECT id FROM audit_logs WHERE "+clause+" ORDER BY created_at, event_id LIMIT 100", args...).Scan(&plan).Error)
	joined := ""
	for _, row := range plan {
		joined += row.Detail + "\n"
	}
	require.Contains(t, strings.ToLower(joined), "idx_audit_time_event", joined)
}
