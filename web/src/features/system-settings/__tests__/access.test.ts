import i18next from 'i18next'
import { afterEach, describe, expect, it } from 'vitest'

import { SYSTEM_SETTINGS_VIEW } from '@/components/layout/config/system-settings.config'
import { useAuthStore, type AuthUser } from '@/stores/auth-store'

import {
  SYSTEM_SETTINGS_GROUPS,
  SYSTEM_SETTINGS_SECTIONS,
  canViewSettingsSection,
  firstVisibleSettingsSection,
} from '../access'
import {
  requireSystemSettingsSection,
  redirectToFirstVisibleSystemSettings,
} from '../route-access'

const pageSections = SYSTEM_SETTINGS_VIEW.getNavGroups(i18next.t, {})
  .flatMap((group) => group.items)
  .flatMap((item) => item.items ?? [])
  .map((item) => String(item.url).replace('/system-settings/', '').split('/'))

afterEach(() => useAuthStore.setState(useAuthStore.getInitialState(), true))

// 这张分区表是「系统设置」入口与索引路由的唯一依据：后端有 scope、页面有分区，但这里漏登记，
// 只被授予该 scope 的管理员看不到入口，索引路由还会把他重定向到 /403。

function userWithScopes(...scopes: string[]): AuthUser {
  const admin_permissions: Record<string, Record<string, boolean>> = {}
  for (const scope of scopes) {
    admin_permissions[`system_settings.${scope}`] = { view: true }
  }
  return {
    id: 1,
    username: 'section-admin',
    role: 10,
    permissions: { admin_permissions },
  } as AuthUser
}

describe('system settings section registry', () => {
  it('keeps the entry index aligned with every actual settings page', () => {
    expect(
      SYSTEM_SETTINGS_GROUPS.flatMap((group) =>
        SYSTEM_SETTINGS_SECTIONS[group].map((section) => `${group}/${section}`)
      ).sort()
    ).toEqual(pageSections.map((parts) => parts.join('/')).sort())
  })

  it.each(pageSections)(
    'single-scope admins can enter and leave %s/%s',
    (group, section) => {
      const user = userWithScopes(`${group}.${section}`)
      useAuthStore.getState().auth.setUser(user)
      expect(firstVisibleSettingsSection(user)).toEqual({ group, section })
      const settingsGroup = group as (typeof SYSTEM_SETTINGS_GROUPS)[number]
      expect(() =>
        requireSystemSettingsSection(settingsGroup, section, [section])
      ).not.toThrow()
      let target: unknown
      try {
        redirectToFirstVisibleSystemSettings()
      } catch (error) {
        target = error
      }
      expect(target).toMatchObject({
        options: { href: `/system-settings/${group}/${section}` },
      })
      useAuthStore.getState().auth.setUser(userWithScopes())
      expect(() =>
        requireSystemSettingsSection(settingsGroup, section, [section])
      ).toThrow()
    }
  )

  it('exposes every group exactly once with a non-empty section list', () => {
    const groups = Object.keys(SYSTEM_SETTINGS_SECTIONS)
    expect(new Set(groups).size).toBe(groups.length)
    expect(groups.sort()).toEqual([...SYSTEM_SETTINGS_GROUPS].sort())
    for (const group of SYSTEM_SETTINGS_GROUPS) {
      const sections = SYSTEM_SETTINGS_SECTIONS[group]
      expect(sections.length).toBeGreaterThan(0)
      expect(new Set(sections).size).toBe(sections.length)
    }
  })

  it('registers the relay timeout section under system tuning', () => {
    expect(SYSTEM_SETTINGS_SECTIONS['system-tuning']).toContain('relay-timeout')
  })

  it('groups similar settings together across the 9 visual categories', () => {
    const categories = SYSTEM_SETTINGS_VIEW.getNavGroups(i18next.t, {})
      .flatMap((group) => group.items)
      .map((item) => ({
        title: item.title,
        urls: (item.items ?? []).map((child) => String(child.url)),
      }))
    expect(categories.map((c) => c.title)).toEqual([
      'Site & Branding',
      'Console Content',
      'Authentication',
      'Security & Limits',
      'Models',
      'Request policies',
      'Billing & Payment',
      'Logs & Data Pipelines',
      'Operations & Infrastructure',
    ])
    const byTitle = new Map(categories.map((c) => [c.title, c.urls]))
    expect(byTitle.get('Authentication')).toContain(
      '/system-settings/system-tuning/login-session-policy'
    )
    expect(byTitle.get('Security & Limits')).toEqual([
      '/system-settings/security/rate-limit',
      '/system-settings/system-tuning/gateway-rate-limit',
      '/system-settings/security/token-limits',
      '/system-settings/security/ssrf',
    ])
    expect(byTitle.get('Request policies')).toEqual([
      '/system-settings/request-policies/routing',
      '/system-settings/system-tuning/group-retry-times',
      '/system-settings/system-tuning/relay-timeout',
      '/system-settings/request-policies/health',
      '/system-settings/request-policies/filtering',
      '/system-settings/system-tuning/relay-error-display',
    ])
  })

  it.each(
    SYSTEM_SETTINGS_GROUPS.flatMap((group) =>
      SYSTEM_SETTINGS_SECTIONS[group].map(
        (section) => [group, section] as const
      )
    )
  )('opens %s/%s for an admin holding only that scope', (group, section) => {
    const user = userWithScopes(`${group}.${section}`)
    expect(canViewSettingsSection(user, group, section)).toBe(true)
    expect(firstVisibleSettingsSection(user)).toEqual({ group, section })
  })

  it('returns null when the admin holds no settings scope at all', () => {
    expect(firstVisibleSettingsSection(userWithScopes())).toBeNull()
    expect(firstVisibleSettingsSection(null)).toBeNull()
  })
})
