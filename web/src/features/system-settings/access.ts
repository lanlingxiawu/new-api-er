import {
  canEditSystemSettingsScope,
  canViewAnySystemSettings,
  canViewSystemSettingsScope,
} from '@/lib/admin-permissions'
import type { AuthUser } from '@/stores/auth-store'

export const SYSTEM_SETTINGS_GROUPS = [
  'site',
  'content',
  'auth',
  'security',
  'models',
  'request-policies',
  'billing',
  'operations',
  'system-tuning',
] as const

export type SystemSettingsGroup = (typeof SYSTEM_SETTINGS_GROUPS)[number]

export const SYSTEM_SETTINGS_SECTIONS: Record<SystemSettingsGroup, string[]> = {
  site: ['system-info', 'header-navigation', 'sidebar-modules', 'notice'],
  content: [
    'dashboard',
    'announcements',
    'api-info',
    'faq',
    'uptime-kuma',
    'chat',
    'drawing',
  ],
  auth: [
    'basic-auth',
    'passkey',
    'oauth',
    'custom-oauth',
    'bot-protection',
    'login-protection',
  ],
  security: ['rate-limit', 'token-limits', 'ssrf'],
  models: ['global', 'claude', 'gemini', 'grok', 'model-deployment'],
  'request-policies': ['routing', 'health', 'filtering'],
  billing: [
    'quota',
    'currency',
    'model-pricing',
    'group-pricing',
    'payment',
    'checkin',
  ],
  operations: [
    'behavior',
    'logs',
    'request-log',
    'email',
    'alerts',
    'performance',
    'worker',
    'node-control',
    'update-checker',
  ],
  'system-tuning': [
    'login-session-policy',
    'gateway-rate-limit',
    'group-retry-times',
    'relay-timeout',
    'relay-error-display',
    'export-settings',
    'log-export',
    'log-query',
    'relay-log-pipeline',
    'ledger-detail',
    'settlement-guard',
    'ledger-pipeline',
    'fallback-backfill',
    'database-pool',
  ],
}

/**
 * Ordered list of all settings sections matching the visual sidebar order.
 * Used when resolving the landing page of `/system-settings` without a group.
 */
const ORDERED_SETTINGS_SECTIONS: ReadonlyArray<{
  group: SystemSettingsGroup
  section: string
}> = [
  { group: 'site', section: 'system-info' },
  { group: 'operations', section: 'behavior' },
  { group: 'site', section: 'header-navigation' },
  { group: 'site', section: 'sidebar-modules' },
  { group: 'site', section: 'notice' },
  { group: 'content', section: 'dashboard' },
  { group: 'content', section: 'announcements' },
  { group: 'content', section: 'api-info' },
  { group: 'content', section: 'faq' },
  { group: 'content', section: 'uptime-kuma' },
  { group: 'content', section: 'chat' },
  { group: 'auth', section: 'basic-auth' },
  { group: 'auth', section: 'passkey' },
  { group: 'auth', section: 'oauth' },
  { group: 'auth', section: 'custom-oauth' },
  { group: 'auth', section: 'bot-protection' },
  { group: 'auth', section: 'login-protection' },
  { group: 'system-tuning', section: 'login-session-policy' },
  { group: 'security', section: 'rate-limit' },
  { group: 'system-tuning', section: 'gateway-rate-limit' },
  { group: 'security', section: 'token-limits' },
  { group: 'security', section: 'ssrf' },
  { group: 'models', section: 'global' },
  { group: 'models', section: 'claude' },
  { group: 'models', section: 'gemini' },
  { group: 'models', section: 'grok' },
  { group: 'content', section: 'drawing' },
  { group: 'models', section: 'model-deployment' },
  { group: 'request-policies', section: 'routing' },
  { group: 'system-tuning', section: 'group-retry-times' },
  { group: 'system-tuning', section: 'relay-timeout' },
  { group: 'request-policies', section: 'health' },
  { group: 'request-policies', section: 'filtering' },
  { group: 'system-tuning', section: 'relay-error-display' },
  { group: 'billing', section: 'quota' },
  { group: 'billing', section: 'currency' },
  { group: 'billing', section: 'model-pricing' },
  { group: 'billing', section: 'group-pricing' },
  { group: 'billing', section: 'payment' },
  { group: 'billing', section: 'checkin' },
  { group: 'system-tuning', section: 'export-settings' },
  { group: 'operations', section: 'logs' },
  { group: 'operations', section: 'request-log' },
  { group: 'system-tuning', section: 'log-export' },
  { group: 'system-tuning', section: 'log-query' },
  { group: 'system-tuning', section: 'relay-log-pipeline' },
  { group: 'system-tuning', section: 'ledger-detail' },
  { group: 'system-tuning', section: 'settlement-guard' },
  { group: 'system-tuning', section: 'ledger-pipeline' },
  { group: 'system-tuning', section: 'fallback-backfill' },
  { group: 'operations', section: 'email' },
  { group: 'operations', section: 'alerts' },
  { group: 'operations', section: 'performance' },
  { group: 'system-tuning', section: 'database-pool' },
  { group: 'operations', section: 'worker' },
  { group: 'operations', section: 'node-control' },
  { group: 'operations', section: 'update-checker' },
]

export function systemSettingsScope(group: string, section: string): string {
  return `${group}.${section}`
}

export function canViewSettingsSection(
  user: AuthUser | null | undefined,
  group: string,
  section: string
): boolean {
  return canViewSystemSettingsScope(user, systemSettingsScope(group, section))
}

export function canEditSettingsSection(
  user: AuthUser | null | undefined,
  group: string,
  section: string
): boolean {
  return canEditSystemSettingsScope(user, systemSettingsScope(group, section))
}

export { canViewAnySystemSettings }

export function scopeFromSystemSettingsUrl(url: string): string | null {
  const match = url.match(/^\/system-settings\/([^/?]+)\/([^/?]+)/)
  if (!match) return null
  return systemSettingsScope(match[1], match[2])
}

export function firstVisibleSettingsSection(
  user: AuthUser | null | undefined,
  group?: SystemSettingsGroup
): { group: SystemSettingsGroup; section: string } | null {
  if (group) {
    for (const section of SYSTEM_SETTINGS_SECTIONS[group]) {
      if (canViewSettingsSection(user, group, section)) {
        return { group, section }
      }
    }
    return null
  }
  for (const candidate of ORDERED_SETTINGS_SECTIONS) {
    if (canViewSettingsSection(user, candidate.group, candidate.section)) {
      return candidate
    }
  }
  return null
}
