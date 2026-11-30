import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useState, type ReactNode } from 'react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import { ExportFilterSelect } from './export-filter-select'
import { NewExportSheet } from './new-export-sheet'

const mocks = vi.hoisted(() => ({
  request: vi.fn(),
  create: vi.fn(),
  estimate: vi.fn(),
}))
vi.mock('../employee-api', () => ({ exportRequest: mocks.request }))
vi.mock('@/stores/auth-store', () => ({
  useAuthStore: (
    selector: (state: {
      auth: { user: { id: number; role: number } }
    }) => unknown
  ) => selector({ auth: { user: { id: 1, role: 10 } } }),
}))
vi.mock('../api', () => ({
  createExportJob: mocks.create,
  getExportEstimate: mocks.estimate,
  getExportTemplates: async () => [],
  createExportTemplate: vi.fn(),
  getExportColumns: async () => ({
    columns: [
      { key: 'quota', label: 'Quota', group: 'billing', admin_only: false },
    ],
    builtin_templates: [
      { id: 'default', name: 'Default', columns: ['quota'], is_default: true },
    ],
    max_columns: 100,
    max_range_sec: 2678400,
    quota_per_unit: 500000,
    summary_dimensions: ['date'],
    anomaly_kinds: [],
  }),
}))

const clients: QueryClient[] = []

function renderWithQuery(children: ReactNode) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  clients.push(client)
  return render(
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  )
}

function ChannelFilter(props: { initialValue?: string }) {
  const [value, setValue] = useState(props.initialValue ?? '')
  return (
    <ExportFilterSelect
      field='channel'
      label='Channel'
      value={value}
      onChange={setValue}
      showId
    />
  )
}

beforeEach(() => {
  mocks.request.mockReset().mockImplementation((_method, url: string) => {
    const params = new URL(url, 'http://localhost').searchParams
    if (params.get('field') !== 'channel') {
      return Promise.resolve({ items: [], next_cursor: '' })
    }
    const keyword = params.get('keyword')?.trim() ?? ''
    if (keyword === 'Far channel' || keyword === '530') {
      return Promise.resolve({
        items: [{ value: '530', label: 'Far channel' }],
        next_cursor: '',
      })
    }
    if (keyword === '#999') {
      return Promise.resolve({
        items: [{ value: '999', label: '999' }],
        next_cursor: '',
      })
    }
    return Promise.resolve({
      items: [{ value: '275', label: 'First channel' }],
      next_cursor: '',
    })
  })
  mocks.create.mockReset().mockResolvedValue('job')
  mocks.estimate.mockReset().mockResolvedValue({ rows: 2, capped: false })
})

afterEach(() => {
  cleanup()
  for (const client of clients) client.clear()
  clients.length = 0
})

it('resolves a selected channel outside the first page without requiring log dates', async () => {
  renderWithQuery(<ChannelFilter initialValue='530' />)
  await waitFor(() =>
    expect(screen.getByRole('combobox', { name: 'Channel' })).toHaveValue(
      'Far channel · #530'
    )
  )
})

it('accepts a historical ID returned by the server and lets it be cleared', async () => {
  const user = userEvent.setup()
  renderWithQuery(<ChannelFilter />)
  const input = screen.getByRole('combobox', { name: 'Channel' })
  await user.click(input)
  await user.type(input, '#999')
  await user.click(await screen.findByRole('option', { name: '999' }))
  expect(input).toHaveValue('999')
  await user.click(screen.getByRole('button', { name: 'Clear' }))
  expect(input).toHaveValue('')
})

it('searches by channel name and uses its numeric ID for estimation and export', async () => {
  const user = userEvent.setup()
  renderWithQuery(
    <NewExportSheet
      open
      onOpenChange={vi.fn()}
      prefill={{ start: new Date('2026-11-01'), end: new Date('2026-11-02') }}
    />
  )
  const input = await screen.findByRole('combobox', { name: 'Channel' })
  await user.click(input)
  await user.type(input, 'Far channel')
  await user.click(
    await screen.findByRole('option', { name: 'Far channel · #530' })
  )
  expect(input).toHaveValue('Far channel · #530')
  await waitFor(() =>
    expect(mocks.estimate).toHaveBeenLastCalledWith(
      expect.objectContaining({ channel: 530 })
    )
  )
  await user.click(screen.getByRole('button', { name: 'Start export' }))
  await waitFor(() =>
    expect(mocks.create).toHaveBeenCalledWith(
      expect.objectContaining({ channel: 530 })
    )
  )
})

it('searches all configured groups locally and accepts a historical name', async () => {
  mocks.request.mockImplementation(async (_method, url: string) => {
    const params = new URL(url, 'http://localhost').searchParams
    expect(params.has('start_timestamp')).toBe(false)
    return {
      items: [{ value: 'Quiet group', label: 'Quiet group' }],
      next_cursor: '',
    }
  })
  const user = userEvent.setup()
  const change = vi.fn()
  renderWithQuery(
    <ExportFilterSelect
      field='group'
      label='Group'
      value=''
      onChange={change}
    />
  )
  const input = screen.getByRole('combobox', { name: 'Group' })
  await user.type(input, 'Quiet')
  await user.click(await screen.findByRole('option', { name: 'Quiet group' }))
  expect(change).toHaveBeenLastCalledWith('Quiet group')
  await user.type(input, 'archived')
  expect(change).toHaveBeenLastCalledWith('archived')
  expect(mocks.request).toHaveBeenCalledTimes(1)
})

it('keeps the username returned for an exact numeric user ID', async () => {
  mocks.request.mockImplementation(async (_method, url: string) => ({
    items: url.includes('keyword=123')
      ? [{ value: 'alice', label: 'Alice' }]
      : [],
    next_cursor: '',
  }))
  const user = userEvent.setup()
  const change = vi.fn()
  renderWithQuery(
    <ExportFilterSelect
      field='username'
      label='User'
      value=''
      onChange={change}
    />
  )
  await user.type(screen.getByRole('combobox', { name: 'User' }), '123')
  await user.click(await screen.findByRole('option', { name: 'Alice' }))
  expect(change).toHaveBeenCalledWith('alice')
})

it('scopes token suggestions to the chosen user and clears the token when the user changes', async () => {
  mocks.request.mockImplementation(async (_method, url: string) => {
    const params = new URL(url, 'http://localhost').searchParams
    let values: string[] = []
    if (params.get('field') === 'username') values = ['alice', 'bob']
    if (
      params.get('field') === 'token_name' &&
      params.get('username') === 'alice'
    ) {
      values = ['alice key']
    }
    return {
      items: values.map((value) => ({ value, label: value })),
      next_cursor: '',
    }
  })
  const user = userEvent.setup()
  renderWithQuery(
    <NewExportSheet
      open
      onOpenChange={vi.fn()}
      prefill={{ start: new Date('2026-11-01'), end: new Date('2026-11-02') }}
    />
  )
  const owner = screen.getByRole('combobox', { name: 'User' })
  await user.click(owner)
  await user.click(await screen.findByRole('option', { name: 'alice' }))
  await user.click(screen.getByRole('combobox', { name: 'Token' }))
  await user.click(await screen.findByRole('option', { name: 'alice key' }))
  await waitFor(() =>
    expect(mocks.estimate).toHaveBeenLastCalledWith(
      expect.objectContaining({ username: 'alice', token_name: 'alice key' })
    )
  )
  await user.click(owner)
  await user.click(await screen.findByRole('option', { name: 'bob' }))
  expect(screen.getByRole('combobox', { name: 'Token' })).toHaveValue('')
  await user.click(screen.getByRole('button', { name: 'Start export' }))
  await waitFor(() =>
    expect(mocks.create).toHaveBeenCalledWith(
      expect.objectContaining({ username: 'bob', token_name: undefined })
    )
  )
})
