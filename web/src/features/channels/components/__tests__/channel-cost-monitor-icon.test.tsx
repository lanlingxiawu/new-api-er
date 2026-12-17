import { render } from '@testing-library/react'
import { expect, test } from 'vitest'

import type { ChannelCostMonitor } from '../../types'
import { ChannelCostMonitorIcon } from '../channel-cost-monitor-icon'

test.each([
  ['ok', 'text-success'],
  ['updated', 'text-success'],
  ['confirm', 'text-warning'],
  ['not_configured', 'text-warning'],
] as const)('uses the semantic theme color for %s', (state, color) => {
  const { container } = render(
    <ChannelCostMonitorIcon
      monitor={
        {
          channel_id: 1,
          enabled: true,
          platform: 'newapi',
          state,
        } as ChannelCostMonitor
      }
    />
  )

  const icon = container.querySelector('svg')
  expect(icon).toHaveClass(color)
  expect(icon?.getAttribute('class') ?? '').not.toMatch(
    /text-(?:emerald|amber)-/
  )
})
