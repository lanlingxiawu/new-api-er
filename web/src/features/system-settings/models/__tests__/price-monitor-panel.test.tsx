import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, assert, expect, test, vi } from 'vitest'

import * as api from '../../api'
import { SettingsSaveConfirmationProvider } from '../../components/settings-save-confirmation'
import { PriceMonitorPanel } from '../price-monitor-panel'

afterEach(() => vi.restoreAllMocks())

test('shows prices and loss warnings without raw expression difference rows', async () => {
  vi.spyOn(api, 'getPriceMonitorStatus').mockResolvedValue({
    success: true,
    message: '',
    data: {
      config: {
        enabled: true,
        interval_minutes: 360,
        timeout_seconds: 10,
        include_official: true,
        include_models_dev: false,
        model_whitelist: '',
        custom_endpoints: {},
      },
      snapshot: {
        checked_at: 1,
        status: 'success',
        source_total: 1,
        source_ok: 1,
        source_err: 0,
        model_count: 1,
        item_count: 1,
        access_password: '',
        password_expire_at: 0,
      },
      running: false,
      last_attempt_at: 1,
      last_attempt_error: '',
      storage_scope: 'database',
      is_master: true,
      pricing_version: 1,
    },
  })
  vi.spyOn(api, 'getPriceMonitorChannelCosts').mockResolvedValue({
    success: true,
    message: '',
    data: { checked_at: 1, items: [] },
  })
  const source = {
    key: 'official',
    name: 'Official pricing',
    type: 'official' as const,
  }
  vi.spyOn(api, 'getPriceMonitorResults').mockResolvedValue({
    success: true,
    message: '',
    data: {
      checked_at: 1,
      total: 1,
      page: 1,
      page_size: 20,
      source_headers: [source],
      available_source_headers: [source],
      available_models: ['tiered-model'],
      applied_filters: { source_keys: [], comparison: 'all' },
      items: [
        {
          model: 'tiered-model',
          prices: {
            official: {
              mode: 'per_token',
              input: 2.1,
              output: 8.4,
              lanes: [{ key: 'cache_write_12h', price: 2.5 }],
              input_different: true,
              different: true,
              loss_kinds: ['configured'],
              comparison_status: 'different',
              differences: [
                { min: 0, max: 512000, variable: 'p', left: 2.1, right: 0.3 },
                { min: 512001, variable: 'img_cr', left: 4.2, right: 0.6 },
              ],
            },
          },
        },
      ],
    },
  })
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  const view = render(
    <QueryClientProvider client={client}>
      <SettingsSaveConfirmationProvider>
        <PriceMonitorPanel
          canEdit={false}
          canRepairPricing={false}
          canEditCostRatio={false}
        />
      </SettingsSaveConfirmationProvider>
    </QueryClientProvider>
  )
  const row = (
    await screen.findByRole('cell', { name: 'tiered-model' })
  ).closest('tr')
  assert(row)
  expect(within(row).getByText('$2.1')).toBeVisible()
  expect(within(row).getByText('$8.4')).toBeVisible()
  expect(within(row).getByText('Cache Creation (12h)')).toBeVisible()
  expect(within(row).getByText('$2.5')).toBeVisible()
  expect(within(row).getByText('Configured loss')).toBeVisible()
  expect(within(row).queryByText(/0–512000.*p:/)).not.toBeInTheDocument()
  expect(within(row).queryByText(/512001–∞.*img_cr:/)).not.toBeInTheDocument()
  view.unmount()
  client.clear()
})

test('saves the independent global channel cost monitoring switch', async () => {
  const user = userEvent.setup()
  vi.spyOn(api, 'getPriceMonitorStatus').mockResolvedValue({
    success: true,
    message: '',
    data: {
      config: {
        enabled: false,
        channel_cost_monitor_enabled: false,
        interval_minutes: 360,
        timeout_seconds: 10,
        include_official: true,
        include_models_dev: false,
        model_whitelist: '',
        custom_endpoints: {},
      },
      snapshot: {
        checked_at: 0,
        status: 'idle',
        source_total: 0,
        source_ok: 0,
        source_err: 0,
        model_count: 0,
        item_count: 0,
        access_password: '',
        password_expire_at: 0,
      },
      running: false,
      last_attempt_at: 0,
      last_attempt_error: '',
      storage_scope: 'database',
      is_master: true,
      pricing_version: 1,
    },
  })
  vi.spyOn(api, 'getPriceMonitorResults').mockResolvedValue({
    success: true,
    message: '',
    data: {
      checked_at: 0,
      total: 0,
      page: 1,
      page_size: 20,
      source_headers: [],
      available_source_headers: [],
      available_models: [],
      applied_filters: { source_keys: [], comparison: 'all' },
      items: [],
    },
  })
  vi.spyOn(api, 'getPriceMonitorChannelCosts').mockResolvedValue({
    success: true,
    message: '',
    data: { checked_at: 0, items: [] },
  })
  const updateMock = vi
    .spyOn(api, 'updatePriceMonitorSettings')
    .mockResolvedValue({ success: true, message: '' })
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  const invalidateSpy = vi.spyOn(client, 'invalidateQueries')
  const view = render(
    <QueryClientProvider client={client}>
      <SettingsSaveConfirmationProvider>
        <PriceMonitorPanel
          canEdit
          canRepairPricing={false}
          canEditCostRatio={false}
        />
      </SettingsSaveConfirmationProvider>
    </QueryClientProvider>
  )

  await user.click(
    await screen.findByRole('button', { name: 'Price monitor settings' })
  )
  const dialog = await screen.findByRole('dialog', {
    name: 'Price monitor settings',
  })
  const globalSwitch = within(dialog).getByRole('switch', {
    name: 'Enable channel cost monitoring',
  })
  expect(globalSwitch).not.toBeChecked()
  await user.click(globalSwitch)
  expect(globalSwitch).toBeChecked()
  await user.click(
    within(dialog).getByRole('button', { name: 'Save settings' })
  )
  await user.click(screen.getByRole('button', { name: 'Save Changes' }))

  await waitFor(() =>
    expect(updateMock).toHaveBeenCalledWith(
      expect.objectContaining({ channel_cost_monitor_enabled: true })
    )
  )
  await waitFor(() => {
    expect(invalidateSpy).toHaveBeenCalledWith({
      queryKey: ['price-monitor-status'],
    })
    expect(invalidateSpy).toHaveBeenCalledWith({
      queryKey: ['price-monitor-results'],
    })
    expect(invalidateSpy).toHaveBeenCalledWith({
      queryKey: ['price-monitor-channel-costs'],
    })
  })
  view.unmount()
  client.clear()
})

test('does not paint scenario_only tiers red, shows dynamic loss scenario tag and needs_review card', async () => {
  const user = userEvent.setup()
  vi.spyOn(api, 'getPriceMonitorStatus').mockResolvedValue({
    success: true,
    message: '',
    data: {
      config: {
        enabled: true,
        interval_minutes: 360,
        timeout_seconds: 10,
        include_official: true,
        include_models_dev: false,
        model_whitelist: '',
        custom_endpoints: {},
      },
      snapshot: {
        checked_at: 1,
        status: 'success',
        source_total: 2,
        source_ok: 2,
        source_err: 0,
        model_count: 1,
        item_count: 1,
        comparison_model_counts: {
          platform_official: 0,
          platform_models_dev: 0,
          platform_channel: 0,
          channel_official: 0,
          channel_models_dev: 0,
          above_platform: 0,
          loss_risk: 1,
          needs_review: 3,
        },
        access_password: '',
        password_expire_at: 0,
      },
      running: false,
      last_attempt_at: 1,
      last_attempt_error: '',
      storage_scope: 'local',
      is_master: true,
      pricing_version: 1,
    },
  })
  vi.spyOn(api, 'getPriceMonitorChannelCosts').mockResolvedValue({
    success: true,
    message: '',
    data: { checked_at: 1, items: [] },
  })
  const headers = [
    { key: 'platform', name: 'Platform', type: 'platform' as const },
    { key: 'ch-1', name: 'Channel A', type: 'channel' as const, channel_id: 1 },
  ]
  const resultsMock = vi
    .spyOn(api, 'getPriceMonitorResults')
    .mockResolvedValue({
      success: true,
      message: '',
      data: {
        checked_at: 1,
        total: 1,
        page: 1,
        page_size: 20,
        source_headers: headers,
        available_source_headers: headers,
        available_models: ['dyn-model'],
        applied_filters: { source_keys: [], comparison: 'all' },
        items: [
          {
            model: 'dyn-model',
            prices: {
              platform: {
                mode: 'tiered_expr',
                dynamic: true,
              },
              'ch-1': {
                mode: 'tiered_expr',
                mode_different: true,
                different: true,
                comparison_status: 'scenario_only',
                tiers: [
                  {
                    range: 'all',
                    input: 3,
                    output: 15,
                    lanes: [{ key: 'cache_read', price: 0.15 }],
                  },
                ],
                loss_kinds: ['measured'],
                loss_lines: [
                  { key: 'input', scenario: '×0.5', cost: 3, sell: 1.5 },
                ],
              },
            },
          },
        ],
      },
    })

  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  const view = render(
    <QueryClientProvider client={client}>
      <SettingsSaveConfirmationProvider>
        <PriceMonitorPanel
          canEdit={false}
          canRepairPricing={false}
          canEditCostRatio={false}
        />
      </SettingsSaveConfirmationProvider>
    </QueryClientProvider>
  )

  const row = (await screen.findByRole('cell', { name: 'dyn-model' })).closest(
    'tr'
  )
  assert(row)
  // The fixed tier card must NOT be highlighted red when comparison_status is scenario_only.
  const tierCard = within(row).getByText('$3').closest('div.rounded')
  expect(tierCard).not.toHaveClass('bg-destructive/10')
  expect(within(row).getByText('$3').closest('.bg-destructive\\/10')).toBeNull()
  expect(within(row).getByText('Scenario comparison required')).toBeVisible()
  expect(within(row).getByText('Measured loss')).toBeVisible()
  expect(
    within(row).queryByText('Upstream cost / our lowest price')
  ).not.toBeInTheDocument()
  expect(within(row).queryByText('Input (×0.5)')).not.toBeInTheDocument()

  // Clicking the needs_review summary card switches the comparison filter.
  const reviewCard = screen.getByRole('button', {
    name: /Scenario comparison required.*3/,
  })
  await user.click(reviewCard)
  await waitFor(() =>
    expect(resultsMock).toHaveBeenCalledWith(
      expect.objectContaining({ comparison: 'needs_review' })
    )
  )

  view.unmount()
  client.clear()
})

test('renders summary metrics as an inline strip and keeps partial-comparison explanation in the badge title', async () => {
  vi.spyOn(api, 'getPriceMonitorStatus').mockResolvedValue({
    success: true,
    message: '',
    data: {
      config: {
        enabled: true,
        interval_minutes: 360,
        timeout_seconds: 10,
        include_official: true,
        include_models_dev: false,
        model_whitelist: '',
        custom_endpoints: {},
      },
      snapshot: {
        checked_at: 1,
        status: 'success',
        source_total: 2,
        source_ok: 2,
        source_err: 0,
        model_count: 1,
        item_count: 1,
        comparison_model_counts: {
          platform_official: 4,
          platform_models_dev: 0,
          platform_channel: 5,
          channel_official: 6,
          channel_models_dev: 0,
          above_platform: 7,
          loss_risk: 8,
          needs_review: 9,
          cost_ratio_mismatch: 2,
        },
        access_password: '',
        password_expire_at: 0,
      },
      running: false,
      last_attempt_at: 1,
      last_attempt_error: '',
      storage_scope: 'local',
      is_master: true,
      pricing_version: 1,
    },
  })
  vi.spyOn(api, 'getPriceMonitorChannelCosts').mockResolvedValue({
    success: true,
    message: '',
    data: {
      checked_at: 1,
      items: [
        {
          channel_id: 1,
          source_key: 'c(1)',
          channel_name: 'Channel A',
          cost_ratio: 2,
          cost_ratio_configured: true,
          upstream_ratio: 1,
          status: 'cost_high',
        },
      ],
    },
  })
  const headers = [
    { key: 'platform', name: 'Platform', type: 'platform' as const },
    { key: 'ch-1', name: 'Channel A', type: 'channel' as const, channel_id: 1 },
  ]
  vi.spyOn(api, 'getPriceMonitorResults').mockResolvedValue({
    success: true,
    message: '',
    data: {
      checked_at: 1,
      total: 1,
      page: 1,
      page_size: 20,
      source_headers: headers,
      available_source_headers: headers,
      available_models: ['partial-model'],
      applied_filters: { source_keys: [], comparison: 'all' },
      items: [
        {
          model: 'partial-model',
          prices: {
            platform: { mode: 'per_token', input: 1, output: 2 },
            'ch-1': {
              mode: 'per_token',
              input: 1,
              output: 2,
              comparison_status: 'partial',
              comparison_reason: 'normalization_semantics_unknown',
              loss_kinds: ['measured'],
              loss_lines: [{ key: 'input', cost: 2, sell: 1 }],
            },
          },
        },
      ],
    },
  })

  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  const view = render(
    <QueryClientProvider client={client}>
      <SettingsSaveConfirmationProvider>
        <PriceMonitorPanel
          canEdit={false}
          canRepairPricing={false}
          canEditCostRatio={false}
        />
      </SettingsSaveConfirmationProvider>
    </QueryClientProvider>
  )

  await screen.findByRole('cell', { name: 'partial-model' })
  const summary = document.querySelector("[data-slot='price-monitor-summary']")
  assert(summary)
  expect(summary).toHaveClass('flex', 'flex-wrap')
  expect(summary).not.toHaveClass('grid')
  expect(screen.getByText('Models at a loss')).toBeVisible()
  expect(screen.getByText('Channels with a cost ratio mismatch')).toBeVisible()
  expect(screen.getByText('Pricing sources')).toBeVisible()

  const row = screen.getByRole('cell', { name: 'partial-model' }).closest('tr')
  assert(row)
  const partialBadge = within(row).getByText('Partially compared')
  expect(partialBadge).toBeVisible()
  expect(partialBadge).toHaveAttribute(
    'title',
    'Token normalization differs or is unknown; compare cache and media scenarios'
  )
  expect(within(row).getByText('Measured loss')).toBeVisible()
  expect(
    within(row).queryByText('Upstream cost / our lowest price')
  ).not.toBeInTheDocument()
  expect(
    within(row).queryByText('Upstream group ratio unknown; list price used')
  ).not.toBeInTheDocument()

  view.unmount()
  client.clear()
})
