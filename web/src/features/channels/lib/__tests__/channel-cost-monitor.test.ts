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
import { describe, expect, test } from 'vitest'

import type { Channel, ChannelCostMonitor } from '../../types'
import {
  applyChannelCostUpdate,
  channelCostMonitorPeak,
  channelCostMonitorStateLabelKey,
} from '../channel-cost-monitor'

describe('channel cost update payload', () => {
  test('omits an unchanged cost and its revision', () => {
    const payload: Partial<Channel> = { cost_ratio: 0.5 }
    applyChannelCostUpdate(payload, 0.5, {
      cost_ratio: 0.5,
      cost_revision: 7,
    } as Channel)
    expect(payload.cost_ratio).toBeUndefined()
    expect(payload.cost_revision).toBeUndefined()
  })

  test('sends the loaded revision only when the cost changes', () => {
    const payload: Partial<Channel> = {}
    applyChannelCostUpdate(payload, 0.8, {
      cost_ratio: 0.5,
      cost_revision: 7,
    } as Channel)
    expect(payload.cost_ratio).toBe(0.8)
    expect(payload.cost_revision).toBe(7)
  })

  test('preserves an explicit zero cost', () => {
    const payload: Partial<Channel> = {}
    applyChannelCostUpdate(payload, 0, {
      cost_ratio: 0.5,
      cost_revision: 3,
    } as Channel)
    expect(payload.cost_ratio).toBe(0)
    expect(payload.cost_revision).toBe(3)
  })
})

describe('channel cost monitor presentation', () => {
  test('maps monitoring states to user-facing labels', () => {
    expect(channelCostMonitorStateLabelKey('tripped')).toBe(
      'Channel disabled by cost monitoring'
    )
    expect(channelCostMonitorStateLabelKey('unknown')).toBe(
      'Monitoring is waiting for the first check'
    )
  })

  test('reads peak pricing without treating it as the base ratio', () => {
    const monitor = {
      observation: JSON.stringify({
        ratio: 0.8,
        peak_multiplier: 1.5,
        peak_window: '09:00-12:00 UTC',
      }),
    } as ChannelCostMonitor
    expect(channelCostMonitorPeak(monitor)).toEqual({
      multiplier: 1.5,
      window: '09:00-12:00 UTC',
    })
    expect(
      channelCostMonitorPeak({ observation: 'invalid' } as ChannelCostMonitor)
    ).toBeNull()
  })
})
