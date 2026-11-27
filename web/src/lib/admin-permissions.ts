/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
import type { AuthUser } from '@/stores/auth-store'

import { ROLE } from './roles'

export type AdminPermissionMatrix = Record<string, Record<string, boolean>>
export type AdminCapabilities = AdminPermissionMatrix

export const ADMIN_PERMISSION_RESOURCES = {
  AUDIT: 'audit',
  AUDIT_SECURITY: 'audit_security',
  CHANNEL: 'channel',
  ADMIN_ACCESS_TOKEN: 'admin_access_token',
  VERIDROP_DETECTION: 'admin_menu.veridrop_detection',
  PRICE_MONITOR: 'admin_menu.price_monitor',
  REQUEST_LOGS: 'admin_menu.request_logs',
  ADMIN_MENU_PREFIX: 'admin_menu.',
  SYSTEM_SETTINGS_PREFIX: 'system_settings.',
  TASK_PLUGIN: 'task_plugin',
} as const

export const ADMIN_PERMISSION_ACTIONS = {
  READ: 'read',
  OPERATE: 'operate',
  WRITE: 'write',
  SENSITIVE_WRITE: 'sensitive_write',
  SECRET_VIEW: 'secret_view',
  VIEW: 'view',
  EDIT: 'edit',
  BIND: 'bind',
  VIEW_DETAIL: 'view_detail',
  EXPORT: 'export',
  MANAGE: 'manage',
  DELETE: 'delete',
} as const

// The role whose baseline grants are used as defaults in the permission editor.
export const ADMIN_ROLE_KEY = 'admin'

// The permission catalog (resources, actions, labels and role baselines) is owned
// by the backend authz package and fetched from GET /api/authz/catalog. It is
// intentionally NOT duplicated here so the schema stays defined in one place.
// These types mirror the backend JSON shape.
export interface PermissionActionDef {
  action: string
  label_key: string
  description_key: string
}

export interface PermissionResourceDef {
  resource: string
  label_key: string
  group?: string
  group_label_key?: string
  sort?: number
  actions: PermissionActionDef[]
}

export interface PermissionRoleDef {
  key: string
  name: string
  built_in: boolean
  superuser: boolean
  grants: AdminPermissionMatrix
}

export interface PermissionCatalog {
  resources: PermissionResourceDef[]
  roles: PermissionRoleDef[]
}

export const EMPTY_PERMISSION_CATALOG: PermissionCatalog = {
  resources: [],
  roles: [],
}

export function hasPermission(
  user: AuthUser | null | undefined,
  resource: string,
  action: string
): boolean {
  if (!user) return false
  if (
    resource === ADMIN_PERMISSION_RESOURCES.ADMIN_ACCESS_TOKEN &&
    user.role !== ROLE.ADMIN
  ) {
    return false
  }
  if (user.role === ROLE.SUPER_ADMIN) return true
  return user.permissions?.admin_permissions?.[resource]?.[action] === true
}

export function systemSettingsResource(scope: string): string {
  return `${ADMIN_PERMISSION_RESOURCES.SYSTEM_SETTINGS_PREFIX}${scope}`
}

export function adminMenuResource(menu: string): string {
  return `${ADMIN_PERMISSION_RESOURCES.ADMIN_MENU_PREFIX}${menu}`
}

export function canViewAdminMenu(
  user: AuthUser | null | undefined,
  menu: string
): boolean {
  return hasPermission(
    user,
    adminMenuResource(menu),
    ADMIN_PERMISSION_ACTIONS.VIEW
  )
}

export function canViewSystemSettingsScope(
  user: AuthUser | null | undefined,
  scope: string
): boolean {
  return [scope, ...(SETTINGS_COMPATIBILITY_SCOPES[scope] ?? [])].some(
    (candidate) =>
      hasPermission(
        user,
        systemSettingsResource(candidate),
        ADMIN_PERMISSION_ACTIONS.VIEW
      )
  )
}

export function canEditSystemSettingsScope(
  user: AuthUser | null | undefined,
  scope: string
): boolean {
  return [scope, ...(SETTINGS_COMPATIBILITY_SCOPES[scope] ?? [])].some(
    (candidate) =>
      hasPermission(
        user,
        systemSettingsResource(candidate),
        ADMIN_PERMISSION_ACTIONS.EDIT
      )
  )
}

const SETTINGS_COMPATIBILITY_SCOPES: Record<string, string[]> = {
  'request-policies.routing': [
    'models.routing-reliability',
    'models.channel-affinity',
  ],
  'request-policies.health': ['models.routing-reliability'],
  'request-policies.filtering': [],
}

export function policySectionAccess(
  user: AuthUser | null | undefined,
  legacy: string,
  action: 'view' | 'edit'
) {
  return (
    hasPermission(
      user,
      systemSettingsResource('request-policies.routing'),
      action
    ) || hasPermission(user, systemSettingsResource(legacy), action)
  )
}

export function canViewAnySystemSettings(
  user: AuthUser | null | undefined
): boolean {
  if (!user) return false
  if (user.role === ROLE.SUPER_ADMIN) return true
  const permissions = user.permissions?.admin_permissions ?? {}
  return Object.entries(permissions).some(
    ([resource, actions]) =>
      resource.startsWith(ADMIN_PERMISSION_RESOURCES.SYSTEM_SETTINGS_PREFIX) &&
      actions[ADMIN_PERMISSION_ACTIONS.VIEW] === true
  )
}

// roleGrants returns the baseline grant matrix for the given role key.
export function roleGrants(
  catalog: PermissionCatalog,
  roleKey: string
): AdminPermissionMatrix {
  return catalog.roles.find((role) => role.key === roleKey)?.grants ?? {}
}

export type PermissionPrerequisiteRule = {
  prerequisite: string
  dependents: string[]
}

// permissionPrerequisite returns, per resource, the base action and the
// dependent actions that require it: granting any dependent implies the
// prerequisite, and revoking the prerequisite revokes every dependent.
// Mirrors prerequisiteAction in the backend authz package.
export function permissionPrerequisite(
  resource: string
): PermissionPrerequisiteRule | null {
  if (
    resource.startsWith(ADMIN_PERMISSION_RESOURCES.SYSTEM_SETTINGS_PREFIX) ||
    resource === ADMIN_PERMISSION_RESOURCES.PRICE_MONITOR ||
    resource === ADMIN_PERMISSION_RESOURCES.VERIDROP_DETECTION
  ) {
    return {
      prerequisite: ADMIN_PERMISSION_ACTIONS.VIEW,
      dependents: [ADMIN_PERMISSION_ACTIONS.EDIT],
    }
  }
  if (resource === ADMIN_PERMISSION_RESOURCES.REQUEST_LOGS) {
    return {
      prerequisite: ADMIN_PERMISSION_ACTIONS.VIEW,
      dependents: [ADMIN_PERMISSION_ACTIONS.VIEW_DETAIL],
    }
  }
  if (resource === ADMIN_PERMISSION_RESOURCES.AUDIT) {
    return {
      prerequisite: ADMIN_PERMISSION_ACTIONS.READ,
      dependents: [ADMIN_PERMISSION_ACTIONS.EXPORT],
    }
  }
  if (resource === ADMIN_PERMISSION_RESOURCES.AUDIT_SECURITY) {
    return {
      prerequisite: ADMIN_PERMISSION_ACTIONS.READ,
      dependents: [
        ADMIN_PERMISSION_ACTIONS.MANAGE,
        ADMIN_PERMISSION_ACTIONS.EXPORT,
        ADMIN_PERMISSION_ACTIONS.DELETE,
      ],
    }
  }
  return null
}

// viewDependentActions is retained for callers that specifically inspect view
// dependents on a resource.
export function viewDependentActions(resource: string): string[] {
  const rule = permissionPrerequisite(resource)
  if (!rule || rule.prerequisite !== ADMIN_PERMISSION_ACTIONS.VIEW) return []
  return rule.dependents
}

// toggleAdminPermission applies a single permission checkbox/switch toggle
// along with intra-resource and cross-resource (audit_security -> audit:read)
// dependency rules.
export function toggleAdminPermission(
  selected: AdminPermissionMatrix,
  resource: string,
  action: string,
  checked: boolean
): AdminPermissionMatrix {
  const next: AdminPermissionMatrix = {
    ...selected,
    [resource]: { ...selected[resource], [action]: checked },
  }
  const rule = permissionPrerequisite(resource)
  if (rule) {
    if (rule.dependents.includes(action) && checked) {
      next[resource][rule.prerequisite] = true
    }
    if (action === rule.prerequisite && !checked) {
      for (const dependent of rule.dependents) {
        if (dependent in next[resource]) {
          next[resource][dependent] = false
        }
      }
    }
  }
  if (
    resource === ADMIN_PERMISSION_RESOURCES.AUDIT_SECURITY &&
    checked &&
    next[ADMIN_PERMISSION_RESOURCES.AUDIT]
  ) {
    next[ADMIN_PERMISSION_RESOURCES.AUDIT] = {
      ...next[ADMIN_PERMISSION_RESOURCES.AUDIT],
      [ADMIN_PERMISSION_ACTIONS.READ]: true,
    }
  }
  if (
    resource === ADMIN_PERMISSION_RESOURCES.AUDIT &&
    action === ADMIN_PERMISSION_ACTIONS.READ &&
    !checked &&
    next[ADMIN_PERMISSION_RESOURCES.AUDIT_SECURITY]
  ) {
    const clearedSecurity: Record<string, boolean> = {}
    for (const securityAction of Object.keys(
      next[ADMIN_PERMISSION_RESOURCES.AUDIT_SECURITY]
    )) {
      clearedSecurity[securityAction] = false
    }
    next[ADMIN_PERMISSION_RESOURCES.AUDIT_SECURITY] = clearedSecurity
  }
  return next
}

export function normalizeAdminPermissions(
  value: AdminPermissionMatrix | null | undefined,
  catalog: PermissionCatalog
): AdminPermissionMatrix {
  const baseline = roleGrants(catalog, ADMIN_ROLE_KEY)
  const normalized: AdminPermissionMatrix = {}
  for (const resource of catalog.resources) {
    const actions: Record<string, boolean> = {}
    for (const action of resource.actions) {
      actions[action.action] =
        value?.[resource.resource]?.[action.action] ??
        baseline[resource.resource]?.[action.action] ??
        false
    }
    const rule = permissionPrerequisite(resource.resource)
    if (rule && rule.prerequisite in actions) {
      if (actions[rule.prerequisite] === false) {
        for (const dependent of rule.dependents) {
          if (dependent in actions) actions[dependent] = false
        }
      } else if (
        rule.dependents.some((dependent) => actions[dependent] === true)
      ) {
        actions[rule.prerequisite] = true
      }
    }
    normalized[resource.resource] = actions
  }
  const audit = normalized[ADMIN_PERMISSION_RESOURCES.AUDIT]
  const auditSecurity = normalized[ADMIN_PERMISSION_RESOURCES.AUDIT_SECURITY]
  if (audit && auditSecurity) {
    if (audit[ADMIN_PERMISSION_ACTIONS.READ] === false) {
      for (const securityAction of Object.keys(auditSecurity)) {
        auditSecurity[securityAction] = false
      }
    } else if (Object.values(auditSecurity).some(Boolean)) {
      audit[ADMIN_PERMISSION_ACTIONS.READ] = true
    }
  }
  return normalized
}

// permissionMatrixToScopes lists the granted cells of a matrix as sorted
// `resource:action` scope keys.
export function permissionMatrixToScopes(
  matrix: AdminPermissionMatrix
): string[] {
  const scopes: string[] = []
  for (const [resource, actions] of Object.entries(matrix)) {
    for (const [action, granted] of Object.entries(actions)) {
      if (granted) scopes.push(`${resource}:${action}`)
    }
  }
  return scopes.sort()
}

// scopesToPermissionMatrix is the inverse of permissionMatrixToScopes; keys
// without a separator are ignored.
export function scopesToPermissionMatrix(
  scopes: readonly string[]
): AdminPermissionMatrix {
  const matrix: AdminPermissionMatrix = {}
  for (const scope of scopes) {
    const separator = scope.indexOf(':')
    if (separator <= 0) continue
    const resource = scope.slice(0, separator)
    const action = scope.slice(separator + 1)
    matrix[resource] = { ...matrix[resource], [action]: true }
  }
  return matrix
}
