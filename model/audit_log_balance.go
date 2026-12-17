package model

import "strings"

// balanceAuditActions are audit actions that record a balance, top-up,
// redemption, subscription quota, or commission change. Cleanup keeps every
// matching row. Add a new money action here and cover it in the cleanup test.
var balanceAuditActions = []string{
	"user.quota_add",
	"user.quota_subtract",
	"user.quota_override",
	"user.topup_complete",
	"redemption.create",
	"redemption.update",
	"redemption.delete",
	"redemption.delete_batch",
	"redemption.delete_invalid",
	"subscription.bind",
	"subscription.plan_reset",
	"subscription.user_plan_reset",
	"subscription.user_quota_reset",
	"employee.performance_adjust",
	"employee.performance_revert",
}

// balanceAuditRoutes keep access-token rows whose action was not stored.
// /api/user/manage is intentionally absent: only the quota actions above are
// balance changes on that route.
var balanceAuditRoutes = []string{
	"/api/user/topup",
	"/api/user/topup/complete",
	"/api/user/topup/reconcile",
	"/api/user/topup/platform-status",
	"/api/user/pay",
	"/api/user/stripe/pay",
	"/api/user/creem/pay",
	"/api/user/waffo/pay",
	"/api/user/waffo-pancake/pay",
	"/api/user/alipay/pay",
	"/api/user/wechat/pay",
	"/api/user/infini/pay",
	"/api/user/aff_transfer",
	"/api/redemption/",
	"/api/redemption/batch",
	"/api/redemption/invalid",
	"/api/redemption/:id",
	"/api/subscription/balance/pay",
	"/api/subscription/epay/pay",
	"/api/subscription/stripe/pay",
	"/api/subscription/creem/pay",
	"/api/subscription/waffo-pancake/pay",
	"/api/subscription/admin/bind",
	"/api/subscription/admin/plans/:id/subscriptions/reset",
	"/api/subscription/admin/users/:id/subscriptions/reset",
}

// BalanceAuditActions returns the actions cleanup must retain.
func BalanceAuditActions() []string {
	return append([]string(nil), balanceAuditActions...)
}

// BalanceAuditRoutes returns the route templates cleanup must retain.
func BalanceAuditRoutes() []string {
	return append([]string(nil), balanceAuditRoutes...)
}

func sqlPlaceholders(n int) string {
	if n <= 0 {
		return "NULL"
	}
	return strings.TrimRight(strings.Repeat("?,", n), ",")
}

func auditNestedActionSQL(dialect string) string {
	switch dialect {
	case "postgres":
		return "COALESCE(other->'op'->>'action', '')"
	case "mysql":
		return "COALESCE(JSON_UNQUOTE(JSON_EXTRACT(other, '$.op.action')), '')"
	case "clickhouse":
		// No literal braces: clickhouse-go treats them as named parameters.
		return "JSONExtractString(toJSONString(other), 'op', 'action')"
	default:
		return "COALESCE(json_extract(other, '$.op.action'), '')"
	}
}

// OldAuditLogCleanupQuery is the only predicate used to count and delete old
// audit rows. Empty action, route, and nested action compare as empty strings.
func OldAuditLogCleanupQuery(dialect string, targetTimestamp int64) (string, []any) {
	actions := sqlPlaceholders(len(balanceAuditActions))
	routes := sqlPlaceholders(len(balanceAuditRoutes))
	clause := "created_at < ? AND NOT (COALESCE(action, '') IN (" + actions +
		") OR " + auditNestedActionSQL(dialect) + " IN (" + actions +
		") OR COALESCE(route, '') IN (" + routes + "))"
	args := make([]any, 0, 1+len(balanceAuditActions)*2+len(balanceAuditRoutes))
	args = append(args, targetTimestamp)
	for range 2 {
		for _, action := range balanceAuditActions {
			args = append(args, action)
		}
	}
	for _, route := range balanceAuditRoutes {
		args = append(args, route)
	}
	return clause, args
}
