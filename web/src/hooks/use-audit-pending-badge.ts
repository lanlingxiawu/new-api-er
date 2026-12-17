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
import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'

import type { SidebarBadges } from '@/components/layout/types'
import type { ApiResponse } from '@/features/profile/types'
import {
  selfSecurityGet,
  type SelfSecurityUnreadCount,
} from '@/features/usage-logs/audit/self/api'
import { toIntlLocale } from '@/i18n/languages'
import { hasPermission } from '@/lib/admin-permissions'
import { api } from '@/lib/api'
import { formatNumber } from '@/lib/format'
import { ROLE } from '@/lib/roles'
import {
  createServerError,
  getServerErrorStatus,
} from '@/lib/server-error-message'
import { useAuthStore, type AuthUser } from '@/stores/auth-store'
import {
  useSelfSecurityReadStore,
  type SelfSecurityReadCursor,
} from '@/stores/self-security-read-store'

export function auditPendingScope(user: AuthUser | null) {
  if (
    user &&
    user.role >= ROLE.ADMIN &&
    hasPermission(user, 'audit', 'read') &&
    hasPermission(user, 'audit_security', 'read')
  ) {
    return 'security'
  }
  if (user?.is_employee) return 'customers'
  return user?.role === ROLE.USER ? 'my-security' : undefined
}

export interface SelfSecurityUnreadState {
  badge?: SidebarBadges['auditPending']
  latest?: SelfSecurityReadCursor
  ready: boolean
}

export function useSelfSecurityUnread(
  enabled: boolean
): SelfSecurityUnreadState {
  const { t, i18n } = useTranslation()
  const user = useAuthStore((state) => state.auth.user)
  const sid = useAuthStore((state) => state.auth.session?.sid)
  const storedCursor = useSelfSecurityReadStore((state) =>
    user ? state.cursors[user.id] : undefined
  )
  const cursor =
    storedCursor &&
    Number.isInteger(storedCursor.updatedAt) &&
    storedCursor.updatedAt > 0 &&
    Number.isInteger(storedCursor.alertId) &&
    storedCursor.alertId > 0
      ? storedCursor
      : undefined
  const query = useQuery({
    queryKey: [
      'self-security',
      user?.id,
      'unread-count',
      sid,
      user?.role,
      user?.is_employee,
      cursor?.updatedAt,
      cursor?.alertId,
    ],
    queryFn: ({ signal }) =>
      selfSecurityGet<SelfSecurityUnreadCount>(
        'unread-count',
        signal,
        cursor
          ? {
              read_updated_at: cursor.updatedAt,
              read_alert_id: cursor.alertId,
            }
          : undefined,
        true
      ),
    enabled: (query) =>
      enabled && !!sid && getServerErrorStatus(query.state.error) !== 403,
    staleTime: 60_000,
    refetchInterval: 60_000,
    refetchIntervalInBackground: false,
    refetchOnWindowFocus: true,
    retry: false,
    gcTime: 0,
    meta: { errorToast: false, errorRedirect: false },
  })
  const data = query.data
  const latest = data?.latest
  const validLatest =
    latest === undefined ||
    (Number.isInteger(latest.updated_at) &&
      latest.updated_at > 0 &&
      Number.isInteger(latest.alert_id) &&
      latest.alert_id > 0)
  const valid =
    data &&
    Number.isInteger(data.count) &&
    data.count >= 0 &&
    data.count <= 100 &&
    validLatest &&
    (data.count === 0 || latest !== undefined)
  if (!enabled || !sid || query.isError || !data || !valid) {
    return { ready: false }
  }
  const result: SelfSecurityUnreadState = { ready: true }
  if (latest) {
    result.latest = { updatedAt: latest.updated_at, alertId: latest.alert_id }
  }
  if (!data.count) return result
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const total =
    data.count >= 100
      ? t('At least {{total}}', { total: formatNumber(100, locale) })
      : formatNumber(data.count, locale)
  result.badge = {
    value: data.count >= 100 ? `${formatNumber(99, locale)}+` : total,
    label: t('Unread security alerts: {{total}}', { total }),
    search: { scope: 'my-security' },
    onNavigate: () => {
      void query.refetch({ cancelRefetch: false })
    },
  }
  return result
}

export function useAuditPendingBadge(): SidebarBadges['auditPending'] {
  const { t, i18n } = useTranslation()
  const user = useAuthStore((state) => state.auth.user)
  const sid = useAuthStore((state) => state.auth.session?.sid)
  const scope = auditPendingScope(user)
  const selfUnread = useSelfSecurityUnread(scope === 'my-security')
  const query = useQuery({
    queryKey:
      scope === 'security'
        ? [
            'audit-security',
            user?.id,
            user?.role,
            user?.permissions,
            'pending-count',
            sid,
          ]
        : [
            'customer-audit',
            user?.id,
            'pending-count',
            sid,
            user?.role,
            user?.is_employee,
          ],
    queryFn: async ({ signal }) => {
      const path =
        scope === 'security'
          ? '/api/audit/security/pending-count'
          : '/api/user/employee/customers/security/pending-count'
      const { data } = await api.get<ApiResponse<{ count: number }>>(path, {
        signal,
        // Query owns deduplication and cancellation. Reusing a cancelled
        // HTTP promise during a remount would suppress the initial badge.
        disableDuplicate: true,
      })
      const count = data.data?.count
      if (
        !data.success ||
        count == null ||
        !Number.isInteger(count) ||
        count < 0 ||
        count > 100
      ) {
        throw createServerError(data, t('Failed to load audit records'))
      }
      return count
    },
    enabled: (query) =>
      (scope === 'security' || scope === 'customers') &&
      !!sid &&
      getServerErrorStatus(query.state.error) !== 403,
    staleTime: 60_000,
    refetchInterval: 60_000,
    refetchIntervalInBackground: false,
    refetchOnWindowFocus: true,
    retry: false,
    gcTime: 0,
    meta: { errorToast: false, errorRedirect: false },
  })
  if (scope === 'my-security') return selfUnread.badge
  if (!scope || !sid || query.isError || !query.data) return undefined
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const total =
    query.data >= 100
      ? t('At least {{total}}', { total: formatNumber(100, locale) })
      : formatNumber(query.data, locale)
  return {
    value: query.data >= 100 ? `${formatNumber(99, locale)}+` : total,
    label:
      scope === 'security'
        ? t('Unprocessed security alerts: {{total}}', { total })
        : t('Unprocessed customer risk records: {{total}}', { total }),
    search: {
      scope,
      tab: scope === 'customers' ? 'risk' : undefined,
      view: 'unresolved',
    },
    onNavigate: () => {
      void query.refetch({ cancelRefetch: false })
    },
  }
}
