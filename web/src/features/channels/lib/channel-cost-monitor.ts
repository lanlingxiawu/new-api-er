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
import type { Channel, ChannelCostMonitor } from '../types'

export function applyChannelCostUpdate(
  payload: Partial<Channel>,
  costRatio: number | undefined,
  channel: Channel
): void {
  if (costRatio === (channel.cost_ratio ?? 1)) {
    delete payload.cost_ratio
    return
  }
  payload.cost_ratio = costRatio ?? 1
  payload.cost_revision = channel.cost_revision ?? 0
}

export function channelCostMonitorStateLabelKey(state: string): string {
  switch (state) {
    case 'ok':
      return 'Monitoring normal'
    case 'updated':
      return 'Cost updated automatically'
    case 'error':
      return 'Monitoring collection failed'
    case 'tripped':
      return 'Channel disabled by cost monitoring'
    case 'locked':
      return 'Cost locked manually'
    case 'confirm':
      return 'New upstream ratio needs confirmation'
    case 'not_configured':
      return 'Monitoring needs credentials'
    default:
      return 'Monitoring is waiting for the first check'
  }
}

export function channelCostMonitorErrorLabelKey(reason: string): string {
  switch (reason) {
    case 'challenge':
      return 'The upstream requires human verification. Complete it manually; no cost or channel status was changed.'
    case 'credential_missing':
      return 'Configure the upstream access token and user ID in Account Balance.'
    case 'credential_rejected':
      return 'The upstream rejected the configured credentials.'
    case 'platform_mismatch':
      return 'The selected upstream platform does not match the upstream service.'
    case 'rate_limited':
      return 'The upstream rate limit was reached. The next scheduled check will retry.'
    case 'ratio_decreased':
      return 'The upstream ratio decreased. Confirm it before changing the cost.'
    case 'ratio_increased':
      return 'The upstream ratio increased beyond the threshold.'
    case 'auto_group':
      return 'The upstream auto group does not have a fixed ratio.'
    case 'sub2api_no_group':
      return 'The Sub2API key has no available billing group.'
    default:
      return 'The upstream ratio could not be collected. No cost or channel status was changed.'
  }
}

export function channelCostMonitorPeak(monitor: ChannelCostMonitor): {
  multiplier: number
  window: string
} | null {
  if (!monitor.observation) return null
  try {
    const observation = JSON.parse(monitor.observation) as {
      peak_multiplier?: number
      peak_window?: string
    }
    if (typeof observation.peak_multiplier !== 'number') return null
    return {
      multiplier: observation.peak_multiplier,
      window: observation.peak_window ?? '',
    }
  } catch {
    return null
  }
}
