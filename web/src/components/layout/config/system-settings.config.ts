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
import type { TFunction } from 'i18next'
import {
  Box,
  CreditCard,
  Database,
  Layout,
  Route,
  Settings,
  Shield,
  ShieldAlert,
  Wrench,
} from 'lucide-react'

import { getAuthSectionNavItems } from '@/features/system-settings/auth/section-registry.tsx'
import { getBillingSectionNavItems } from '@/features/system-settings/billing/section-registry.tsx'
import { getContentSectionNavItems } from '@/features/system-settings/content/section-registry.tsx'
import { getModelsSectionNavItems } from '@/features/system-settings/models/section-registry.tsx'
import { getOperationsSectionNavItems } from '@/features/system-settings/operations/section-registry.tsx'
import { getPolicySectionNavItems } from '@/features/system-settings/request-policies/section-registry'
import { getSecuritySectionNavItems } from '@/features/system-settings/security/section-registry.tsx'
import { getSiteSectionNavItems } from '@/features/system-settings/site/section-registry.tsx'
import { getSystemTuningSectionNavItems } from '@/features/system-settings/system-tuning/section-registry.tsx'

import type { NavGroup, SidebarBadges, SidebarView } from '../types'

type SectionNavItem = {
  title: string
  url: string
  badge?: string
}

function pickSectionItems(
  catalog: Map<string, SectionNavItem>,
  urls: readonly string[]
): SectionNavItem[] {
  return urls
    .map((url) => catalog.get(url))
    .filter((item): item is SectionNavItem => Boolean(item))
}

/**
 * Sidebar nav groups for the System Settings nested view.
 *
 * Sections are grouped by user-facing domain rather than backend storage group.
 * Every item keeps its original `/system-settings/<group>/<section>` URL so
 * route guards, deep links, and Casbin `system_settings.<group>.<section>`
 * permissions remain 100% compatible.
 */
function getSystemSettingsNavGroups(
  t: TFunction,
  badges: SidebarBadges
): NavGroup[] {
  const allItems: SectionNavItem[] = [
    ...getSiteSectionNavItems(t),
    ...getAuthSectionNavItems(t),
    ...getBillingSectionNavItems(t, {
      'model-pricing': badges.modelPricing,
    }),
    ...getModelsSectionNavItems(t),
    ...getPolicySectionNavItems(t),
    ...getSecuritySectionNavItems(t),
    ...getContentSectionNavItems(t),
    ...getOperationsSectionNavItems(t),
    ...getSystemTuningSectionNavItems(t),
  ]
  const byUrl = new Map(allItems.map((item) => [item.url, item]))

  return [
    {
      id: 'system-administration',
      title: t('System Administration'),
      items: [
        {
          title: t('Site & Branding'),
          icon: Settings,
          items: pickSectionItems(byUrl, [
            '/system-settings/site/system-info',
            '/system-settings/operations/behavior',
            '/system-settings/site/header-navigation',
            '/system-settings/site/sidebar-modules',
            '/system-settings/site/notice',
          ]),
        },
        {
          title: t('Console Content'),
          icon: Layout,
          items: pickSectionItems(byUrl, [
            '/system-settings/content/dashboard',
            '/system-settings/content/announcements',
            '/system-settings/content/api-info',
            '/system-settings/content/faq',
            '/system-settings/content/uptime-kuma',
            '/system-settings/content/chat',
          ]),
        },
        {
          title: t('Authentication'),
          icon: Shield,
          items: pickSectionItems(byUrl, [
            '/system-settings/auth/basic-auth',
            '/system-settings/auth/passkey',
            '/system-settings/auth/oauth',
            '/system-settings/auth/custom-oauth',
            '/system-settings/auth/bot-protection',
            '/system-settings/auth/login-protection',
            '/system-settings/system-tuning/login-session-policy',
          ]),
        },
        {
          title: t('Security & Limits'),
          icon: ShieldAlert,
          items: pickSectionItems(byUrl, [
            '/system-settings/security/rate-limit',
            '/system-settings/system-tuning/gateway-rate-limit',
            '/system-settings/security/token-limits',
            '/system-settings/security/ssrf',
          ]),
        },
        {
          title: t('Models'),
          icon: Box,
          items: pickSectionItems(byUrl, [
            '/system-settings/models/global',
            '/system-settings/models/claude',
            '/system-settings/models/gemini',
            '/system-settings/models/grok',
            '/system-settings/content/drawing',
            '/system-settings/models/model-deployment',
          ]),
        },
        {
          title: t('Request policies'),
          icon: Route,
          items: pickSectionItems(byUrl, [
            '/system-settings/request-policies/routing',
            '/system-settings/system-tuning/group-retry-times',
            '/system-settings/system-tuning/relay-timeout',
            '/system-settings/request-policies/health',
            '/system-settings/request-policies/filtering',
            '/system-settings/system-tuning/relay-error-display',
          ]),
        },
        {
          title: t('Billing & Payment'),
          icon: CreditCard,
          badge: badges.modelPricing,
          items: pickSectionItems(byUrl, [
            '/system-settings/billing/quota',
            '/system-settings/billing/currency',
            '/system-settings/billing/model-pricing',
            '/system-settings/billing/group-pricing',
            '/system-settings/billing/payment',
            '/system-settings/billing/checkin',
            '/system-settings/system-tuning/export-settings',
          ]),
        },
        {
          title: t('Logs & Data Pipelines'),
          icon: Database,
          items: pickSectionItems(byUrl, [
            '/system-settings/operations/logs',
            '/system-settings/operations/request-log',
            '/system-settings/system-tuning/log-export',
            '/system-settings/system-tuning/log-query',
            '/system-settings/system-tuning/relay-log-pipeline',
            '/system-settings/system-tuning/ledger-detail',
            '/system-settings/system-tuning/settlement-guard',
            '/system-settings/system-tuning/ledger-pipeline',
            '/system-settings/system-tuning/fallback-backfill',
          ]),
        },
        {
          title: t('Operations & Infrastructure'),
          icon: Wrench,
          items: pickSectionItems(byUrl, [
            '/system-settings/operations/email',
            '/system-settings/operations/alerts',
            '/system-settings/operations/performance',
            '/system-settings/system-tuning/database-pool',
            '/system-settings/operations/worker',
            '/system-settings/operations/node-control',
            '/system-settings/operations/update-checker',
          ]),
        },
      ],
    },
  ]
}

/**
 * Nested sidebar view for `/system-settings/*`.
 *
 * Activates the Vercel / Cloudflare-style drill-in sidebar:
 * the root navigation is replaced by the system administration
 * groups, with a "Back to Dashboard" affordance in the header.
 */
export const SYSTEM_SETTINGS_VIEW: SidebarView = {
  id: 'system-settings',
  pathPattern: /^\/system-settings(\/|$)/,
  parent: {
    to: '/dashboard/overview',
    label: 'Back to Dashboard',
  },
  getNavGroups: getSystemSettingsNavGroups,
}
