import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import { channelsQueryKeys } from '../../lib'
import type { Channel, ChannelCostMonitor } from '../../types'
import { ChannelCostMonitorSection } from '../drawers/channel-cost-monitor-section'

const { getChannelCostMonitorMock, updateChannelCostMonitorMock } = vi.hoisted(
  () => ({
    getChannelCostMonitorMock: vi.fn(),
    updateChannelCostMonitorMock: vi.fn(),
  })
)

vi.mock('../../api', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../../api')>()
  return {
    ...actual,
    getChannelCostMonitor: getChannelCostMonitorMock,
    updateChannelCostMonitor: updateChannelCostMonitorMock,
  }
})

beforeEach(() => {
  getChannelCostMonitorMock.mockReset()
  getChannelCostMonitorMock.mockResolvedValue({ global_enabled: true })
  updateChannelCostMonitorMock.mockReset()
  updateChannelCostMonitorMock.mockResolvedValue({})
})

function renderSection(
  monitor: Partial<ChannelCostMonitor> = {},
  channelOverrides: Partial<Channel> = {}
) {
  const channel = {
    id: 1,
    type: 1,
    account_balance_configured: true,
    cost_monitor: {
      channel_id: 1,
      enabled: true,
      platform: 'newapi',
      state: 'ok',
      ...monitor,
    },
    ...channelOverrides,
  } as Channel
  const queryClient = new QueryClient()
  const view = render(
    <QueryClientProvider client={queryClient}>
      <ChannelCostMonitorSection
        channel={channel}
        disabled={false}
        status='configured'
      />
    </QueryClientProvider>
  )
  return { ...view, queryClient }
}

describe('ChannelCostMonitorSection', () => {
  it('renders monitoring starting points as inline radio cards instead of a clipped popup', () => {
    const { container } = renderSection()

    expect(
      screen.getByRole('radio', { name: /Keep current cost/ })
    ).toBeChecked()
    expect(
      screen.getByRole('radio', { name: /Set cost from upstream/ })
    ).toBeInTheDocument()
    expect(container.querySelector('[data-slot="radio-group"]')).not.toBeNull()
  })

  it('groups runtime details and ratio confirmation in a named status region', () => {
    renderSection({
      state: 'tripped',
      last_ratio: 1.2,
      baseline_ratio: 1,
      last_checked_at: 1_734_105_600,
      last_error: 'ratio_increased',
    })

    const status = screen.getByRole('region', { name: 'Status' })
    expect(
      within(status).getByText('Channel disabled by cost monitoring')
    ).toBeInTheDocument()
    expect(within(status).getByText('Upstream ratio: 1.2')).toBeInTheDocument()
    expect(within(status).getByText('Baseline ratio: 1')).toBeInTheDocument()
    expect(within(status).getByText(/Last checked:/)).toBeInTheDocument()
    expect(
      within(status).getByText(
        'The upstream ratio increased beyond the threshold.'
      )
    ).toBeInTheDocument()
    expect(
      within(status).getByRole('button', {
        name: 'Confirm new ratio and enable',
      })
    ).toBeInTheDocument()
    expect(
      within(status).queryByRole('button', { name: 'Save monitoring settings' })
    ).not.toBeInTheDocument()
    expect(
      screen.getByRole('button', { name: 'Save monitoring settings' })
    ).toBeInTheDocument()
  })

  it('places the restore action with the manually locked status', () => {
    renderSection({ state: 'locked', cost_locked: true })

    const status = screen.getByRole('region', { name: 'Status' })
    expect(within(status).getByText('Cost locked manually')).toBeInTheDocument()
    expect(
      within(status).getByRole('button', {
        name: 'Restore automatic following',
      })
    ).toBeInTheDocument()
  })

  it('shows credential guidance when monitoring is enabled without NewAPI credentials', async () => {
    const user = userEvent.setup()
    renderSection(
      { enabled: false, state: 'pending' },
      { account_balance_configured: false }
    )

    await user.click(screen.getByRole('switch', { name: 'Enable monitoring' }))

    expect(screen.getByRole('alert')).toHaveTextContent(
      'Configure the upstream access token and user ID in Account Balance.'
    )
  })

  it('does not repeat credential guidance inside and outside the saved status', () => {
    renderSection(
      { state: 'not_configured', last_error: 'credential_missing' },
      { account_balance_configured: false }
    )

    expect(
      screen.getAllByText(
        'Configure the upstream access token and user ID in Account Balance.'
      )
    ).toHaveLength(1)
    expect(
      within(screen.getByRole('region', { name: 'Status' })).getByText(
        'Configure the upstream access token and user ID in Account Balance.'
      )
    ).toBeInTheDocument()
  })

  it('explains the global pause without disabling channel configuration', async () => {
    getChannelCostMonitorMock.mockResolvedValue({ global_enabled: false })
    renderSection()

    expect(
      await screen.findByText(
        'Global monitoring is paused. Channel settings are preserved, and no upstream checks will run. Resume it in Price monitor settings.'
      )
    ).toBeVisible()
    expect(
      screen.getByRole('switch', { name: 'Enable monitoring' })
    ).toBeEnabled()
    expect(
      screen.getByRole('button', { name: 'Save monitoring settings' })
    ).toBeEnabled()
  })

  it('refreshes channel queries after saving while globally paused', async () => {
    const user = userEvent.setup()
    getChannelCostMonitorMock.mockResolvedValue({ global_enabled: false })
    const { queryClient } = renderSection()
    const invalidateSpy = vi.spyOn(queryClient, 'invalidateQueries')

    await user.click(
      screen.getByRole('button', { name: 'Save monitoring settings' })
    )

    await waitFor(() =>
      expect(updateChannelCostMonitorMock).toHaveBeenCalledWith(
        1,
        expect.objectContaining({ enabled: true })
      )
    )
    await waitFor(() => {
      expect(invalidateSpy).toHaveBeenCalledWith({
        queryKey: channelsQueryKeys.detail(1),
      })
      expect(invalidateSpy).toHaveBeenCalledWith({
        queryKey: channelsQueryKeys.lists(),
      })
      expect(invalidateSpy).toHaveBeenCalledWith({
        queryKey: ['channel-cost-monitor', 1],
      })
    })
  })
})
