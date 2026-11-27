package authz

const (
	ResourceAudit         = "audit"
	ResourceAuditSecurity = "audit_security"

	ActionAuditExport         = "export"
	ActionAuditSecurityManage = "manage"
	ActionAuditSecurityExport = "export"
	ActionAuditSecurityDelete = "delete"
)

var AuditRead = Permission{Resource: ResourceAudit, Action: ActionRead}
var AuditExport = Permission{Resource: ResourceAudit, Action: ActionAuditExport}

var AuditSecurityRead = Permission{Resource: ResourceAuditSecurity, Action: ActionRead}
var AuditSecurityManage = Permission{Resource: ResourceAuditSecurity, Action: ActionAuditSecurityManage}
var AuditSecurityExport = Permission{Resource: ResourceAuditSecurity, Action: ActionAuditSecurityExport}
var AuditSecurityDelete = Permission{Resource: ResourceAuditSecurity, Action: ActionAuditSecurityDelete}

func init() {
	RegisterResource(ResourceDefinition{
		Resource: ResourceAudit,
		LabelKey: "Audit Logs",
		Sort:     1,
		Actions: []ActionDefinition{{
			Action:         ActionRead,
			LabelKey:       "View other accounts' audit logs",
			DescriptionKey: "View audit records from user and admin roles. Root records are always excluded.",
		}, {
			Action:         ActionAuditExport,
			LabelKey:       "Export audit logs",
			DescriptionKey: "Export audit logs and manage export tasks. Requires audit read access.",
		}},
	})
	RegisterResource(ResourceDefinition{
		Resource: ResourceAuditSecurity,
		LabelKey: "Security monitoring",
		Sort:     2,
		Actions: []ActionDefinition{
			{Action: ActionRead, LabelKey: "View security alerts", DescriptionKey: "View security alerts within your audit access."},
			{Action: ActionAuditSecurityManage, LabelKey: "Manage security alerts", DescriptionKey: "Record the investigation status of security alerts."},
			{Action: ActionAuditSecurityExport, LabelKey: "Export security alerts", DescriptionKey: "Export visible security alerts and investigation evidence."},
			{Action: ActionAuditSecurityDelete, LabelKey: "Delete security alerts", DescriptionKey: "Delete visible alerts and their evidence. Original audit logs are retained."},
		},
	})
}
