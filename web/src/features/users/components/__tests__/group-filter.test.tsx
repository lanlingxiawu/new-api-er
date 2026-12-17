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
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  RouterProvider,
} from '@tanstack/react-router'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import i18next from 'i18next'
import { afterEach, beforeEach, expect, it, onTestFinished, vi } from 'vitest'

import { TooltipProvider } from '@/components/ui/tooltip'
import { api } from '@/lib/api'
import { Route as UsersRoute } from '@/routes/_authenticated/users/index'
import { useAuthStore } from '@/stores/auth-store'

import { UsersProvider } from '../users-provider'
import { UsersTable } from '../users-table'

const clients: QueryClient[] = []
const premiumSearchUrl =
  '/api/user/search?keyword=&group=premium&p=1&page_size=20'

beforeEach(() => {
  vi.spyOn(window, 'scrollTo').mockImplementation(() => {})
  localStorage.clear()
  useAuthStore.getState().auth.setUser({ id: 1, username: 'admin', role: 100 })
})

afterEach(() => {
  clients.splice(0).forEach((client) => client.clear())
  localStorage.clear()
  useAuthStore.getState().auth.reset()
})

async function renderUsers(initialEntry = '/users/', total = 1) {
  const get = vi.spyOn(api, 'get').mockImplementation(async (url) => {
    if (url === '/api/group/') {
      return { data: { success: true, data: ['default', 'image', 'premium'] } }
    }
    return {
      data: {
        success: true,
        data: {
          items: [
            {
              id: 2,
              username: 'premium-user',
              display_name: '',
              role: 1,
              status: 1,
              quota: 0,
              used_quota: 0,
              request_count: 0,
              group: 'premium',
            },
          ],
          total,
        },
      },
    }
  })
  const root = createRootRoute()
  const auth = createRoute({ getParentRoute: () => root, id: '_authenticated' })
  const users = createRoute({
    getParentRoute: () => auth,
    path: 'users/',
    validateSearch: UsersRoute.options.validateSearch,
    component: () => (
      <TooltipProvider>
        <UsersProvider>
          <UsersTable />
        </UsersProvider>
      </TooltipProvider>
    ),
  })
  const router = createRouter({
    routeTree: root.addChildren([auth.addChildren([users])]),
    history: createMemoryHistory({ initialEntries: [initialEntry] }),
  })
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  clients.push(client)
  await router.load()
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
  await screen.findByText('premium-user')
  return { get, router }
}

// The User Group column header is a sort menu with the same name; the
// filter chip is the one that opens a dialog.
function getGroupFilterTrigger() {
  const trigger = screen
    .getAllByRole('button', { name: /^User Group/ })
    .find((button) => button.getAttribute('aria-haspopup') === 'dialog')
  expect(trigger).toBeDefined()
  return trigger as HTMLElement
}

it('searches only the selected user group and lists all users again after the filter is cleared', async () => {
  const user = userEvent.setup()
  const { get, router } = await renderUsers()
  expect(get).toHaveBeenCalledWith('/api/user/', {
    params: { p: 1, page_size: 20 },
  })

  await user.click(getGroupFilterTrigger())
  await user.click(await screen.findByRole('option', { name: /^premium/ }))

  await waitFor(() => expect(get).toHaveBeenLastCalledWith(premiumSearchUrl))
  expect(router.state.location.search).toMatchObject({ group: ['premium'] })
  expect(getGroupFilterTrigger()).toHaveTextContent('premium')

  await user.click(screen.getByRole('option', { name: 'Clear filters' }))

  await waitFor(() =>
    expect(get).toHaveBeenLastCalledWith('/api/user/', {
      params: { p: 1, page_size: 20 },
    })
  )
  expect(router.state.location.search).not.toHaveProperty('group')
})

it('shows and searches a user group named like a translated unit key verbatim', async () => {
  i18next.addResourceBundle('en', 'translation', { image: '张' }, true, true)
  onTestFinished(() => {
    i18next.removeResourceBundle('en', 'translation')
    i18next.addResourceBundle('en', 'translation', {})
  })
  const user = userEvent.setup()
  const { get } = await renderUsers()

  await user.click(getGroupFilterTrigger())
  const option = await screen.findByRole('option', { name: /^image/ })
  expect(within(option).getByTitle('image')).toHaveTextContent('image')
  await user.click(option)

  await waitFor(() =>
    expect(get).toHaveBeenLastCalledWith(
      '/api/user/search?keyword=&group=image&p=1&page_size=20'
    )
  )
  expect(getGroupFilterTrigger()).toHaveTextContent('image')
  expect(screen.queryByText('张')).not.toBeInTheDocument()
})

it('restores the user group filter from the page URL on load', async () => {
  const { get } = await renderUsers('/users/?group=%5B%22premium%22%5D')

  expect(get).toHaveBeenCalledWith(premiumSearchUrl)
  expect(get).not.toHaveBeenCalledWith('/api/user/', expect.anything())
  expect(getGroupFilterTrigger()).toHaveTextContent('premium')
})

it('filters exclusive ratios on the server and clears the filter', async () => {
  const user = userEvent.setup()
  const { get, router } = await renderUsers()
  await user.click(screen.getByRole('button', { name: /^Exclusive Ratio/ }))
  expect(screen.queryByRole('option', { name: 'Configured' })).toBeNull()
  expect(screen.queryByRole('option', { name: 'Not configured' })).toBeNull()
  await user.click(await screen.findByRole('option', { name: 'default' }))
  await waitFor(() =>
    expect(get).toHaveBeenLastCalledWith(
      '/api/user/search?keyword=&group=&exclusive_ratio_group=default&p=1&page_size=20'
    )
  )
  expect(router.state.location.search).toMatchObject({
    exclusive_ratio_group: ['default'],
  })
  await user.click(screen.getByRole('option', { name: 'premium' }))
  await waitFor(() =>
    expect(get).toHaveBeenLastCalledWith(
      '/api/user/search?keyword=&group=&exclusive_ratio_group=premium&p=1&page_size=20'
    )
  )
  await user.click(screen.getByRole('option', { name: 'Clear filters' }))
  await waitFor(() =>
    expect(get).toHaveBeenLastCalledWith('/api/user/', {
      params: { p: 1, page_size: 20 },
    })
  )
  expect(router.state.location.search).not.toHaveProperty(
    'exclusive_ratio_group'
  )
})

it('restores exclusive ratio and account group filters together', async () => {
  const { get } = await renderUsers(
    '/users/?group=%5B%22premium%22%5D&exclusive_ratio_group=%5B%22default%22%5D'
  )
  expect(get).toHaveBeenCalledWith(
    '/api/user/search?keyword=&group=premium&exclusive_ratio_group=default&p=1&page_size=20'
  )
  expect(
    screen.getByRole('button', { name: /^Exclusive Ratio/ })
  ).toHaveTextContent('default')
})

it('returns to the first page when an exclusive ratio filter changes', async () => {
  const user = userEvent.setup()
  const { get, router } = await renderUsers('/users/?page=3', 200)
  expect(get).toHaveBeenCalledWith('/api/user/', {
    params: { p: 3, page_size: 20 },
  })
  await user.click(screen.getByRole('button', { name: /^Exclusive Ratio/ }))
  await user.click(await screen.findByRole('option', { name: 'default' }))
  await waitFor(() =>
    expect(get).toHaveBeenLastCalledWith(
      '/api/user/search?keyword=&group=&exclusive_ratio_group=default&p=1&page_size=20'
    )
  )
  expect(router.state.location.search.page ?? 1).toBe(1)
})

it('does not retain a hidden boolean filter from an old URL', async () => {
  const { get } = await renderUsers(
    '/users/?has_exclusive_ratio=%5B%22true%22%5D'
  )
  expect(get).toHaveBeenCalledWith('/api/user/', {
    params: { p: 1, page_size: 20 },
  })
  expect(
    get.mock.calls.some(([url]) => String(url).includes('has_exclusive_ratio'))
  ).toBe(false)
})

it('keeps a removed group visible and clearable and encodes its name', async () => {
  const user = userEvent.setup()
  const name = 'old / 专属&vip'
  const { get } = await renderUsers(
    `/users/?exclusive_ratio_group=${encodeURIComponent(JSON.stringify([name]))}`
  )
  const request = get.mock.calls.find(([url]) =>
    String(url).includes('/api/user/search?')
  )
  expect(request).toBeDefined()
  expect(
    new URL(String(request?.[0]), 'http://localhost').searchParams.get(
      'exclusive_ratio_group'
    )
  ).toBe(name)
  const trigger = screen.getByRole('button', { name: /^Exclusive Ratio/ })
  expect(trigger).toHaveTextContent(name)
  await user.click(trigger)
  await user.click(screen.getByRole('option', { name: 'Clear filters' }))
  await waitFor(() =>
    expect(get).toHaveBeenLastCalledWith('/api/user/', {
      params: { p: 1, page_size: 20 },
    })
  )
})
