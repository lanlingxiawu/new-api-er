import { QueryClientProvider } from '@tanstack/react-query'
import {
  cleanup,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { toast } from 'sonner'
import { afterEach, expect, it, vi } from 'vitest'

import { createAppQueryClient } from '@/lib/query-client'

import type { EmployeeExportTemplate } from '../employee-api'
import { EmployeeTemplateManager } from './employee-template-manager'

const request = vi.hoisted(() => vi.fn())
vi.mock('@/lib/api', () => ({ api: { request } }))

afterEach(() => {
  cleanup()
  request.mockReset()
  vi.restoreAllMocks()
})

it('saves a detail CSV quota template from the shared manager', async () => {
  const client = createAppQueryClient()
  const user = userEvent.setup()
  request.mockImplementation(async ({ method, url }) => {
    if (method === 'get' && url.includes('/templates?')) {
      return {
        data: {
          success: true,
          data: { builtin: [], items: [], next_cursor: 0 },
        },
      }
    }
    if (method === 'get' && url.includes('/columns')) {
      return {
        data: {
          success: true,
          data: {
            columns: [
              {
                key: 'username',
                label: 'Username',
                group: 'basic',
                audience: 'customer',
              },
              {
                key: 'channel_name',
                label: 'Channel Name',
                group: 'admin',
                audience: 'internal',
              },
            ],
            default_columns: ['username'],
            max_columns: 150,
          },
        },
      }
    }
    return { data: { success: true, data: {} } }
  })
  render(
    <QueryClientProvider client={client}>
      <EmployeeTemplateManager initialSource='quota' />
    </QueryClientProvider>
  )
  await user.click(
    screen.getByRole('button', { name: 'Employee export templates' })
  )
  await user.click(await screen.findByRole('button', { name: 'Add' }))
  expect(screen.getByRole('combobox', { name: 'Output' })).toHaveValue(
    'One row per log'
  )
  expect(screen.queryByText('Group by')).not.toBeInTheDocument()
  await user.type(
    screen.getByRole('textbox', { name: 'Template name' }),
    'Hourly quota'
  )
  await user.click(screen.getByRole('button', { name: 'Save' }))
  await waitFor(() => {
    const saved = request.mock.calls.find(
      ([config]) => config.method === 'post'
    )?.[0]
    expect(saved).toMatchObject({
      url: '/api/admin/employee-export/templates',
      data: {
        name: 'Hourly quota',
        data_source: 'quota',
        format: 'csv_gz',
        mode: 'detail',
        summary_dims: [],
        columns: ['username'],
      },
    })
  })
  expect(
    request.mock.calls.some(([config]) =>
      config.url.includes('/columns?data_source=quota')
    )
  ).toBe(true)
  client.clear()
})

it('saves a quota detail and summary template with selected dimensions', async () => {
  const client = createAppQueryClient()
  const user = userEvent.setup()
  request.mockImplementation(async ({ method, url }) => {
    if (method === 'get' && url.includes('/templates?')) {
      return {
        data: {
          success: true,
          data: { builtin: [], items: [], next_cursor: 0 },
        },
      }
    }
    if (method === 'get' && url.includes('/columns')) {
      return {
        data: {
          success: true,
          data: {
            columns: [
              {
                key: 'username',
                label: 'Username',
                group: 'basic',
                audience: 'customer',
              },
              {
                key: 'hour',
                label: 'Hour',
                group: 'basic',
                audience: 'internal',
              },
              {
                key: 'model_name',
                label: 'Model',
                group: 'basic',
                audience: 'internal',
              },
            ],
            default_columns: ['username', 'hour', 'model_name'],
            max_columns: 150,
            summary_dimensions: [
              'date',
              'token_name',
              'channel_name',
              'model_name',
            ],
          },
        },
      }
    }
    return { data: { success: true, data: {} } }
  })
  render(
    <QueryClientProvider client={client}>
      <EmployeeTemplateManager initialSource='quota' />
    </QueryClientProvider>
  )
  await user.click(
    screen.getByRole('button', { name: 'Employee export templates' })
  )
  await user.click(await screen.findByRole('button', { name: 'Add' }))
  await user.click(screen.getByRole('combobox', { name: 'Output' }))
  await user.click(
    await screen.findByRole('option', { name: 'Detail + summary' })
  )
  expect(screen.getByRole('button', { name: 'Save' })).toBeDisabled()
  const dimensions = within(
    screen.getByText('Group by').closest('section') as HTMLElement
  )
  await user.click(dimensions.getByRole('checkbox', { name: 'Date' }))
  await user.click(dimensions.getByRole('checkbox', { name: 'Model' }))
  await user.type(
    screen.getByRole('textbox', { name: 'Template name' }),
    'Quota summary'
  )
  await user.click(screen.getByRole('button', { name: 'Save' }))
  await waitFor(() => {
    const saved = request.mock.calls.find(
      ([config]) => config.method === 'post'
    )?.[0]
    expect(saved).toMatchObject({
      data: {
        name: 'Quota summary',
        data_source: 'quota',
        format: 'csv_gz',
        mode: 'both',
        summary_dims: ['date', 'model_name'],
      },
    })
  })
  client.clear()
})

it('limits quota summary dimensions to the fields granted by the template', async () => {
  const client = createAppQueryClient()
  const user = userEvent.setup()
  request.mockImplementation(async ({ method, url }) => {
    if (method === 'get' && url.includes('/templates?')) {
      return {
        data: {
          success: true,
          data: { builtin: [], items: [], next_cursor: 0 },
        },
      }
    }
    if (method === 'get' && url.includes('/columns')) {
      return {
        data: {
          success: true,
          data: {
            columns: [
              {
                key: 'username',
                label: 'Username',
                group: 'basic',
                audience: 'customer',
              },
              {
                key: 'channel_id',
                label: 'Channel ID',
                group: 'admin',
                audience: 'internal',
              },
              {
                key: 'channel_name',
                label: 'Channel Name',
                group: 'admin',
                audience: 'internal',
              },
              {
                key: 'quota',
                label: 'Quota',
                group: 'billing',
                audience: 'internal',
              },
            ],
            default_columns: ['username', 'channel_id', 'quota'],
            max_columns: 150,
            summary_dimensions: [
              'date',
              'token_name',
              'channel_name',
              'model_name',
            ],
          },
        },
      }
    }
    return { data: { success: true, data: {} } }
  })
  render(
    <QueryClientProvider client={client}>
      <EmployeeTemplateManager initialSource='quota' />
    </QueryClientProvider>
  )
  await user.click(
    screen.getByRole('button', { name: 'Employee export templates' })
  )
  await user.click(await screen.findByRole('button', { name: 'Add' }))
  await user.click(screen.getByRole('combobox', { name: 'Output' }))
  await user.click(
    await screen.findByRole('option', { name: 'Aggregated summary' })
  )
  const dimensions = within(
    screen.getByText('Group by').closest('section') as HTMLElement
  )
  expect(dimensions.getByRole('checkbox', { name: 'Channel' })).toBeEnabled()
  expect(dimensions.getByRole('checkbox', { name: 'Date' })).toBeDisabled()
  expect(dimensions.getByRole('checkbox', { name: 'Token' })).toBeDisabled()
  expect(dimensions.getByRole('checkbox', { name: 'Model' })).toBeDisabled()
  await user.click(dimensions.getByRole('checkbox', { name: 'Channel' }))
  await user.type(
    screen.getByRole('textbox', { name: 'Template name' }),
    'Channel ID only'
  )
  await user.click(screen.getByRole('button', { name: 'Save' }))
  await waitFor(() => {
    const saved = request.mock.calls.find(
      ([config]) => config.method === 'post'
    )?.[0]
    expect(saved).toMatchObject({
      data: {
        mode: 'summary',
        summary_dims: ['channel_name'],
        columns: ['username', 'channel_id', 'quota'],
      },
    })
    expect(saved.data.columns).not.toContain('channel_name')
  })
  client.clear()
})

it.each(['save', 'delete'] as const)(
  'shows a rejected template %s and keeps the dialog available for retry',
  async (action) => {
    const client = createAppQueryClient()
    const user = userEvent.setup()
    const notify = vi.spyOn(toast, 'error').mockReturnValue('template-error')
    const success = vi
      .spyOn(toast, 'success')
      .mockReturnValue('template-success')
    const template: EmployeeExportTemplate = {
      id: 12,
      key: '12',
      builtin: false,
      name: 'Customer daily summary',
      enabled: true,
      data_source: 'usage',
      version: 1,
      columns: ['model_name', 'quota'],
      format: 'csv_gz',
      mode: 'both',
      summary_dims: ['date', 'model_name', 'token_name', 'group'],
      options: { csv_bom: true, header: true, timezone: 'Asia/Shanghai' },
      allowed_filters: ['model_name'],
    }
    const message =
      action === 'save'
        ? 'The template has changed. Reopen it before saving.'
        : 'Access denied. Please check your template permissions.'
    let rejected = true
    request.mockImplementation(async ({ method, url }) => {
      if (method === 'get' && url.includes('/templates?')) {
        return {
          data: {
            success: true,
            data: { builtin: [], items: [template], next_cursor: 0 },
          },
        }
      }
      if (method === 'get' && url.endsWith('/columns')) {
        return {
          data: {
            success: true,
            data: {
              columns: [
                {
                  key: 'model_name',
                  label: 'Model',
                  group: 'Basic',
                  audience: 'customer',
                },
                {
                  key: 'quota',
                  label: 'Quota',
                  group: 'Basic',
                  audience: 'customer',
                },
              ],
              default_columns: ['model_name', 'quota'],
              max_columns: 150,
            },
          },
        }
      }
      return {
        data: {
          success: !rejected,
          message: rejected ? message : '',
          data: template,
        },
      }
    })
    render(
      <QueryClientProvider client={client}>
        <EmployeeTemplateManager />
      </QueryClientProvider>
    )
    await user.click(
      screen.getByRole('button', { name: 'Employee export templates' })
    )
    await user.click(
      await screen.findByRole('button', {
        name: action === 'save' ? 'Edit' : 'Delete',
      })
    )
    const title = action === 'save' ? 'Edit export template' : 'Delete template'
    const button = action === 'save' ? 'Save' : 'Delete'
    if (action === 'save') {
      const name = screen.getByRole('textbox', { name: 'Template name' })
      await user.clear(name)
      await user.type(name, 'Revised customer summary')
    }
    await user.click(screen.getByRole('button', { name: button }))
    await waitFor(() => expect(notify).toHaveBeenCalledWith(message))
    expect(notify).toHaveBeenCalledTimes(1)
    expect(success).not.toHaveBeenCalled()
    expect(screen.getByRole('dialog', { name: title })).toBeVisible()
    if (action === 'save') {
      expect(
        screen.getByRole('textbox', { name: 'Template name' })
      ).toHaveValue('Revised customer summary')
    }
    const method = action === 'save' ? 'put' : 'delete'
    const attempted = request.mock.calls.find(
      ([config]) => config.method === method
    )?.[0]
    rejected = false
    await user.click(screen.getByRole('button', { name: button }))
    await waitFor(() =>
      expect(
        screen.queryByRole('dialog', { name: title })
      ).not.toBeInTheDocument()
    )
    expect(
      request.mock.calls
        .filter(([config]) => config.method === method)
        .map(([config]) => config)
    ).toEqual([attempted, attempted])
    expect(notify).toHaveBeenCalledTimes(1)
    client.clear()
  }
)
