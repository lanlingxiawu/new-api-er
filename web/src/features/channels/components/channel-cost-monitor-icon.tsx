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
import {
  Activity,
  AlertTriangle,
  CircleHelp,
  Lock,
  RefreshCw,
} from 'lucide-react'
import { useTranslation } from 'react-i18next'

import {
  Tooltip,
  TooltipContent,
  TooltipProvider,
  TooltipTrigger,
} from '@/components/ui/tooltip'
import { formatTimestampToDate } from '@/lib/format'

import {
  channelCostMonitorErrorLabelKey,
  channelCostMonitorPeak,
  channelCostMonitorStateLabelKey,
} from '../lib/channel-cost-monitor'
import type { ChannelCostMonitor } from '../types'

export function ChannelCostMonitorIcon(props: {
  monitor?: ChannelCostMonitor | null
}) {
  const { t } = useTranslation()
  const monitor = props.monitor
  if (!monitor?.enabled) return null

  let icon = <Activity className='text-success h-3.5 w-3.5 shrink-0' />
  if (monitor.state === 'error' || monitor.state === 'tripped') {
    icon = <AlertTriangle className='text-destructive h-3.5 w-3.5 shrink-0' />
  } else if (monitor.state === 'confirm') {
    icon = <AlertTriangle className='text-warning h-3.5 w-3.5 shrink-0' />
  } else if (monitor.state === 'locked') {
    icon = <Lock className='text-muted-foreground h-3.5 w-3.5 shrink-0' />
  } else if (monitor.state === 'updated') {
    icon = <RefreshCw className='text-success h-3.5 w-3.5 shrink-0' />
  } else if (monitor.state === 'not_configured') {
    icon = <CircleHelp className='text-warning h-3.5 w-3.5 shrink-0' />
  } else if (monitor.state === 'pending') {
    icon = <Activity className='text-muted-foreground h-3.5 w-3.5 shrink-0' />
  }
  const peak = channelCostMonitorPeak(monitor)

  return (
    <TooltipProvider delay={100}>
      <Tooltip>
        <TooltipTrigger
          render={
            <span tabIndex={0} aria-label={t('Channel cost monitoring')}>
              {icon}
            </span>
          }
        />
        <TooltipContent side='top' className='max-w-sm space-y-1'>
          <p>{t(channelCostMonitorStateLabelKey(monitor.state))}</p>
          <p>
            {t('Upstream ratio: {{ratio}}', { ratio: monitor.last_ratio })} ·{' '}
            {t('Baseline ratio: {{ratio}}', { ratio: monitor.baseline_ratio })}
          </p>
          <p>
            {t('Last checked: {{time}}', {
              time: formatTimestampToDate(monitor.last_checked_at),
            })}
          </p>
          {monitor.last_error && (
            <p>{t(channelCostMonitorErrorLabelKey(monitor.last_error))}</p>
          )}
          {peak && (
            <p>
              {t('Peak pricing is not included: ×{{multiplier}} {{window}}', {
                multiplier: peak.multiplier,
                window: peak.window,
              })}
            </p>
          )}
        </TooltipContent>
      </Tooltip>
    </TooltipProvider>
  )
}
