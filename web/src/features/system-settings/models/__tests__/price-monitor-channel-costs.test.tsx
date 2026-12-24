import { render, screen } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'

import type { PriceMonitorChannelCost } from '../../types'
import { PriceMonitorChannelCosts } from '../price-monitor-channel-costs'

vi.mock('react-i18next', () => ({
  useTranslation: () => ({
    t: (key: string, params?: Record<string, string | number>) => {
      if (!params) return key
      return Object.entries(params).reduce(
        (text, [name, value]) => text.replaceAll(`{{${name}}}`, String(value)),
        key
      )
    },
  }),
}))

describe('PriceMonitorChannelCosts', () => {
  it('renders challenge reason copy and Sub2API peak break-even ratio note', () => {
    const items: PriceMonitorChannelCost[] = [
      {
        channel_id: 1,
        source_key: 'sub(1)',
        channel_name: 'Sub2API Peak',
        upstream_ratio: 0.8,
        effective_upstream_ratio: 1.6,
        ratio_source: 'sub2api',
        observed_at: 1_800_000_000,
        peak_multiplier: 2,
        peak_window: '18:00-23:00 Asia/Shanghai',
        cost_ratio: 0.8,
        cost_ratio_configured: true,
        status: 'match',
      },
      {
        channel_id: 2,
        source_key: 'cf(2)',
        channel_name: 'CF Blocked',
        reason: 'challenge',
        cost_ratio: 1,
        cost_ratio_configured: true,
        status: 'unknown',
      },
    ]

    render(
      <PriceMonitorChannelCosts
        items={items}
        isLoading={false}
        canEdit
        saving={false}
        onSave={vi.fn().mockResolvedValue(true)}
      />
    )

    expect(
      screen.getByText('Peak 18:00-23:00 Asia/Shanghai ×2 (break-even 1.6)')
    ).toBeInTheDocument()
    expect(
      screen.getByText(
        'The upstream requires human verification. Complete it manually; no cost or channel status was changed.'
      )
    ).toBeInTheDocument()
  })
})
