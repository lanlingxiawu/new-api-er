import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, renderHook } from '@testing-library/react'
import type { ReactNode } from 'react'
import { afterEach, expect, test, vi } from 'vitest'

import { ROLE } from '@/lib/roles'
import { STATUS_QUERY_KEY } from '@/lib/status-query'
import { useAuthStore, type AuthUser } from '@/stores/auth-store'

import { useSidebarView } from '../use-sidebar-view'

vi.mock('@tanstack/react-router', () => ({
  useLocation: () => '/request-logs',
}))

afterEach(() => {
  useAuthStore.setState(useAuthStore.getInitialState(), true)
  window.localStorage.clear()
})

function sidebarFor(
  user: AuthUser,
  sidebarModulesAdmin = JSON.stringify({
    admin: { enabled: false, setting: false },
  })
) {
  useAuthStore.getState().auth.setUser(user)
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  // Legacy presentation flags must not override settings scope grants.
  client.setQueryData(STATUS_QUERY_KEY, {
    SidebarModulesAdmin: sidebarModulesAdmin,
  })
  function Wrapper(props: { children: ReactNode }) {
    return (
      <QueryClientProvider client={client}>
        {props.children}
      </QueryClientProvider>
    )
  }
  return renderHook(useSidebarView, { wrapper: Wrapper })
}

test.each([
  ['site.notice', '/system-settings/site/notice'],
  ['billing.model-pricing', '/system-settings/billing/model-pricing'],
  ['models.channel-affinity', '/system-settings/request-policies/routing'],
])(
  'admins granted %s see a settings link to their first allowed section',
  (scope, url) => {
    const { result } = sidebarFor({
      id: 1,
      username: 'admin',
      role: ROLE.ADMIN,
      sidebar_modules: JSON.stringify({ admin: { enabled: false } }),
      permissions: {
        admin_permissions: { [`system_settings.${scope}`]: { view: true } },
      },
    })
    const entries = result.current.navGroups.flatMap((group) => group.items)
    expect(entries.find((item) => item.title === 'System Settings')?.url).toBe(
      url
    )
    expect(entries.map((item) => item.title)).not.toContain('Task Plugins')
    expect(entries.map((item) => item.title)).not.toContain('Node Pool')

    act(() => {
      useAuthStore.getState().auth.setUser({
        id: 1,
        username: 'admin',
        role: ROLE.ADMIN,
        permissions: { admin_permissions: {} },
      })
    })
    expect(
      result.current.navGroups
        .flatMap((group) => group.items)
        .map((item) => item.title)
    ).not.toContain('System Settings')
  }
)

test.each([ROLE.USER, ROLE.ADMIN])(
  'role %s without settings grants has no settings entry',
  (role) => {
    const { result } = sidebarFor({ id: 1, username: 'alice', role })
    expect(
      result.current.navGroups
        .flatMap((group) => group.items)
        .map((item) => item.title)
    ).not.toContain('System Settings')
  }
)

test('root keeps its settings entry without an explicit permission matrix and sees organized admin groups', () => {
  const { result } = sidebarFor(
    {
      id: 1,
      username: 'root',
      role: ROLE.SUPER_ADMIN,
    },
    ''
  )
  expect(
    result.current.navGroups
      .flatMap((group) => group.items)
      .find((item) => item.title === 'System Settings')?.url
  ).toBe('/system-settings/site/system-info')
  expect(result.current.navGroups.map((group) => group.id)).toEqual([
    'chat',
    'general',
    'personal',
    'admin-operations',
    'admin-platform',
  ])
  expect(
    result.current.navGroups
      .filter((group) => group.adminOnly)
      .map((group) => ({
        id: group.id,
        items: group.items.map((item) => item.title),
      }))
  ).toEqual([
    {
      id: 'admin-operations',
      items: [
        'Channels',
        'Models',
        'Users',
        'Subscriptions',
        'Redemption Codes',
        'Authenticity Detection',
        'Price monitor',
        'Employee Management',
        'Business Overview',
      ],
    },
    {
      id: 'admin-platform',
      items: [
        'Plugins',
        'Request processing',
        'Node Pool',
        'Request Logs',
        'System Info',
        'System Settings',
      ],
    },
  ])
})

test('employees see a dedicated Employee Workspace group right after Personal', () => {
  const { result } = sidebarFor({
    id: 2,
    username: 'staff',
    role: ROLE.USER,
    is_employee: true,
  })
  expect(result.current.navGroups.map((group) => group.id)).toEqual([
    'chat',
    'general',
    'personal',
    'employee-workspace',
  ])
  expect(
    result.current.navGroups
      .find((group) => group.id === 'employee-workspace')
      ?.items.map((item) => item.title)
  ).toEqual(['My Customers', 'My Commission'])
  expect(
    result.current.navGroups
      .find((group) => group.id === 'personal')
      ?.items.map((item) => item.title)
  ).toEqual(['Wallet', 'Profile', 'Security & Access'])
})

test('admins with partial menu grants do not see empty admin groups', () => {
  const { result } = sidebarFor({
    id: 3,
    username: 'limited-admin',
    role: ROLE.ADMIN,
    permissions: {
      admin_permissions: {
        'admin_menu.channels': { view: true },
      },
    },
  })
  expect(
    result.current.navGroups
      .filter((group) => group.adminOnly)
      .map((group) => group.id)
  ).toEqual(['admin-operations'])
})

test('admins with only a platform menu grant see just that platform entry', () => {
  const { result } = sidebarFor({
    id: 4,
    username: 'platform-admin',
    role: ROLE.ADMIN,
    permissions: {
      admin_permissions: {
        'admin_menu.request_logs': { view: true },
      },
    },
  })
  const adminGroups = result.current.navGroups.filter(
    (group) => group.adminOnly
  )
  expect(
    adminGroups.map((group) => ({
      id: group.id,
      items: group.items.map((item) => item.title),
    }))
  ).toEqual([{ id: 'admin-platform', items: ['Request Logs'] }])
})
