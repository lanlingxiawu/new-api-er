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
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Activity, AlertCircle, Loader2 } from 'lucide-react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { RadioGroup, RadioGroupItem } from '@/components/ui/radio-group'
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { Switch } from '@/components/ui/switch'
import { formatTimestampToDate } from '@/lib/format'
import { handleServerError } from '@/lib/handle-server-error'
import { cn } from '@/lib/utils'

import {
  confirmChannelCostMonitor,
  getChannelCostMonitor,
  unlockChannelCostMonitor,
  updateChannelCostMonitor,
} from '../../api'
import { CHANNEL_TYPE_SUB2API } from '../../constants'
import { channelsQueryKeys } from '../../lib'
import type { ChannelConfigurationStatus } from '../../lib/channel-configuration'
import {
  channelCostMonitorErrorLabelKey,
  channelCostMonitorPeak,
  channelCostMonitorStateLabelKey,
} from '../../lib/channel-cost-monitor'
import type { Channel, ChannelCostMonitor } from '../../types'
import { CardHeading } from './card-heading'

type ChannelCostMonitorSectionProps = {
  channel: Channel
  disabled: boolean
  status: ChannelConfigurationStatus
  className?: string
}

export function ChannelCostMonitorSection(
  props: ChannelCostMonitorSectionProps
) {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const initial = props.channel.cost_monitor
  const monitorStatusQuery = useQuery({
    queryKey: ['channel-cost-monitor', props.channel.id],
    queryFn: () => getChannelCostMonitor(props.channel.id),
    meta: { errorToast: false },
  })
  const [enabled, setEnabled] = useState(initial?.enabled ?? false)
  const [platform, setPlatform] = useState<ChannelCostMonitor['platform']>(
    initial?.platform ?? 'newapi'
  )
  const [threshold, setThreshold] = useState(
    String(initial?.threshold_percent ?? 10)
  )
  const [baselineMode, setBaselineMode] = useState<'current' | 'upstream'>(
    'current'
  )
  const [confirmOpen, setConfirmOpen] = useState(false)
  const thresholdValue = Number(threshold)
  const thresholdInvalid =
    threshold.trim() === '' ||
    !Number.isFinite(thresholdValue) ||
    thresholdValue < 0 ||
    thresholdValue > 1000
  const peak = initial ? channelCostMonitorPeak(initial) : null
  const statusHasError =
    initial?.state === 'error' || initial?.state === 'tripped'
  const statusNeedsAttention =
    initial?.state === 'confirm' ||
    initial?.state === 'not_configured' ||
    initial?.state === 'locked'
  const hasStatusAction = Boolean(
    initial?.cost_locked ||
    initial?.state === 'tripped' ||
    initial?.state === 'confirm'
  )

  const mutation = useMutation({
    mutationFn: async (action: 'save' | 'confirm' | 'unlock') => {
      if (action === 'save') {
        return updateChannelCostMonitor(props.channel.id, {
          enabled,
          platform,
          threshold_percent: thresholdValue,
          baseline_mode: baselineMode,
        })
      }
      if (action === 'confirm') {
        return confirmChannelCostMonitor(
          props.channel.id,
          initial?.last_ratio ?? 0,
          true
        )
      }
      return unlockChannelCostMonitor(props.channel.id)
    },
    onSuccess: async (_data, action) => {
      await Promise.all([
        queryClient.invalidateQueries({
          queryKey: channelsQueryKeys.detail(props.channel.id),
        }),
        queryClient.invalidateQueries({ queryKey: channelsQueryKeys.lists() }),
        queryClient.invalidateQueries({
          queryKey: ['channel-cost-monitor', props.channel.id],
        }),
      ])
      if (action === 'confirm') {
        toast.success(t('New ratio confirmed and channel enabled'))
      } else if (action === 'unlock') {
        toast.success(t('Automatic cost following restored'))
      } else {
        toast.success(t('Cost monitoring settings saved'))
      }
      setConfirmOpen(false)
    },
    onError: (error: unknown) => {
      handleServerError(error, t('Failed to save cost monitoring settings'))
    },
  })

  return (
    <div
      role='group'
      aria-label={t('Upstream cost monitoring')}
      aria-busy={mutation.isPending}
      className={props.className}
    >
      <div className='flex flex-wrap items-start justify-between gap-3'>
        <div className='min-w-0 flex-1 basis-56 space-y-1'>
          <CardHeading
            status={props.status}
            title={t('Upstream cost monitoring')}
            icon={<Activity className='size-4' />}
            iconTone='info'
          />
          <p className='text-muted-foreground text-xs'>
            {t('Checks the upstream ratio every 10 minutes')}
          </p>
        </div>
        <div className='flex items-center gap-2 pt-1'>
          <Label htmlFor='channel-cost-monitor-enabled'>
            {t('Enable monitoring')}
          </Label>
          <Switch
            id='channel-cost-monitor-enabled'
            checked={enabled}
            onCheckedChange={setEnabled}
            disabled={props.disabled || mutation.isPending}
          />
        </div>
      </div>

      {monitorStatusQuery.data?.global_enabled === false && (
        <Alert className='border-warning/40 bg-warning/5'>
          <AlertCircle aria-hidden='true' />
          <AlertDescription className='text-xs'>
            {t(
              'Global monitoring is paused. Channel settings are preserved, and no upstream checks will run. Resume it in Price monitor settings.'
            )}
          </AlertDescription>
        </Alert>
      )}

      <fieldset
        disabled={props.disabled}
        className='space-y-4 disabled:opacity-60'
      >
        <div className='grid items-start gap-4 sm:grid-cols-2'>
          <div className='grid gap-2'>
            <Label htmlFor='channel-cost-monitor-platform'>
              {t('Upstream platform')}
            </Label>
            <Select
              value={platform}
              onValueChange={(value) =>
                setPlatform(value as ChannelCostMonitor['platform'])
              }
              disabled={
                props.disabled ||
                mutation.isPending ||
                props.channel.type === CHANNEL_TYPE_SUB2API
              }
            >
              <SelectTrigger
                id='channel-cost-monitor-platform'
                className='w-full'
              >
                <SelectValue />
              </SelectTrigger>
              <SelectContent alignItemWithTrigger={false}>
                <SelectGroup>
                  <SelectItem value='newapi'>NewAPI</SelectItem>
                  <SelectItem value='sub2api'>Sub2API</SelectItem>
                </SelectGroup>
              </SelectContent>
            </Select>
          </div>

          <div className='grid gap-2'>
            <Label htmlFor='channel-cost-monitor-threshold'>
              {t('Abnormal change threshold (%)')}
            </Label>
            <Input
              id='channel-cost-monitor-threshold'
              type='number'
              min='0'
              max='1000'
              step='1'
              value={threshold}
              onChange={(event) => setThreshold(event.target.value)}
              disabled={props.disabled || mutation.isPending}
              aria-invalid={thresholdInvalid}
            />
            {thresholdInvalid && (
              <p className='text-destructive text-xs'>
                {t('Enter a monitoring threshold from 0 to 1000 percent')}
              </p>
            )}
          </div>
        </div>

        <div className='grid gap-2'>
          <Label>{t('Monitoring starting point')}</Label>
          <RadioGroup
            value={baselineMode}
            onValueChange={(value) =>
              setBaselineMode(value as 'current' | 'upstream')
            }
            className='grid gap-3 sm:grid-cols-2'
          >
            <Label
              htmlFor='channel-cost-baseline-current'
              className='hover:border-primary/40 focus-within:border-primary/50 has-data-[checked]:border-primary has-data-[checked]:ring-primary/20 bg-card border-muted flex cursor-pointer flex-col items-start rounded-lg border p-3 font-normal transition-all has-data-[checked]:ring-2'
            >
              <div className='flex items-start gap-3'>
                <RadioGroupItem
                  id='channel-cost-baseline-current'
                  value='current'
                  className='mt-0.5'
                  disabled={props.disabled || mutation.isPending}
                />
                <span className='space-y-1'>
                  <span className='block text-sm font-medium'>
                    {t('Keep current cost')}
                  </span>
                  <span className='text-muted-foreground block text-xs'>
                    {t('Follow ratio changes proportionally')}
                  </span>
                </span>
              </div>
            </Label>
            <Label
              htmlFor='channel-cost-baseline-upstream'
              className='hover:border-primary/40 focus-within:border-primary/50 has-data-[checked]:border-primary has-data-[checked]:ring-primary/20 bg-card border-muted flex cursor-pointer flex-col items-start rounded-lg border p-3 font-normal transition-all has-data-[checked]:ring-2'
            >
              <div className='flex items-start gap-3'>
                <RadioGroupItem
                  id='channel-cost-baseline-upstream'
                  value='upstream'
                  className='mt-0.5'
                  disabled={props.disabled || mutation.isPending}
                />
                <span className='space-y-1'>
                  <span className='block text-sm font-medium'>
                    {t('Set cost from upstream')}
                  </span>
                  <span className='text-muted-foreground block text-xs'>
                    {t('Use the first valid upstream ratio')}
                  </span>
                </span>
              </div>
            </Label>
          </RadioGroup>
        </div>

        {platform === 'newapi' &&
          enabled &&
          !props.channel.account_balance_configured &&
          (!initial?.enabled ||
            initial.last_error !== 'credential_missing') && (
            <Alert className='border-warning/40 bg-warning/5'>
              <AlertCircle aria-hidden='true' />
              <AlertDescription className='text-xs'>
                {t(
                  'Configure the upstream access token and user ID in Account Balance.'
                )}
              </AlertDescription>
            </Alert>
          )}

        {initial?.enabled && (
          <section
            aria-label={t('Status')}
            className={cn(
              'bg-muted/20 overflow-hidden rounded-lg border',
              statusHasError && 'border-destructive/40 bg-destructive/5',
              statusNeedsAttention && 'border-warning/40 bg-warning/5'
            )}
          >
            <div className='flex flex-wrap items-center justify-between gap-2 px-3 py-2.5'>
              <Badge
                variant='outline'
                className={cn(
                  'bg-background',
                  statusHasError &&
                    'border-destructive/40 bg-destructive/10 text-destructive',
                  statusNeedsAttention &&
                    'border-warning/40 bg-warning/10 text-warning'
                )}
              >
                {t(channelCostMonitorStateLabelKey(initial.state))}
              </Badge>
              <p className='text-muted-foreground text-xs'>
                {t('Last checked: {{time}}', {
                  time: formatTimestampToDate(initial.last_checked_at),
                })}
              </p>
            </div>

            <div className='grid gap-2 px-3 pb-3 sm:grid-cols-2'>
              <p className='bg-background/80 rounded-md border px-3 py-2 text-sm font-medium tabular-nums'>
                {t('Upstream ratio: {{ratio}}', { ratio: initial.last_ratio })}
              </p>
              <p className='bg-background/80 rounded-md border px-3 py-2 text-sm font-medium tabular-nums'>
                {t('Baseline ratio: {{ratio}}', {
                  ratio: initial.baseline_ratio,
                })}
              </p>
            </div>

            {(initial.last_error || peak || hasStatusAction) && (
              <div className='space-y-3 border-t px-3 py-3'>
                {initial.last_error && (
                  <p
                    className={cn(
                      'text-xs',
                      statusHasError
                        ? 'text-destructive'
                        : 'text-muted-foreground'
                    )}
                  >
                    {t(channelCostMonitorErrorLabelKey(initial.last_error))}
                  </p>
                )}
                {peak && (
                  <p className='text-muted-foreground text-xs'>
                    {t(
                      'Peak pricing is not included in automatic cost updates: ×{{multiplier}} {{window}}',
                      {
                        multiplier: peak.multiplier,
                        window: peak.window,
                      }
                    )}
                  </p>
                )}
                {hasStatusAction && (
                  <div className='flex flex-wrap gap-2'>
                    {initial.cost_locked && (
                      <Button
                        type='button'
                        variant='outline'
                        size='sm'
                        disabled={props.disabled || mutation.isPending}
                        onClick={() => mutation.mutate('unlock')}
                      >
                        {mutation.isPending &&
                          mutation.variables === 'unlock' && (
                            <Loader2
                              className='animate-spin'
                              aria-hidden='true'
                            />
                          )}
                        {t('Restore automatic following')}
                      </Button>
                    )}
                    {(initial.state === 'tripped' ||
                      initial.state === 'confirm') && (
                      <Button
                        type='button'
                        variant='outline'
                        size='sm'
                        disabled={props.disabled || mutation.isPending}
                        onClick={() => setConfirmOpen(true)}
                      >
                        {t('Confirm new ratio and enable')}
                      </Button>
                    )}
                  </div>
                )}
              </div>
            )}
          </section>
        )}

        <div className='flex flex-wrap items-center justify-between gap-3 border-t pt-4'>
          <p className='text-muted-foreground text-xs'>
            {t('Only enabled channels are checked')}
          </p>
          <Button
            type='button'
            size='sm'
            className='ml-auto'
            disabled={props.disabled || mutation.isPending || thresholdInvalid}
            onClick={() => mutation.mutate('save')}
          >
            {mutation.isPending && mutation.variables === 'save' && (
              <Loader2 className='animate-spin' aria-hidden='true' />
            )}
            {mutation.isPending && mutation.variables === 'save'
              ? t('Saving...')
              : t('Save monitoring settings')}
          </Button>
        </div>

        <ConfirmDialog
          open={confirmOpen}
          onOpenChange={setConfirmOpen}
          title={t('Confirm the new upstream ratio?')}
          desc={t(
            'The cost will be adjusted proportionally from the previous baseline, and the channel will be enabled. Historical costs and commissions will not be changed.'
          )}
          confirmText={t('Confirm and enable')}
          isLoading={mutation.isPending}
          handleConfirm={() => mutation.mutate('confirm')}
        />
      </fieldset>
    </div>
  )
}
