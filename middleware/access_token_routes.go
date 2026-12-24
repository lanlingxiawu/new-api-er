package middleware

import (
	"fmt"
	"maps"
	"slices"
	"sync"

	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/service/authz"
)

type accessTokenRuleKind int

const (
	// accessTokenRuleScope requires the token to carry scope.
	accessTokenRuleScope accessTokenRuleKind = iota + 1
	// accessTokenRuleAny accepts every valid scoped token; the handler applies
	// its own checks.
	accessTokenRuleAny
	// accessTokenRuleSession rejects every access token, legacy ones included.
	accessTokenRuleSession
)

type accessTokenRouteRule struct {
	kind  accessTokenRuleKind
	scope string
}

var (
	accessTokenAnyRule     = accessTokenRouteRule{kind: accessTokenRuleAny}
	accessTokenSessionRule = accessTokenRouteRule{kind: accessTokenRuleSession}
)

func accessTokenScopeRule(scope string) accessTokenRouteRule {
	return accessTokenRouteRule{kind: accessTokenRuleScope, scope: scope}
}

// accessTokenRouteRules declares the token rule of every dashboard route that
// is not guarded by RequirePermission, keyed by method and gin full path.
// Casbin-guarded routes declare themselves through
// DeclareAccessTokenPermissionRoute when they are registered.
var accessTokenRouteRules = map[string]accessTokenRouteRule{
	"DELETE /api/audit/security/alerts/:id":                accessTokenSessionRule,
	"POST /api/audit/security/alerts/cleanup":              accessTokenSessionRule,
	"GET /api/audit/security/alerts/export":                accessTokenSessionRule,
	"POST /api/audit/security/alerts/:id/archive":          accessTokenSessionRule,
	"GET /api/audit/security/alerts/:id/relations":         accessTokenSessionRule,
	"GET /api/audit/security/ip-reasons":                   accessTokenSessionRule,
	"GET /api/audit/security/assignees":                    accessTokenSessionRule,
	"POST /api/audit/self/export/jobs":                     accessTokenSessionRule,
	"GET /api/audit/self/export/jobs":                      accessTokenSessionRule,
	"GET /api/audit/self/export/jobs/:job_id":              accessTokenSessionRule,
	"DELETE /api/audit/self/export/jobs/:job_id":           accessTokenSessionRule,
	"GET /api/audit/self/export/jobs/:job_id/download-url": accessTokenSessionRule,
	"GET /api/audit/security/ip-markers":                   accessTokenSessionRule,
	"GET /api/audit/security/ip-records":                   accessTokenSessionRule,
	"GET /api/audit/self/routes":                           accessTokenScopeRule("usage:read"),
	"GET /api/audit/security/alerts":                       accessTokenSessionRule,
	"GET /api/audit/security/pending-count":                accessTokenSessionRule,
	"GET /api/audit/self/security/alerts":                  accessTokenSessionRule,
	"GET /api/audit/self/security/alerts/:id":              accessTokenSessionRule,
	"GET /api/audit/self/security/unread-count":            accessTokenSessionRule,
	"GET /api/audit/security/alerts/:id":                   accessTokenSessionRule,
	"GET /api/audit/security/summary":                      accessTokenSessionRule,
	"GET /api/audit/security/health":                       accessTokenSessionRule,
	"POST /api/audit/security/alerts/:id/actions":          accessTokenSessionRule,
	"POST /api/audit/security/alerts/:id/responses":        accessTokenSessionRule,
	// Fork endpoints require a dashboard session; existing role and Casbin gates still apply.
	"DELETE /api/admin/channel/cost/:channel_id":                                  accessTokenSessionRule,
	"DELETE /api/admin/customer/:id":                                              accessTokenSessionRule,
	"DELETE /api/admin/employee-export/templates/:id":                             accessTokenSessionRule,
	"DELETE /api/admin/employee/:id":                                              accessTokenSessionRule,
	"DELETE /api/admin/employee/:id/customer/:user_id":                            accessTokenScopeRule("user:employee_assign"),
	"DELETE /api/admin/employee/tiers/:id":                                        accessTokenSessionRule,
	"DELETE /api/log/export/jobs/:job_id":                                         accessTokenSessionRule,
	"DELETE /api/log/export/templates/:id":                                        accessTokenSessionRule,
	"DELETE /api/node-pool/nodes/:node_name":                                      accessTokenSessionRule,
	"DELETE /api/request-log/":                                                    accessTokenSessionRule,
	"DELETE /api/request-log/all":                                                 accessTokenSessionRule,
	"DELETE /api/user/employee/export/jobs/:job_id":                               accessTokenSessionRule,
	"GET /api/admin/channel/cost":                                                 accessTokenSessionRule,
	"GET /api/admin/customer":                                                     accessTokenSessionRule,
	"GET /api/admin/customer/:id":                                                 accessTokenSessionRule,
	"GET /api/admin/customer/quota-logs":                                          accessTokenSessionRule,
	"GET /api/admin/employee":                                                     accessTokenScopeRule("user:employee_read"),
	"GET /api/admin/employee-export/columns":                                      accessTokenSessionRule,
	"GET /api/admin/employee-export/templates":                                    accessTokenSessionRule,
	"GET /api/admin/employee-export/templates/:id":                                accessTokenSessionRule,
	"GET /api/admin/employee/:id/customers":                                       accessTokenSessionRule,
	"GET /api/admin/employee/commission":                                          accessTokenSessionRule,
	"GET /api/admin/employee/commission/calendar":                                 accessTokenSessionRule,
	"GET /api/admin/employee/commission/channels":                                 accessTokenSessionRule,
	"GET /api/admin/employee/commission/monthly":                                  accessTokenSessionRule,
	"GET /api/admin/employee/commission/monthly-export":                           accessTokenSessionRule,
	"GET /api/admin/employee/commission/summary":                                  accessTokenSessionRule,
	"GET /api/admin/employee/consumption-cost-ledger":                             accessTokenSessionRule,
	"GET /api/admin/employee/consumption-cost-ledger/export/:job_id":              accessTokenSessionRule,
	"GET /api/admin/employee/consumption-cost-ledger/export/:job_id/download-url": accessTokenSessionRule,
	"GET /api/admin/employee/consumption-cost-ledger/fallback/backfill-result":    accessTokenSessionRule,
	"GET /api/admin/employee/consumption-cost-ledger/fallback/status":             accessTokenSessionRule,
	"GET /api/admin/employee/consumption-cost-ledger/stats":                       accessTokenSessionRule,
	"GET /api/admin/employee/overview":                                            accessTokenSessionRule,
	"GET /api/admin/employee/overview/channels":                                   accessTokenSessionRule,
	"GET /api/admin/employee/tiers":                                               accessTokenSessionRule,
	"GET /api/admin/employee/tiers/logs":                                          accessTokenSessionRule,
	"GET /api/admin/employee/tiers/reset-config":                                  accessTokenSessionRule,
	"GET /api/admin/system/ledger-pipeline/status":                                accessTokenSessionRule,
	"GET /api/admin/system/relay-log-pipeline/status":                             accessTokenSessionRule,
	"GET /api/channel/veridrop/results":                                           accessTokenSessionRule,
	"GET /api/channel/veridrop/results/:id":                                       accessTokenSessionRule,
	"GET /api/channel/veridrop/targets":                                           accessTokenSessionRule,
	"GET /api/channel/veridrop/tasks":                                             accessTokenSessionRule,
	"GET /api/group/:group/models":                                                accessTokenSessionRule,
	"GET /api/log":                                                                accessTokenSessionRule,
	"GET /api/log/claude-diagnostic":                                              accessTokenSessionRule,
	"GET /api/log/employee":                                                       accessTokenSessionRule,
	"GET /api/log/employee/stat":                                                  accessTokenSessionRule,
	"GET /api/log/export/columns":                                                 accessTokenSessionRule,
	"GET /api/log/export/estimate":                                                accessTokenSessionRule,
	"GET /api/log/export/jobs":                                                    accessTokenSessionRule,
	"GET /api/log/export/jobs/:job_id":                                            accessTokenSessionRule,
	"GET /api/log/export/jobs/:job_id/download-url":                               accessTokenSessionRule,
	"GET /api/log/export/options":                                                 accessTokenSessionRule,
	"GET /api/log/export/templates":                                               accessTokenSessionRule,
	"GET /api/log/upstream/channels":                                              accessTokenSessionRule,
	"GET /api/node-pool/nodes":                                                    accessTokenSessionRule,
	"GET /api/node-pool/nodes/:node_name/accounts":                                accessTokenSessionRule,
	"GET /api/option/business-stats-circuit-breaker/status":                       accessTokenSessionRule,
	"GET /api/option/db-pool/stats":                                               accessTokenSessionRule,
	"GET /api/option/group-retry/status":                                          accessTokenSessionRule,
	"GET /api/option/relay-error-display/presets":                                 accessTokenSessionRule,
	"GET /api/option/relay-error-display/status":                                  accessTokenSessionRule,
	"GET /api/price_monitor/channels":                                             accessTokenSessionRule,
	"GET /api/price_monitor/inconsistencies":                                      accessTokenSessionRule,
	"GET /api/price_monitor/results":                                              accessTokenSessionRule,
	"GET /api/price_monitor/status":                                               accessTokenSessionRule,
	"GET /api/request-log/":                                                       accessTokenSessionRule,
	"GET /api/request-log/:id":                                                    accessTokenSessionRule,
	"GET /api/system-info/pprof-status":                                           accessTokenSessionRule,
	"GET /api/system-info/pprof/*name":                                            accessTokenSessionRule,
	"GET /api/user/employee/commission":                                           accessTokenSessionRule,
	"GET /api/user/employee/commission/calendar":                                  accessTokenSessionRule,
	"GET /api/user/employee/commission/monthly":                                   accessTokenSessionRule,
	"GET /api/user/employee/commission/summary":                                   accessTokenSessionRule,
	"GET /api/user/employee/customers":                                            accessTokenSessionRule,
	"GET /api/user/employee/customers/audit":                                      accessTokenSessionRule,
	"GET /api/user/employee/customers/security/alerts":                            accessTokenSessionRule,
	"GET /api/user/employee/customers/security/pending-count":                     accessTokenSessionRule,
	"GET /api/user/employee/customers/:id":                                        accessTokenSessionRule,
	"GET /api/user/employee/customers/:id/audit":                                  accessTokenSessionRule,
	"GET /api/user/employee/customers/:id/security/alerts":                        accessTokenSessionRule,
	"GET /api/user/employee/customers/:id/security/alerts/:alert_id":              accessTokenSessionRule,
	"GET /api/user/employee/customers/quota-logs":                                 accessTokenSessionRule,
	"GET /api/user/employee/export/capabilities":                                  accessTokenSessionRule,
	"GET /api/user/employee/export/jobs":                                          accessTokenSessionRule,
	"GET /api/user/employee/export/jobs/:job_id":                                  accessTokenSessionRule,
	"GET /api/user/employee/export/jobs/:job_id/download-url":                     accessTokenSessionRule,
	"GET /api/user/employee/export/options":                                       accessTokenSessionRule,
	"GET /api/user/employee/profile":                                              accessTokenSessionRule,
	"GET /api/user/topup/export":                                                  accessTokenSessionRule,
	"GET /api/user/topup/self/export":                                             accessTokenSessionRule,
	"GET /api/user/wechat/order":                                                  accessTokenSessionRule,
	"POST /api/admin/channel/cost":                                                accessTokenSessionRule,
	"POST /api/admin/customer":                                                    accessTokenSessionRule,
	"POST /api/admin/employee":                                                    accessTokenSessionRule,
	"POST /api/admin/employee-export/templates":                                   accessTokenSessionRule,
	"POST /api/admin/employee/:id/assign-customer":                                accessTokenScopeRule("user:employee_assign"),
	"POST /api/admin/employee/:id/performance":                                    accessTokenSessionRule,
	"POST /api/admin/employee/:id/tier":                                           accessTokenSessionRule,
	"POST /api/admin/employee/consumption-cost-ledger/export":                     accessTokenSessionRule,
	"POST /api/admin/employee/consumption-cost-ledger/fallback/backfill":          accessTokenSessionRule,
	"POST /api/admin/employee/performance/:logId/revert":                          accessTokenSessionRule,
	"POST /api/admin/employee/tiers":                                              accessTokenSessionRule,
	"POST /api/admin/employee/tiers/reset-now":                                    accessTokenSessionRule,
	"POST /api/admin/employee/tiers/switch-period":                                accessTokenSessionRule,
	"POST /api/admin/system/relay-log-pipeline/replay":                            accessTokenSessionRule,
	"POST /api/channel/veridrop/detect":                                           accessTokenSessionRule,
	"POST /api/channel/veridrop/detect_batch":                                     accessTokenSessionRule,
	"POST /api/channel/veridrop/detect_enabled":                                   accessTokenSessionRule,
	"POST /api/channel/veridrop/detect_manual":                                    accessTokenSessionRule,
	"POST /api/channel/veridrop/manual_models":                                    accessTokenSessionRule,
	"POST /api/channel/veridrop/results/cleanup":                                  accessTokenSessionRule,
	"POST /api/log/self/export/jobs":                                              accessTokenSessionRule,
	"GET /api/log/self/export/jobs":                                               accessTokenSessionRule,
	"GET /api/log/self/export/jobs/:job_id":                                       accessTokenSessionRule,
	"DELETE /api/log/self/export/jobs/:job_id":                                    accessTokenSessionRule,
	"GET /api/log/self/export/jobs/:job_id/download-url":                          accessTokenSessionRule,
	"POST /api/log/export/jobs":                                                   accessTokenSessionRule,
	"POST /api/log/export/templates":                                              accessTokenSessionRule,
	"POST /api/log/upstream/query":                                                accessTokenSessionRule,
	"POST /api/option/relay-error-display/preview":                                accessTokenSessionRule,
	"POST /api/price_monitor/apply_price":                                         accessTokenSessionRule,
	"POST /api/price_monitor/evaluate":                                            accessTokenSessionRule,
	"POST /api/price_monitor/preview_price":                                       accessTokenSessionRule,
	"POST /api/price_monitor/public_query":                                        accessTokenSessionRule,
	"POST /api/price_monitor/run":                                                 accessTokenSessionRule,
	"POST /api/user/alipay/amount":                                                accessTokenSessionRule,
	"POST /api/user/alipay/pay":                                                   accessTokenSessionRule,
	"POST /api/user/employee/customers":                                           accessTokenSessionRule,
	"POST /api/user/employee/customers/:id/security/alerts/:alert_id/actions":     accessTokenSessionRule,
	"POST /api/user/employee/export/estimate":                                     accessTokenSessionRule,
	"POST /api/user/employee/export/jobs":                                         accessTokenSessionRule,
	"POST /api/user/infini/amount":                                                accessTokenSessionRule,
	"POST /api/user/infini/pay":                                                   accessTokenSessionRule,
	"POST /api/user/topup/platform-status":                                        accessTokenSessionRule,
	"POST /api/user/wechat/amount":                                                accessTokenSessionRule,
	"POST /api/user/wechat/pay":                                                   accessTokenSessionRule,
	"PUT /api/admin/customer/:id":                                                 accessTokenSessionRule,
	"PUT /api/admin/customer/:id/user":                                            accessTokenSessionRule,
	"PUT /api/admin/employee-export/templates/:id":                                accessTokenSessionRule,
	"PUT /api/admin/employee/:id":                                                 accessTokenSessionRule,
	"PUT /api/admin/employee/tiers/:id":                                           accessTokenSessionRule,
	"PUT /api/log/export/templates/:id":                                           accessTokenSessionRule,
	"PUT /api/option/group":                                                       accessTokenSessionRule,
	"PUT /api/price_monitor/channels/:id/cost_ratio":                              accessTokenSessionRule,
	"PUT /api/price_monitor/settings":                                             accessTokenSessionRule,
	"PUT /api/user/employee/customers/:id":                                        accessTokenSessionRule,

	// router/api-router.go: top level
	"GET /api/models":                     accessTokenScopeRule("profile:read"),
	"GET /api/status/test":                accessTokenScopeRule("log:read"),
	"GET /api/pricing":                    accessTokenAnyRule,
	"GET /api/perf-metrics/summary":       accessTokenAnyRule,
	"GET /api/perf-metrics":               accessTokenAnyRule,
	"GET /api/rankings":                   accessTokenAnyRule,
	"POST /api/oauth/state":               accessTokenSessionRule,
	"POST /api/oauth/email/bind/start":    accessTokenScopeRule("account_security:write"),
	"POST /api/oauth/email/bind/resend":   accessTokenScopeRule("account_security:write"),
	"POST /api/oauth/email/bind":          accessTokenScopeRule("account_security:write"),
	"POST /api/oauth/wechat/bind":         accessTokenScopeRule("account_security:write"),
	"POST /api/oauth/telegram/bind/start": accessTokenSessionRule,
	"GET /api/oauth/:provider":            accessTokenSessionRule,
	"GET /api/verify/methods":             accessTokenAnyRule,
	"POST /api/verify":                    accessTokenAnyRule,

	// router/api-router.go: /api/user (self)
	"GET /api/user/sessions":                       accessTokenSessionRule,
	"DELETE /api/user/sessions/:sid":               accessTokenSessionRule,
	"POST /api/user/sessions/revoke-others":        accessTokenSessionRule,
	"GET /api/user/self/groups":                    accessTokenScopeRule("profile:read"),
	"GET /api/user/self":                           accessTokenScopeRule("profile:read"),
	"GET /api/user/models":                         accessTokenScopeRule("profile:read"),
	"PUT /api/user/self":                           accessTokenScopeRule("profile:write"),
	"DELETE /api/user/self":                        accessTokenScopeRule("account_security:write"),
	"GET /api/user/access_tokens":                  accessTokenSessionRule,
	"GET /api/user/access_tokens/catalog":          accessTokenSessionRule,
	"GET /api/user/access_tokens/scopes":           accessTokenSessionRule,
	"POST /api/user/access_tokens":                 accessTokenSessionRule,
	"PATCH /api/user/access_tokens/:id":            accessTokenSessionRule,
	"DELETE /api/user/access_tokens/:id":           accessTokenSessionRule,
	"DELETE /api/user/access_tokens/legacy":        accessTokenSessionRule,
	"GET /api/user/passkey":                        accessTokenScopeRule("account_security:read"),
	"POST /api/user/passkey/register/begin":        accessTokenScopeRule("account_security:write"),
	"POST /api/user/passkey/register/finish":       accessTokenScopeRule("account_security:write"),
	"POST /api/user/passkey/verify/begin":          accessTokenAnyRule,
	"POST /api/user/passkey/verify/finish":         accessTokenAnyRule,
	"DELETE /api/user/passkey":                     accessTokenScopeRule("account_security:write"),
	"GET /api/user/aff":                            accessTokenScopeRule("wallet:read"),
	"GET /api/user/topup/info":                     accessTokenScopeRule("wallet:read"),
	"GET /api/user/topup/self":                     accessTokenScopeRule("wallet:read"),
	"POST /api/user/topup":                         accessTokenScopeRule("wallet:write"),
	"POST /api/user/pay":                           accessTokenScopeRule("wallet:write"),
	"POST /api/user/amount":                        accessTokenScopeRule("wallet:read"),
	"POST /api/user/stripe/pay":                    accessTokenScopeRule("wallet:write"),
	"POST /api/user/stripe/amount":                 accessTokenScopeRule("wallet:read"),
	"POST /api/user/creem/pay":                     accessTokenScopeRule("wallet:write"),
	"POST /api/user/waffo/amount":                  accessTokenScopeRule("wallet:read"),
	"POST /api/user/waffo/pay":                     accessTokenScopeRule("wallet:write"),
	"POST /api/user/waffo-pancake/amount":          accessTokenScopeRule("wallet:read"),
	"POST /api/user/waffo-pancake/pay":             accessTokenScopeRule("wallet:write"),
	"POST /api/user/aff_transfer":                  accessTokenScopeRule("wallet:write"),
	"PUT /api/user/setting":                        accessTokenScopeRule("profile:write"),
	"GET /api/user/2fa/status":                     accessTokenScopeRule("account_security:read"),
	"POST /api/user/2fa/setup":                     accessTokenScopeRule("account_security:write"),
	"POST /api/user/2fa/enable":                    accessTokenScopeRule("account_security:write"),
	"POST /api/user/2fa/disable":                   accessTokenScopeRule("account_security:write"),
	"POST /api/user/2fa/backup_codes":              accessTokenScopeRule("account_security:write"),
	"GET /api/user/checkin":                        accessTokenScopeRule("wallet:read"),
	"POST /api/user/checkin":                       accessTokenScopeRule("wallet:write"),
	"GET /api/user/oauth/bindings":                 accessTokenScopeRule("account_security:read"),
	"DELETE /api/user/oauth/bindings/:provider_id": accessTokenScopeRule("account_security:write"),

	// router/api-router.go: /api/user (admin)
	"GET /api/user/":                                   accessTokenSessionRule,
	"GET /api/user/topup":                              accessTokenScopeRule("billing:read"),
	"POST /api/user/topup/complete":                    accessTokenScopeRule("billing:write"),
	"GET /api/user/search":                             accessTokenScopeRule("user:read"),
	"GET /api/user/:id/oauth/bindings":                 accessTokenScopeRule("user:read"),
	"DELETE /api/user/:id/oauth/bindings/:provider_id": accessTokenScopeRule("user:write"),
	"DELETE /api/user/:id/bindings/:binding_type":      accessTokenScopeRule("user:write"),
	"GET /api/user/:id":                                accessTokenScopeRule("user:read"),
	"POST /api/user/":                                  accessTokenScopeRule("user:write"),
	"POST /api/user/manage":                            accessTokenScopeRule("user:quota_write"),
	"PUT /api/user/":                                   accessTokenScopeRule("user:group_ratios_write"),
	"PUT /api/user/:id/channel-exclusions":             accessTokenScopeRule("user:channel_exclusions_write"),
	"POST /api/user/topup/reconcile":                   accessTokenScopeRule("billing:topup_reconcile"),
	"DELETE /api/user/:id/access_tokens":               accessTokenSessionRule,
	"DELETE /api/user/:id/tokens":                      accessTokenSessionRule,
	"DELETE /api/user/:id":                             accessTokenScopeRule("user:write"),
	"DELETE /api/user/:id/reset_passkey":               accessTokenScopeRule("user:write"),
	"GET /api/user/2fa/stats":                          accessTokenScopeRule("user:read"),
	"DELETE /api/user/:id/2fa":                         accessTokenScopeRule("user:write"),

	// router/api-router.go: /api/subscription
	"GET /api/subscription/plans":                                    accessTokenScopeRule("wallet:read"),
	"GET /api/subscription/self":                                     accessTokenScopeRule("wallet:read"),
	"PUT /api/subscription/self/preference":                          accessTokenScopeRule("wallet:write"),
	"POST /api/subscription/balance/pay":                             accessTokenScopeRule("wallet:write"),
	"POST /api/subscription/epay/pay":                                accessTokenScopeRule("wallet:write"),
	"POST /api/subscription/stripe/pay":                              accessTokenScopeRule("wallet:write"),
	"POST /api/subscription/creem/pay":                               accessTokenScopeRule("wallet:write"),
	"POST /api/subscription/waffo-pancake/pay":                       accessTokenScopeRule("wallet:write"),
	"GET /api/subscription/admin/plans":                              accessTokenScopeRule("billing:read"),
	"POST /api/subscription/admin/plans":                             accessTokenScopeRule("billing:write"),
	"PUT /api/subscription/admin/plans/:id":                          accessTokenScopeRule("billing:write"),
	"PATCH /api/subscription/admin/plans/:id":                        accessTokenScopeRule("billing:write"),
	"POST /api/subscription/admin/bind":                              accessTokenScopeRule("billing:write"),
	"POST /api/subscription/admin/plans/:id/subscriptions/reset":     accessTokenScopeRule("billing:write"),
	"GET /api/subscription/admin/users/:id/subscriptions":            accessTokenScopeRule("billing:read"),
	"POST /api/subscription/admin/users/:id/subscriptions":           accessTokenScopeRule("billing:write"),
	"POST /api/subscription/admin/users/:id/subscriptions/reset":     accessTokenScopeRule("billing:write"),
	"POST /api/subscription/admin/user_subscriptions/:id/invalidate": accessTokenScopeRule("billing:write"),
	"DELETE /api/subscription/admin/user_subscriptions/:id":          accessTokenScopeRule("billing:write"),

	// router/api-router.go: /api/option
	"GET /api/option/":                                           accessTokenScopeRule("option:read"),
	"GET /api/option/request_policy":                             accessTokenScopeRule("option:read"),
	"PATCH /api/option/request_policy":                           accessTokenScopeRule("option:write"),
	"PUT /api/option/":                                           accessTokenScopeRule("option:write"),
	"PUT /api/option/passkey/domains":                            accessTokenScopeRule("option:write"),
	"GET /api/option/model_pricing":                              accessTokenScopeRule("option:read"),
	"GET /api/option/model_pricing/issues":                       accessTokenScopeRule("option:read"),
	"PATCH /api/option/model_pricing":                            accessTokenScopeRule("option:write"),
	"POST /api/option/model_pricing/convert":                     accessTokenScopeRule("option:read"),
	"POST /api/option/model_pricing/preview":                     accessTokenScopeRule("option:read"),
	"POST /api/option/payment_compliance":                        accessTokenSessionRule,
	"GET /api/option/channel_affinity_cache":                     accessTokenScopeRule("option:read"),
	"DELETE /api/option/channel_affinity_cache":                  accessTokenScopeRule("option:write"),
	"POST /api/option/rest_model_ratio":                          accessTokenScopeRule("option:write"),
	"GET /api/option/waffo-pancake/catalog":                      accessTokenScopeRule("option:read"),
	"POST /api/option/waffo-pancake/pair":                        accessTokenScopeRule("option:write"),
	"POST /api/option/waffo-pancake/save":                        accessTokenScopeRule("option:write"),
	"POST /api/option/waffo-pancake/subscription-product":        accessTokenScopeRule("option:write"),
	"GET /api/option/waffo-pancake/subscription-product-options": accessTokenScopeRule("option:read"),

	// router/api-router.go: /api/custom-oauth-provider, /api/ratio_sync
	"POST /api/custom-oauth-provider/discovery": accessTokenScopeRule("option:write"),
	"GET /api/custom-oauth-provider/":           accessTokenScopeRule("option:read"),
	"GET /api/custom-oauth-provider/:id":        accessTokenScopeRule("option:read"),
	"POST /api/custom-oauth-provider/":          accessTokenScopeRule("option:write"),
	"PUT /api/custom-oauth-provider/:id":        accessTokenScopeRule("option:write"),
	"DELETE /api/custom-oauth-provider/:id":     accessTokenScopeRule("option:write"),
	"GET /api/ratio_sync/channels":              accessTokenScopeRule("option:read"),
	"POST /api/ratio_sync/fetch":                accessTokenScopeRule("option:write"),

	// router/api-router.go: /api/performance, /api/system-task, /api/system-info
	"GET /api/performance/stats":                   accessTokenScopeRule("ops:read"),
	"DELETE /api/performance/disk_cache":           accessTokenScopeRule("ops:write"),
	"POST /api/performance/reset_stats":            accessTokenScopeRule("ops:write"),
	"POST /api/performance/gc":                     accessTokenScopeRule("ops:write"),
	"GET /api/performance/logs":                    accessTokenScopeRule("ops:read"),
	"DELETE /api/performance/logs":                 accessTokenScopeRule("ops:write"),
	"POST /api/system-task/log-cleanup":            accessTokenScopeRule("ops:write"),
	"POST /api/data-cleanup/preview":               accessTokenScopeRule("ops:write"),
	"POST /api/data-cleanup":                       accessTokenScopeRule("ops:write"),
	"GET /api/data-cleanup":                        accessTokenScopeRule("ops:read"),
	"GET /api/system-task/list":                    accessTokenScopeRule("ops:read"),
	"DELETE /api/system-task/history":              accessTokenScopeRule("ops:write"),
	"GET /api/system-task/current":                 accessTokenScopeRule("ops:read"),
	"GET /api/system-task/:task_id":                accessTokenScopeRule("ops:read"),
	"GET /api/system-info/instances":               accessTokenScopeRule("ops:read"),
	"PUT /api/channel/:id/cost_monitor":            accessTokenSessionRule,
	"POST /api/channel/:id/cost_monitor/confirm":   accessTokenSessionRule,
	"POST /api/channel/:id/cost_monitor/unlock":    accessTokenSessionRule,
	"POST /api/channel/:id/plugin_login":           accessTokenSessionRule,
	"POST /api/channel/:id/plugin_login/continue":  accessTokenSessionRule,
	"POST /api/channel/plugin_login/callback":      accessTokenSessionRule,
	"GET /api/system-info/sync":                    accessTokenSessionRule,
	"DELETE /api/system-info/stale-instances":      accessTokenScopeRule("ops:write"),
	"DELETE /api/system-info/instances/:node_name": accessTokenScopeRule("ops:write"),

	// router/api-router.go: /api/plugin/task
	"GET /api/plugin/task":                           accessTokenScopeRule("plugin:read"),
	"POST /api/plugin/task":                          accessTokenScopeRule("plugin:write"),
	"PUT /api/plugin/task":                           accessTokenScopeRule("plugin:write"),
	"GET /api/plugin/task/runtime/status":            accessTokenScopeRule("plugin:read"),
	"GET /api/plugin/task/marketplace/sources":       accessTokenScopeRule("plugin:read"),
	"PUT /api/plugin/task/marketplace/sources":       accessTokenScopeRule("plugin:write"),
	"GET /api/plugin/task/:key":                      accessTokenScopeRule("plugin:read"),
	"GET /api/plugin/task/:key/icon":                 accessTokenScopeRule("plugin:read"),
	"GET /api/plugin/task/:key/versions":             accessTokenScopeRule("plugin:read"),
	"POST /api/plugin/task/:key/activate":            accessTokenScopeRule("plugin:write"),
	"POST /api/plugin/task/:key/status":              accessTokenScopeRule("plugin:write"),
	"POST /api/plugin/task/:key/dryrun":              accessTokenScopeRule("plugin:write"),
	"DELETE /api/plugin/task/:key/versions/:version": accessTokenScopeRule("plugin:write"),
	// router/api-router.go: /api/request_plugin
	"PUT /api/request_plugin/instances": accessTokenSessionRule,
	"POST /api/request_plugin/dry_run":  accessTokenSessionRule,

	// router/channel-router.go: the key route is RootAuth, not Casbin-guarded.
	"POST /api/channel/:id/key": accessTokenScopeRule(service.AccessTokenScopeOf(authz.ChannelSecretView)),

	// router/authz-router.go
	"GET /api/authz/catalog": accessTokenScopeRule("user:read"),

	// router/api-router.go: /api/token
	"GET /api/token/":            accessTokenScopeRule("api_key:read"),
	"GET /api/token/search":      accessTokenScopeRule("api_key:read"),
	"GET /api/token/auto-groups": accessTokenScopeRule("api_key:read"),
	"GET /api/token/:id":         accessTokenScopeRule("api_key:read"),
	"POST /api/token/:id/key":    accessTokenScopeRule("api_key:reveal"),
	"POST /api/token/":           accessTokenScopeRule("api_key:write"),
	"PUT /api/token/":            accessTokenScopeRule("api_key:write"),
	"DELETE /api/token/:id":      accessTokenScopeRule("api_key:write"),
	"POST /api/token/batch":      accessTokenScopeRule("api_key:write"),
	"POST /api/token/batch/keys": accessTokenScopeRule("api_key:reveal"),

	// router/api-router.go: /api/redemption
	"GET /api/redemption/":           accessTokenScopeRule("redemption:read"),
	"GET /api/redemption/search":     accessTokenScopeRule("redemption:read"),
	"GET /api/redemption/:id":        accessTokenScopeRule("redemption:read"),
	"POST /api/redemption/":          accessTokenScopeRule("redemption:write"),
	"POST /api/redemption/batch":     accessTokenScopeRule("redemption:write"),
	"PUT /api/redemption/":           accessTokenScopeRule("redemption:write"),
	"DELETE /api/redemption/invalid": accessTokenScopeRule("redemption:write"),
	"DELETE /api/redemption/:id":     accessTokenScopeRule("redemption:write"),

	// router/api-router.go: /api/audit, /api/log, /api/data
	"GET /api/audit/self":                                  accessTokenScopeRule("usage:read"),
	"GET /api/log/":                                        accessTokenScopeRule("log:read"),
	"GET /api/log/stat":                                    accessTokenScopeRule("log:stats_read"),
	"GET /api/log/self/stat":                               accessTokenScopeRule("usage:read"),
	"GET /api/log/channel_affinity_usage_cache":            accessTokenScopeRule("log:read"),
	"GET /api/log/search":                                  accessTokenScopeRule("log:read"),
	"GET /api/log/self":                                    accessTokenScopeRule("usage:read"),
	"GET /api/log/self/search":                             accessTokenScopeRule("usage:read"),
	"GET /api/data/":                                       accessTokenScopeRule("log:read"),
	"GET /api/data/users":                                  accessTokenScopeRule("log:read"),
	"GET /api/data/self":                                   accessTokenScopeRule("usage:read"),
	"GET /api/data/flow":                                   accessTokenScopeRule("log:read"),
	"GET /api/data/flow/self":                              accessTokenScopeRule("usage:read"),
	"POST /api/data/quota/export/jobs":                     accessTokenSessionRule,
	"GET /api/data/quota/export/jobs":                      accessTokenSessionRule,
	"GET /api/data/quota/export/jobs/:job_id":              accessTokenSessionRule,
	"DELETE /api/data/quota/export/jobs/:job_id":           accessTokenSessionRule,
	"GET /api/data/quota/export/jobs/:job_id/download-url": accessTokenSessionRule,
	"GET /api/data/perf-metrics/summary":                   accessTokenScopeRule("log:read"),

	// router/api-router.go: /api/group, /api/prefill_group
	"GET /api/group/":               accessTokenScopeRule("group:read"),
	"GET /api/prefill_group/":       accessTokenScopeRule("group:read"),
	"POST /api/prefill_group/":      accessTokenScopeRule("group:write"),
	"PUT /api/prefill_group/":       accessTokenScopeRule("group:write"),
	"DELETE /api/prefill_group/:id": accessTokenScopeRule("group:write"),

	// router/api-router.go: /api/mj, /api/task
	"GET /api/mj/self":                 accessTokenScopeRule("usage:read"),
	"GET /api/mj/":                     accessTokenScopeRule("log:read"),
	"GET /api/task/self":               accessTokenScopeRule("usage:read"),
	"GET /api/task":                    accessTokenScopeRule("log:read"),
	"GET /api/task/:task_id/artifacts": accessTokenScopeRule("usage:read"),

	// router/api-router.go: /api/vendors, /api/models (admin)
	"POST /api/vendors/operations/preview":  accessTokenScopeRule("model:read"),
	"POST /api/vendors/operations":          accessTokenScopeRule("model:write"),
	"GET /api/vendors/":                     accessTokenScopeRule("model:read"),
	"GET /api/vendors/search":               accessTokenScopeRule("model:read"),
	"GET /api/vendors/:id":                  accessTokenScopeRule("model:read"),
	"POST /api/vendors/":                    accessTokenScopeRule("model:write"),
	"PUT /api/vendors/":                     accessTokenScopeRule("model:write"),
	"DELETE /api/vendors/:id":               accessTokenScopeRule("model:write"),
	"GET /api/models/sync_upstream/preview": accessTokenScopeRule("model:read"),
	"POST /api/models/sync_upstream":        accessTokenScopeRule("model:write"),
	"POST /api/models/delete":               accessTokenScopeRule("model:write"),
	"GET /api/models/missing":               accessTokenScopeRule("model:read"),
	"GET /api/models/square_usage":          accessTokenScopeRule("log:read"),
	"GET /api/models/":                      accessTokenScopeRule("model:read"),
	"GET /api/models/search":                accessTokenScopeRule("model:read"),
	"GET /api/models/:id":                   accessTokenScopeRule("model:read"),
	"POST /api/models/":                     accessTokenScopeRule("model:write"),
	"PUT /api/models/":                      accessTokenScopeRule("model:write"),
	"DELETE /api/models/:id":                accessTokenScopeRule("model:write"),

	// router/api-router.go: /api/deployments
	"GET /api/deployments/settings":                     accessTokenScopeRule("deployment:read"),
	"POST /api/deployments/settings/test-connection":    accessTokenScopeRule("deployment:write"),
	"GET /api/deployments/":                             accessTokenScopeRule("deployment:read"),
	"GET /api/deployments/search":                       accessTokenScopeRule("deployment:read"),
	"POST /api/deployments/test-connection":             accessTokenScopeRule("deployment:write"),
	"GET /api/deployments/hardware-types":               accessTokenScopeRule("deployment:read"),
	"GET /api/deployments/locations":                    accessTokenScopeRule("deployment:read"),
	"GET /api/deployments/available-replicas":           accessTokenScopeRule("deployment:read"),
	"POST /api/deployments/price-estimation":            accessTokenScopeRule("deployment:read"),
	"GET /api/deployments/check-name":                   accessTokenScopeRule("deployment:read"),
	"POST /api/deployments/":                            accessTokenScopeRule("deployment:write"),
	"GET /api/deployments/:id":                          accessTokenScopeRule("deployment:read"),
	"GET /api/deployments/:id/logs":                     accessTokenScopeRule("deployment:read"),
	"GET /api/deployments/:id/containers":               accessTokenScopeRule("deployment:read"),
	"GET /api/deployments/:id/containers/:container_id": accessTokenScopeRule("deployment:read"),
	"PUT /api/deployments/:id":                          accessTokenScopeRule("deployment:write"),
	"PUT /api/deployments/:id/name":                     accessTokenScopeRule("deployment:write"),
	"POST /api/deployments/:id/extend":                  accessTokenScopeRule("deployment:write"),
	"DELETE /api/deployments/:id":                       accessTokenScopeRule("deployment:write"),

	// router/relay-router.go
	"POST /pg/chat/completions": accessTokenSessionRule,
}

var (
	permissionRouteRulesMu sync.RWMutex
	permissionRouteRules   = map[string]accessTokenRouteRule{}
)

// DeclareAccessTokenPermissionRoute records that the Casbin permission guarding
// a route is also the token scope it requires. It runs while routes are
// registered and panics on conflicting declarations.
func DeclareAccessTokenPermissionRoute(method, fullPath string, permission authz.Permission) {
	key := method + " " + fullPath
	rule := accessTokenScopeRule(service.AccessTokenScopeOf(permission))
	if _, ok := accessTokenRouteRules[key]; ok {
		panic(fmt.Sprintf("access token route %s is declared twice", key))
	}
	permissionRouteRulesMu.Lock()
	defer permissionRouteRulesMu.Unlock()
	if existing, ok := permissionRouteRules[key]; ok && existing != rule {
		panic(fmt.Sprintf("access token route %s is declared with %s and %s", key, existing.scope, rule.scope))
	}
	permissionRouteRules[key] = rule
}

// AccessTokenRouteRule returns the rule for "METHOD /full/path".
func AccessTokenRouteRule(key string) (accessTokenRouteRule, bool) {
	if rule, ok := accessTokenRouteRules[key]; ok {
		return rule, true
	}
	permissionRouteRulesMu.RLock()
	defer permissionRouteRulesMu.RUnlock()
	rule, ok := permissionRouteRules[key]
	return rule, ok
}

// AccessTokenRouteRuleKeys lists every declared route key, sorted.
func AccessTokenRouteRuleKeys() []string {
	permissionRouteRulesMu.RLock()
	keys := slices.Collect(maps.Keys(permissionRouteRules))
	permissionRouteRulesMu.RUnlock()
	keys = slices.AppendSeq(keys, maps.Keys(accessTokenRouteRules))
	slices.Sort(keys)
	return keys
}

// Scope returns the token scope the rule requires, or "" for any/session rules.
func (rule accessTokenRouteRule) Scope() string {
	return rule.scope
}

// Kind names the rule category: "scope", "any" or "session".
func (rule accessTokenRouteRule) Kind() string {
	switch rule.kind {
	case accessTokenRuleScope:
		return "scope"
	case accessTokenRuleAny:
		return "any"
	case accessTokenRuleSession:
		return "session"
	}
	return ""
}
