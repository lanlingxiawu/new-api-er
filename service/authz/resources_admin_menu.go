package authz

const (
	AdminMenuResourcePrefix = "admin_menu."

	ResourceAdminMenuChannels          = AdminMenuResourcePrefix + "channels"
	ResourceAdminMenuVeridropDetection = AdminMenuResourcePrefix + "veridrop_detection"
	ResourceAdminMenuPriceMonitor      = AdminMenuResourcePrefix + "price_monitor"
	ResourceAdminMenuModels            = AdminMenuResourcePrefix + "models"
	ResourceAdminMenuUsers             = AdminMenuResourcePrefix + "users"
	ResourceAdminMenuRedemptionCodes   = AdminMenuResourcePrefix + "redemption_codes"
	ResourceAdminMenuSubscriptions     = AdminMenuResourcePrefix + "subscriptions"
	ResourceAdminMenuEmployees         = AdminMenuResourcePrefix + "employees"
	ResourceAdminMenuBusinessOverview  = AdminMenuResourcePrefix + "business_overview"
	ResourceAdminMenuRequestLogs       = AdminMenuResourcePrefix + "request_logs"
	ResourceAdminMenuSystemInfo        = AdminMenuResourcePrefix + "system_info"
)

var (
	AdminMenuChannelsView          = Permission{Resource: ResourceAdminMenuChannels, Action: ActionView}
	AdminMenuVeridropDetectionView = Permission{Resource: ResourceAdminMenuVeridropDetection, Action: ActionView}
	AdminMenuVeridropDetectionEdit = Permission{Resource: ResourceAdminMenuVeridropDetection, Action: ActionEdit}
	AdminMenuPriceMonitorView      = Permission{Resource: ResourceAdminMenuPriceMonitor, Action: ActionView}
	AdminMenuPriceMonitorEdit      = Permission{Resource: ResourceAdminMenuPriceMonitor, Action: ActionEdit}
	AdminMenuModelsView            = Permission{Resource: ResourceAdminMenuModels, Action: ActionView}
	AdminMenuUsersView             = Permission{Resource: ResourceAdminMenuUsers, Action: ActionView}
	AdminMenuRedemptionCodesView   = Permission{Resource: ResourceAdminMenuRedemptionCodes, Action: ActionView}
	AdminMenuSubscriptionsView     = Permission{Resource: ResourceAdminMenuSubscriptions, Action: ActionView}
	AdminMenuEmployeesView         = Permission{Resource: ResourceAdminMenuEmployees, Action: ActionView}
	AdminMenuBusinessOverviewView  = Permission{Resource: ResourceAdminMenuBusinessOverview, Action: ActionView}
	AdminMenuRequestLogsView       = Permission{Resource: ResourceAdminMenuRequestLogs, Action: ActionView}
	AdminMenuRequestLogsViewDetail = Permission{Resource: ResourceAdminMenuRequestLogs, Action: ActionViewDetail}
	AdminMenuSystemInfoView        = Permission{Resource: ResourceAdminMenuSystemInfo, Action: ActionView}
)

// ActionViewDetail opens a single request log's full record (bodies and
// headers). It is granted separately from the menu's view action: the list
// only carries metadata, a detail carries user prompts and responses.
const ActionViewDetail = "view_detail"

var adminMenuDefinitions = []struct {
	Resource      string
	LabelKey      string
	Group         string
	GroupLabelKey string
	Sort          int
	// DefaultRoles lists the built-in roles whose baseline grants include this
	// resource's view action. nil means no built-in role other than the
	// superuser role gets it by default — it must be granted per user.
	DefaultRoles       []string
	Editable           bool
	EditDescriptionKey string
	// ExtraActions are registered after view (and edit). Each of them
	// depends on view, see normalizePermissionActions.
	ExtraActions []ActionDefinition
}{
	// 1. Operations & Business
	{Resource: ResourceAdminMenuChannels, LabelKey: "Channels", Group: "admin-menu-operations", GroupLabelKey: "Operations & Business", Sort: 101, DefaultRoles: []string{BuiltInRoleAdmin}},
	{Resource: ResourceAdminMenuModels, LabelKey: "Models", Group: "admin-menu-operations", GroupLabelKey: "Operations & Business", Sort: 102, DefaultRoles: []string{BuiltInRoleAdmin}},
	{Resource: ResourceAdminMenuUsers, LabelKey: "Users", Group: "admin-menu-operations", GroupLabelKey: "Operations & Business", Sort: 103, DefaultRoles: []string{BuiltInRoleAdmin}},
	{Resource: ResourceAdminMenuSubscriptions, LabelKey: "Subscriptions", Group: "admin-menu-operations", GroupLabelKey: "Operations & Business", Sort: 104, DefaultRoles: []string{BuiltInRoleAdmin}},
	{Resource: ResourceAdminMenuRedemptionCodes, LabelKey: "Redemption Codes", Group: "admin-menu-operations", GroupLabelKey: "Operations & Business", Sort: 105, DefaultRoles: []string{BuiltInRoleAdmin}},
	// Split out from the channels menu so root can grant or restrict it
	// independently of general channel access. Defaults to the same baseline
	// channels had (visible to ordinary administrators) to avoid silently
	// dropping access for existing administrators when this resource was added.
	{Resource: ResourceAdminMenuVeridropDetection, LabelKey: "Authenticity Detection", Group: "admin-menu-operations", GroupLabelKey: "Operations & Business", Sort: 106, DefaultRoles: []string{BuiltInRoleAdmin}, Editable: true, EditDescriptionKey: "Allow changing settings and running actions in this section."},
	{Resource: ResourceAdminMenuPriceMonitor, LabelKey: "Price monitor", Group: "admin-menu-operations", GroupLabelKey: "Operations & Business", Sort: 107, Editable: true, EditDescriptionKey: "Allow changing price monitor settings and running checks."},
	{Resource: ResourceAdminMenuEmployees, LabelKey: "Employee Management", Group: "admin-menu-operations", GroupLabelKey: "Operations & Business", Sort: 108, DefaultRoles: []string{BuiltInRoleAdmin}},
	{Resource: ResourceAdminMenuBusinessOverview, LabelKey: "Business Overview", Group: "admin-menu-operations", GroupLabelKey: "Operations & Business", Sort: 109, DefaultRoles: []string{BuiltInRoleAdmin}},

	// 2. Platform & Settings
	// Request logs can contain full upstream request/response bodies and headers,
	// and system info exposes node topology — both stay off by default and must
	// be granted to a specific administrator by root. Opening a single log's
	// full record is a separate grant on top of the list.
	{Resource: ResourceAdminMenuRequestLogs, LabelKey: "Request Logs", Group: "admin-menu-platform", GroupLabelKey: "Platform & Settings", Sort: 201, DefaultRoles: nil,
		ExtraActions: []ActionDefinition{{
			Action:         ActionViewDetail,
			LabelKey:       "View details",
			DescriptionKey: "Open a request's full record, including request and response bodies. Credential headers are masked for administrators other than the super administrator.",
		}}},
	{Resource: ResourceAdminMenuSystemInfo, LabelKey: "System Info", Group: "admin-menu-platform", GroupLabelKey: "Platform & Settings", Sort: 202, DefaultRoles: nil},
}

func init() {
	for _, definition := range adminMenuDefinitions {
		actions := []ActionDefinition{
			{
				Action:         ActionView,
				LabelKey:       "Visible and accessible",
				DescriptionKey: "Show this menu and allow access to its pages and APIs.",
				DefaultRoles:   definition.DefaultRoles,
			},
		}
		if definition.Editable {
			actions = append(actions, ActionDefinition{
				Action:         ActionEdit,
				LabelKey:       "Allow editing",
				DescriptionKey: definition.EditDescriptionKey,
			})
		}
		actions = append(actions, definition.ExtraActions...)
		RegisterResource(ResourceDefinition{
			Resource:      definition.Resource,
			LabelKey:      definition.LabelKey,
			Group:         definition.Group,
			GroupLabelKey: definition.GroupLabelKey,
			Sort:          definition.Sort,
			Actions:       actions,
		})
	}
}

func AdminMenuResources() []string {
	result := make([]string, 0, len(adminMenuDefinitions))
	for _, definition := range adminMenuDefinitions {
		result = append(result, definition.Resource)
	}
	return result
}
