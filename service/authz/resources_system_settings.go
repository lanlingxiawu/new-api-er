package authz

import "strings"

const (
	SystemSettingsResourcePrefix = "system_settings."
	ActionView                   = "view"
	ActionEdit                   = "edit"
)

type systemSettingsScopeDefinition struct {
	Scope         string
	LabelKey      string
	Group         string
	GroupLabelKey string
	Sort          int
}

var systemSettingsScopeDefinitions = []systemSettingsScopeDefinition{
	// 1. Site & Branding
	{Scope: "site.system-info", LabelKey: "System Information", Group: "site", GroupLabelKey: "Site & Branding", Sort: 101},
	{Scope: "operations.behavior", LabelKey: "System Behavior", Group: "site", GroupLabelKey: "Site & Branding", Sort: 102},
	{Scope: "site.header-navigation", LabelKey: "Header navigation", Group: "site", GroupLabelKey: "Site & Branding", Sort: 103},
	{Scope: "site.sidebar-modules", LabelKey: "Sidebar modules", Group: "site", GroupLabelKey: "Site & Branding", Sort: 104},
	{Scope: "site.notice", LabelKey: "System Notice", Group: "site", GroupLabelKey: "Site & Branding", Sort: 105},

	// 2. Console Content
	{Scope: "content.dashboard", LabelKey: "Data Dashboard", Group: "content", GroupLabelKey: "Console Content", Sort: 201},
	{Scope: "content.announcements", LabelKey: "Announcements", Group: "content", GroupLabelKey: "Console Content", Sort: 202},
	{Scope: "content.api-info", LabelKey: "API Addresses", Group: "content", GroupLabelKey: "Console Content", Sort: 203},
	{Scope: "content.faq", LabelKey: "FAQ", Group: "content", GroupLabelKey: "Console Content", Sort: 204},
	{Scope: "content.uptime-kuma", LabelKey: "Uptime Kuma", Group: "content", GroupLabelKey: "Console Content", Sort: 205},
	{Scope: "content.chat", LabelKey: "Chat Presets", Group: "content", GroupLabelKey: "Console Content", Sort: 206},

	// 3. Authentication
	{Scope: "auth.basic-auth", LabelKey: "Basic Authentication", Group: "auth", GroupLabelKey: "Authentication", Sort: 301},
	{Scope: "auth.passkey", LabelKey: "Passkey Authentication", Group: "auth", GroupLabelKey: "Authentication", Sort: 302},
	{Scope: "auth.oauth", LabelKey: "OAuth Integrations", Group: "auth", GroupLabelKey: "Authentication", Sort: 303},
	{Scope: "auth.custom-oauth", LabelKey: "Custom OAuth", Group: "auth", GroupLabelKey: "Authentication", Sort: 304},
	{Scope: "auth.bot-protection", LabelKey: "Bot Protection", Group: "auth", GroupLabelKey: "Authentication", Sort: 305},
	{Scope: "auth.login-protection", LabelKey: "Login failure protection", Group: "auth", GroupLabelKey: "Authentication", Sort: 306},
	{Scope: "system-tuning.login-session-policy", LabelKey: "Login Session Policy", Group: "auth", GroupLabelKey: "Authentication", Sort: 307},

	// 4. Security & Limits
	{Scope: "security.rate-limit", LabelKey: "Model Rate Limiting", Group: "security", GroupLabelKey: "Security & Limits", Sort: 401},
	{Scope: "system-tuning.gateway-rate-limit", LabelKey: "Gateway Rate Limiting", Group: "security", GroupLabelKey: "Security & Limits", Sort: 402},
	{Scope: "security.token-limits", LabelKey: "Token Limits", Group: "security", GroupLabelKey: "Security & Limits", Sort: 403},
	{Scope: "security.ssrf", LabelKey: "SSRF Protection", Group: "security", GroupLabelKey: "Security & Limits", Sort: 404},

	// 5. Models
	{Scope: "models.global", LabelKey: "Global Model Configuration", Group: "models", GroupLabelKey: "Models", Sort: 501},
	{Scope: "models.claude", LabelKey: "Claude", Group: "models", GroupLabelKey: "Models", Sort: 502},
	{Scope: "models.gemini", LabelKey: "Gemini", Group: "models", GroupLabelKey: "Models", Sort: 503},
	{Scope: "models.grok", LabelKey: "Grok", Group: "models", GroupLabelKey: "Models", Sort: 504},
	{Scope: "content.drawing", LabelKey: "Drawing", Group: "models", GroupLabelKey: "Models", Sort: 505},
	{Scope: "models.model-deployment", LabelKey: "Model Deployment", Group: "models", GroupLabelKey: "Models", Sort: 506},

	// 6. Request policies
	{Scope: "request-policies.routing", LabelKey: "Sessions and retries", Group: "request-policies", GroupLabelKey: "Request policies", Sort: 601},
	{Scope: "system-tuning.group-retry-times", LabelKey: "Per-group retry attempts", Group: "request-policies", GroupLabelKey: "Request policies", Sort: 602},
	{Scope: "system-tuning.relay-timeout", LabelKey: "AI Request Timeout", Group: "request-policies", GroupLabelKey: "Request policies", Sort: 603},
	{Scope: "request-policies.health", LabelKey: "Channel health", Group: "request-policies", GroupLabelKey: "Request policies", Sort: 604},
	{Scope: "request-policies.filtering", LabelKey: "Request checks", Group: "request-policies", GroupLabelKey: "Request policies", Sort: 605},
	{Scope: "system-tuning.relay-error-display", LabelKey: "Error messages shown to users", Group: "request-policies", GroupLabelKey: "Request policies", Sort: 606},

	// 7. Billing & Payment
	{Scope: "billing.quota", LabelKey: "Quota Settings", Group: "billing", GroupLabelKey: "Billing & Payment", Sort: 701},
	{Scope: "billing.currency", LabelKey: "Currency & Display", Group: "billing", GroupLabelKey: "Billing & Payment", Sort: 702},
	{Scope: "billing.model-pricing", LabelKey: "Model Pricing", Group: "billing", GroupLabelKey: "Billing & Payment", Sort: 703},
	{Scope: "billing.group-pricing", LabelKey: "Group Pricing", Group: "billing", GroupLabelKey: "Billing & Payment", Sort: 704},
	{Scope: "billing.payment", LabelKey: "Payment Gateway", Group: "billing", GroupLabelKey: "Billing & Payment", Sort: 705},
	{Scope: "billing.checkin", LabelKey: "Check-in Rewards", Group: "billing", GroupLabelKey: "Billing & Payment", Sort: 706},
	{Scope: "system-tuning.export-settings", LabelKey: "Billing Export Settings", Group: "billing", GroupLabelKey: "Billing & Payment", Sort: 707},

	// 8. Logs & Data Pipelines
	{Scope: "operations.logs", LabelKey: "Log Maintenance", Group: "logs-data", GroupLabelKey: "Logs & Data Pipelines", Sort: 801},
	{Scope: "operations.request-log", LabelKey: "Request Log", Group: "logs-data", GroupLabelKey: "Logs & Data Pipelines", Sort: 802},
	{Scope: "system-tuning.log-export", LabelKey: "Usage Log Export Settings", Group: "logs-data", GroupLabelKey: "Logs & Data Pipelines", Sort: 803},
	{Scope: "system-tuning.log-query", LabelKey: "Usage Log Query Acceleration", Group: "logs-data", GroupLabelKey: "Logs & Data Pipelines", Sort: 804},
	{Scope: "system-tuning.relay-log-pipeline", LabelKey: "Relay Log Pipeline", Group: "logs-data", GroupLabelKey: "Logs & Data Pipelines", Sort: 805},
	{Scope: "system-tuning.ledger-detail", LabelKey: "Ledger Detail Settings", Group: "logs-data", GroupLabelKey: "Logs & Data Pipelines", Sort: 806},
	{Scope: "system-tuning.settlement-guard", LabelKey: "Settlement Guard", Group: "logs-data", GroupLabelKey: "Logs & Data Pipelines", Sort: 807},
	{Scope: "system-tuning.ledger-pipeline", LabelKey: "Ledger Pipeline", Group: "logs-data", GroupLabelKey: "Logs & Data Pipelines", Sort: 808},
	{Scope: "system-tuning.fallback-backfill", LabelKey: "Fallback Backfill", Group: "logs-data", GroupLabelKey: "Logs & Data Pipelines", Sort: 809},

	// 9. Operations & Infrastructure
	{Scope: "operations.email", LabelKey: "Email & Notifications", Group: "operations", GroupLabelKey: "Operations & Infrastructure", Sort: 901},
	{Scope: "operations.alerts", LabelKey: "Model performance metrics", Group: "operations", GroupLabelKey: "Operations & Infrastructure", Sort: 902},
	{Scope: "operations.performance", LabelKey: "Performance", Group: "operations", GroupLabelKey: "Operations & Infrastructure", Sort: 903},
	{Scope: "system-tuning.database-pool", LabelKey: "Database Connection Pool", Group: "operations", GroupLabelKey: "Operations & Infrastructure", Sort: 904},
	{Scope: "operations.worker", LabelKey: "Worker Proxy", Group: "operations", GroupLabelKey: "Operations & Infrastructure", Sort: 905},
	{Scope: "operations.node-control", LabelKey: "Node Control Service", Group: "operations", GroupLabelKey: "Operations & Infrastructure", Sort: 906},
	{Scope: "operations.update-checker", LabelKey: "System maintenance", Group: "operations", GroupLabelKey: "Operations & Infrastructure", Sort: 907},

	// Legacy compatibility scopes (kept for existing Casbin policies)
	{Scope: "models.routing-reliability", LabelKey: "Routing Reliability", Group: "legacy", GroupLabelKey: "Legacy compatibility", Sort: 1001},
	{Scope: "models.channel-affinity", LabelKey: "Channel Affinity", Group: "legacy", GroupLabelKey: "Legacy compatibility", Sort: 1002},
	{Scope: "security.sensitive-words", LabelKey: "Sensitive Words", Group: "legacy", GroupLabelKey: "Legacy compatibility", Sort: 1003},
}

func init() {
	for _, scope := range systemSettingsScopeDefinitions {
		RegisterResource(ResourceDefinition{
			Resource:      SystemSettingsResource(scope.Scope),
			LabelKey:      scope.LabelKey,
			Group:         scope.Group,
			GroupLabelKey: scope.GroupLabelKey,
			Sort:          scope.Sort,
			Actions: []ActionDefinition{
				{Action: ActionView, LabelKey: "Visible", DescriptionKey: "Show this system settings section."},
				{Action: ActionEdit, LabelKey: "Allow editing", DescriptionKey: "Allow changing settings and running actions in this section."},
			},
		})
	}
}

func SystemSettingsScopes() []string {
	result := make([]string, 0, len(systemSettingsScopeDefinitions))
	for _, definition := range systemSettingsScopeDefinitions {
		result = append(result, definition.Scope)
	}
	return result
}

func SystemSettingsResource(scope string) string {
	return SystemSettingsResourcePrefix + scope
}

func SystemSettingsView(scope string) Permission {
	return Permission{Resource: SystemSettingsResource(scope), Action: ActionView}
}

func SystemSettingsEdit(scope string) Permission {
	return Permission{Resource: SystemSettingsResource(scope), Action: ActionEdit}
}

func IsSystemSettingsResource(resource string) bool {
	return strings.HasPrefix(resource, SystemSettingsResourcePrefix)
}

// prerequisiteAction returns, per resource, the base action and the dependent
// actions that require it: granting any dependent implies the prerequisite, and
// revoking the prerequisite revokes every dependent.
func prerequisiteAction(resource string) (string, []string) {
	switch {
	case IsSystemSettingsResource(resource), resource == ResourceAdminMenuPriceMonitor, resource == ResourceAdminMenuVeridropDetection:
		return ActionView, []string{ActionEdit}
	case resource == ResourceAdminMenuRequestLogs:
		return ActionView, []string{ActionViewDetail}
	case resource == ResourceAudit:
		return ActionRead, []string{ActionAuditExport}
	case resource == ResourceAuditSecurity:
		return ActionRead, []string{ActionAuditSecurityManage, ActionAuditSecurityExport, ActionAuditSecurityDelete}
	}
	return "", nil
}

func normalizePermissionActions(resource string, actions map[string]bool) map[string]bool {
	prerequisite, dependents := prerequisiteAction(resource)
	if prerequisite == "" || len(dependents) == 0 {
		return actions
	}

	normalized := make(map[string]bool, len(actions)+1)
	for action, allowed := range actions {
		normalized[action] = allowed
	}
	if allowed, explicitlySet := normalized[prerequisite]; explicitlySet && !allowed {
		for _, action := range dependents {
			normalized[action] = false
		}
		return normalized
	}
	for _, action := range dependents {
		if normalized[action] {
			normalized[prerequisite] = true
			break
		}
	}
	return normalized
}

// normalizePermissionsMap applies per-resource and cross-resource permission
// dependencies (notably audit_security depending on audit:read) to a full or
// partial permission submission.
func normalizePermissionsMap(permissions PermissionsMap) PermissionsMap {
	normalized := make(PermissionsMap, len(permissions))
	for resource, actions := range permissions {
		normalized[resource] = normalizePermissionActions(resource, actions)
	}
	auditActions, hasAudit := normalized[ResourceAudit]
	securityActions, hasSecurity := normalized[ResourceAuditSecurity]
	if !hasSecurity {
		return normalized
	}
	if hasAudit {
		if readAllowed, explicitlySet := auditActions[ActionRead]; explicitlySet && !readAllowed {
			cleared := make(map[string]bool, len(securityActions)+4)
			for action := range securityActions {
				cleared[action] = false
			}
			cleared[ActionRead] = false
			cleared[ActionAuditSecurityManage] = false
			cleared[ActionAuditSecurityExport] = false
			cleared[ActionAuditSecurityDelete] = false
			normalized[ResourceAuditSecurity] = cleared
			return normalized
		}
	}
	anySecurityAllowed := false
	for _, allowed := range securityActions {
		if allowed {
			anySecurityAllowed = true
			break
		}
	}
	if anySecurityAllowed && hasAudit {
		updatedAudit := make(map[string]bool, len(auditActions)+1)
		for action, allowed := range auditActions {
			updatedAudit[action] = allowed
		}
		updatedAudit[ActionRead] = true
		normalized[ResourceAudit] = updatedAudit
	}
	return normalized
}
