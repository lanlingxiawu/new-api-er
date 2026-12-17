package authz

import (
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAdminMenuResources_RegisteredWithAdminBaseline(t *testing.T) {
	resources := AdminMenuResources()
	require.Len(t, resources, 11)
	assert.Equal(t, []string{
		ResourceAdminMenuChannels,
		ResourceAdminMenuModels,
		ResourceAdminMenuUsers,
		ResourceAdminMenuSubscriptions,
		ResourceAdminMenuRedemptionCodes,
		ResourceAdminMenuVeridropDetection,
		ResourceAdminMenuPriceMonitor,
		ResourceAdminMenuEmployees,
		ResourceAdminMenuBusinessOverview,
		ResourceAdminMenuRequestLogs,
		ResourceAdminMenuSystemInfo,
	}, resources)

	admin, ok := roleSpec(BuiltInRoleAdmin)
	require.True(t, ok)
	root, ok := roleSpec(BuiltInRoleRoot)
	require.True(t, ok)
	adminGrants := roleGrants(admin)
	rootGrants := roleGrants(root)

	// Request logs and system info default OFF for ordinary administrators —
	// they must be granted per user by root. Every other menu resource keeps
	// its historical baseline of ON for ordinary administrators.
	adminBaselineOff := map[string]bool{
		ResourceAdminMenuRequestLogs:  true,
		ResourceAdminMenuSystemInfo:   true,
		ResourceAdminMenuPriceMonitor: true,
	}

	for _, resource := range resources {
		permission := Permission{Resource: resource, Action: ActionView}
		assert.True(t, isKnownPermission(permission))
		assert.True(t, rootGrants[resource][ActionView], "root must always be granted %s", resource)
		if adminBaselineOff[resource] {
			assert.False(t, adminGrants[resource][ActionView], "%s must default off for ordinary administrators", resource)
		} else {
			assert.True(t, adminGrants[resource][ActionView], "%s must default on for ordinary administrators", resource)
		}
	}

	actions := catalogActions(ResourceAdminMenuPriceMonitor)
	require.Len(t, actions, 2)
	assert.Equal(t, ActionView, actions[0].Action)
	assert.Equal(t, ActionEdit, actions[1].Action)
	assert.False(t, adminGrants[ResourceAdminMenuPriceMonitor][ActionEdit])
	assert.True(t, rootGrants[ResourceAdminMenuPriceMonitor][ActionEdit])

	veridropActions := catalogActions(ResourceAdminMenuVeridropDetection)
	require.Len(t, veridropActions, 2)
	assert.Equal(t, ActionView, veridropActions[0].Action)
	assert.Equal(t, ActionEdit, veridropActions[1].Action)
	assert.True(t, adminGrants[ResourceAdminMenuVeridropDetection][ActionView])
	assert.False(t, adminGrants[ResourceAdminMenuVeridropDetection][ActionEdit])
	assert.True(t, rootGrants[ResourceAdminMenuVeridropDetection][ActionEdit])

	expectedCatalog := map[string]struct {
		group      string
		groupLabel string
		sort       int
	}{
		ResourceAdminMenuChannels:          {group: "admin-menu-operations", groupLabel: "Operations & Business", sort: 101},
		ResourceAdminMenuModels:            {group: "admin-menu-operations", groupLabel: "Operations & Business", sort: 102},
		ResourceAdminMenuUsers:             {group: "admin-menu-operations", groupLabel: "Operations & Business", sort: 103},
		ResourceAdminMenuSubscriptions:     {group: "admin-menu-operations", groupLabel: "Operations & Business", sort: 104},
		ResourceAdminMenuRedemptionCodes:   {group: "admin-menu-operations", groupLabel: "Operations & Business", sort: 105},
		ResourceAdminMenuVeridropDetection: {group: "admin-menu-operations", groupLabel: "Operations & Business", sort: 106},
		ResourceAdminMenuPriceMonitor:      {group: "admin-menu-operations", groupLabel: "Operations & Business", sort: 107},
		ResourceAdminMenuEmployees:         {group: "admin-menu-operations", groupLabel: "Operations & Business", sort: 108},
		ResourceAdminMenuBusinessOverview:  {group: "admin-menu-operations", groupLabel: "Operations & Business", sort: 109},
		ResourceAdminMenuRequestLogs:       {group: "admin-menu-platform", groupLabel: "Platform & Settings", sort: 201},
		ResourceAdminMenuSystemInfo:        {group: "admin-menu-platform", groupLabel: "Platform & Settings", sort: 202},
	}
	checked := 0
	for _, resource := range Catalog() {
		expected, ok := expectedCatalog[resource.Resource]
		if !ok {
			continue
		}
		assert.Equal(t, expected.group, resource.Group, resource.Resource)
		assert.Equal(t, expected.groupLabel, resource.GroupLabelKey, resource.Resource)
		assert.Equal(t, expected.sort, resource.Sort, resource.Resource)
		checked++
	}
	assert.Equal(t, len(expectedCatalog), checked)
}

func TestNormalizeEditableAdminMenuActions(t *testing.T) {
	assert.Equal(t, map[string]bool{ActionView: true, ActionEdit: true},
		normalizePermissionActions(ResourceAdminMenuPriceMonitor, map[string]bool{ActionEdit: true}))
	assert.Equal(t, map[string]bool{ActionView: false, ActionEdit: false},
		normalizePermissionActions(ResourceAdminMenuPriceMonitor, map[string]bool{ActionView: false, ActionEdit: true}))
	assert.Equal(t, map[string]bool{ActionView: true, ActionEdit: true},
		normalizePermissionActions(ResourceAdminMenuVeridropDetection, map[string]bool{ActionEdit: true}))
	assert.Equal(t, map[string]bool{ActionView: false, ActionEdit: false},
		normalizePermissionActions(ResourceAdminMenuVeridropDetection, map[string]bool{ActionView: false, ActionEdit: true}))
}

func TestAdminMenuPermissions_UserDenyAndRootBypass(t *testing.T) {
	db := newAuthzTestDB(t)
	require.NoError(t, Init(db))
	const userID = 92001

	assert.True(t, Can(userID, common.RoleAdminUser, AdminMenuChannelsView))
	require.NoError(t, SetUserPermissions(userID, PermissionsMap{
		ResourceAdminMenuChannels: {ActionView: false},
	}))
	assert.False(t, Can(userID, common.RoleAdminUser, AdminMenuChannelsView))
	assert.True(t, Can(userID, common.RoleRootUser, AdminMenuChannelsView))
	assert.False(t, Can(userID, common.RoleCommonUser, AdminMenuChannelsView))
}

func TestAdminMenuRequestLogsAndSystemInfo_DefaultOffWithPerUserGrant(t *testing.T) {
	db := newAuthzTestDB(t)
	require.NoError(t, Init(db))
	const userID = 92002

	// Default OFF for ordinary administrators; root always bypasses via the
	// superuser role regardless of the per-user policy.
	assert.False(t, Can(userID, common.RoleAdminUser, AdminMenuRequestLogsView))
	assert.False(t, Can(userID, common.RoleAdminUser, AdminMenuSystemInfoView))
	assert.True(t, Can(userID, common.RoleRootUser, AdminMenuRequestLogsView))
	assert.True(t, Can(userID, common.RoleRootUser, AdminMenuSystemInfoView))
	assert.False(t, Can(userID, common.RoleCommonUser, AdminMenuRequestLogsView))

	// Root grants only request_logs to this administrator; system_info stays off.
	require.NoError(t, SetUserPermissions(userID, PermissionsMap{
		ResourceAdminMenuRequestLogs: {ActionView: true},
	}))
	assert.True(t, Can(userID, common.RoleAdminUser, AdminMenuRequestLogsView))
	assert.False(t, Can(userID, common.RoleAdminUser, AdminMenuSystemInfoView))

	// Revoking returns to the default-off baseline.
	require.NoError(t, SetUserPermissions(userID, PermissionsMap{
		ResourceAdminMenuRequestLogs: {ActionView: false},
	}))
	assert.False(t, Can(userID, common.RoleAdminUser, AdminMenuRequestLogsView))
}

func TestAdminMenuRequestLogsDetailAction(t *testing.T) {
	var found bool
	for _, resource := range Catalog() {
		if resource.Resource != ResourceAdminMenuRequestLogs {
			continue
		}
		found = true
		actions := make([]string, 0, len(resource.Actions))
		for _, action := range resource.Actions {
			actions = append(actions, action.Action)
			assert.Empty(t, action.DefaultRoles, "request log grants stay off by default: %s", action.Action)
		}
		assert.Equal(t, []string{ActionView, ActionViewDetail}, actions)
	}
	assert.True(t, found)

	// view_detail depends on view, exactly like edit does elsewhere.
	assert.Equal(t, map[string]bool{ActionView: true, ActionViewDetail: true},
		normalizePermissionActions(ResourceAdminMenuRequestLogs, map[string]bool{ActionViewDetail: true}))
	assert.Equal(t, map[string]bool{ActionView: false, ActionViewDetail: false},
		normalizePermissionActions(ResourceAdminMenuRequestLogs, map[string]bool{ActionView: false, ActionViewDetail: true}))
	assert.Equal(t, map[string]bool{ActionView: true},
		normalizePermissionActions(ResourceAdminMenuRequestLogs, map[string]bool{ActionView: true}))
	// Resources without dependent actions are returned untouched.
	untouched := map[string]bool{ActionView: false}
	assert.Equal(t, untouched, normalizePermissionActions(ResourceAdminMenuSystemInfo, untouched))
}

func TestAdminMenuRequestLogsDetail_DefaultOffWithPerUserGrant(t *testing.T) {
	db := newAuthzTestDB(t)
	require.NoError(t, Init(db))
	const userID = 92003

	assert.False(t, Can(userID, common.RoleAdminUser, AdminMenuRequestLogsViewDetail))
	assert.True(t, Can(userID, common.RoleRootUser, AdminMenuRequestLogsViewDetail))

	require.NoError(t, SetUserPermissions(userID, PermissionsMap{
		ResourceAdminMenuRequestLogs: {ActionView: true},
	}))
	assert.True(t, Can(userID, common.RoleAdminUser, AdminMenuRequestLogsView))
	assert.False(t, Can(userID, common.RoleAdminUser, AdminMenuRequestLogsViewDetail), "the list grant alone does not open details")

	require.NoError(t, SetUserPermissions(userID, PermissionsMap{
		ResourceAdminMenuRequestLogs: {ActionViewDetail: true},
	}))
	assert.True(t, Can(userID, common.RoleAdminUser, AdminMenuRequestLogsViewDetail))
	assert.True(t, Can(userID, common.RoleAdminUser, AdminMenuRequestLogsView), "a detail grant implies the list")
}
