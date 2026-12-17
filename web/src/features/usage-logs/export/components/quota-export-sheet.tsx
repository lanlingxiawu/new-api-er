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
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useId, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { Button } from '@/components/ui/button'
import {
  Field,
  FieldDescription,
  FieldGroup,
  FieldLabel,
  FieldLegend,
  FieldSet,
} from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { RadioGroup, RadioGroupItem } from '@/components/ui/radio-group'
import {
  Sheet,
  SheetContent,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from '@/components/ui/sheet'
import { Switch } from '@/components/ui/switch'
import { handleServerError } from '@/lib/handle-server-error'
import { ROLE } from '@/lib/roles'
import { useAuthStore } from '@/stores/auth-store'

import { CompactDateTimeRangePicker } from '../../components/compact-date-time-range-picker'
import { getDefaultTimeRange } from '../../lib/utils'
import { createQuotaExportJob } from '../api'
import { buildQuotaExportRequest } from '../quota-export'
import type { ExportMode, SummaryDimension } from '../types'
import { ExportFilterSelect } from './export-filter-select'

const SUMMARY_DIM_LABELS: Record<string, string> = {
  date: 'Date',
  token_name: 'Token',
  channel_name: 'Channel',
  model_name: 'Model',
}
const FILTER_FIELDS: Record<string, string> = {
  username: 'username',
  modelName: 'model_name',
  useGroup: 'group',
  channelId: 'channel',
}

export function QuotaExportSheet(props: {
  open: boolean
  onOpenChange: (open: boolean) => void
  maxRangeSec?: number
  summaryDimensions?: SummaryDimension[]
}) {
  const { t } = useTranslation()
  const id = useId()
  const user = useAuthStore((state) => state.auth.user)
  const root = (user?.role ?? 0) >= ROLE.SUPER_ADMIN
  const queryClient = useQueryClient()
  const [range, setRange] = useState<{ start?: Date; end?: Date }>(
    getDefaultTimeRange
  )
  const [form, setForm] = useState({
    userId: '',
    username: '',
    modelName: '',
    useGroup: '',
    channelId: '',
    tokenId: '',
    nodeName: '',
    header: true,
    csvBom: true,
    timezone: Intl.DateTimeFormat().resolvedOptions().timeZone,
  })
  const [mode, setMode] = useState<ExportMode>('detail')
  const [selectedDims, setSelectedDims] = useState<SummaryDimension[]>()
  const summaryDims = selectedDims ?? props.summaryDimensions ?? []
  const start = range.start && Math.floor(range.start.getTime() / 1000)
  const end = range.end && Math.floor(range.end.getTime() / 1000)
  const maxRange = props.maxRangeSec ?? 31 * 86400
  const tooLong =
    start !== undefined && end !== undefined && end - start > maxRange
  const rangeValid =
    start !== undefined &&
    end !== undefined &&
    start > 0 &&
    end >= start &&
    !tooLong
  const request =
    rangeValid && start !== undefined && end !== undefined
      ? buildQuotaExportRequest({
          ...form,
          start,
          end,
          root,
          mode,
          summaryDims: mode === 'detail' ? [] : summaryDims,
        })
      : undefined
  const create = useMutation({
    mutationFn: createQuotaExportJob,
    onSuccess: () => {
      void queryClient.invalidateQueries({
        queryKey: ['log-export-jobs', 'quota', 'quota_admin'],
      })
      props.onOpenChange(false)
    },
    onError: (error) => handleServerError(error, t('Export failed')),
  })
  const fields: Array<{
    key:
      | 'userId'
      | 'username'
      | 'modelName'
      | 'useGroup'
      | 'channelId'
      | 'tokenId'
      | 'nodeName'
    label: string
  }> = [
    { key: 'userId', label: 'User ID' },
    { key: 'username', label: 'Username' },
    { key: 'modelName', label: 'Model' },
    { key: 'useGroup', label: 'Group' },
    { key: 'channelId', label: 'Channel' },
    ...(root
      ? [
          { key: 'tokenId' as const, label: 'Token ID' },
          { key: 'nodeName' as const, label: 'Node' },
        ]
      : []),
  ]

  return (
    <Sheet open={props.open} onOpenChange={props.onOpenChange}>
      <SheetContent
        side='right'
        className='flex w-full flex-col gap-0 sm:max-w-3xl'
      >
        <SheetHeader>
          <SheetTitle>{t('Quota Data')}</SheetTitle>
        </SheetHeader>
        <div className='min-h-0 flex-1 space-y-5 overflow-y-auto px-4 py-2'>
          <FieldGroup className='grid grid-cols-1 gap-4 sm:grid-cols-2'>
            <Field
              className='sm:col-span-2'
              data-invalid={!rangeValid || undefined}
            >
              <FieldLabel>{t('Date Range')}</FieldLabel>
              <CompactDateTimeRangePicker
                start={range.start}
                end={range.end}
                onChange={setRange}
                disabled={create.isPending}
                maxRangeSec={maxRange}
              />
              {rangeValid && (
                <FieldDescription>
                  {t('The time range cannot exceed {{days}} days', {
                    days: maxRange / 86400,
                  })}
                </FieldDescription>
              )}
              {!rangeValid && (
                <p role='alert' className='text-destructive text-sm'>
                  {tooLong
                    ? t('The time range cannot exceed {{days}} days', {
                        days: maxRange / 86400,
                      })
                    : t('Please select a valid time range')}
                </p>
              )}
            </Field>
            {fields.map(({ key, label }) => (
              <Field key={key}>
                <FieldLabel
                  htmlFor={FILTER_FIELDS[key] ? undefined : `${id}-${key}`}
                >
                  {t(label)}
                </FieldLabel>
                {FILTER_FIELDS[key] ? (
                  <ExportFilterSelect
                    field={FILTER_FIELDS[key]}
                    label={t(label)}
                    showId={key === 'channelId'}
                    value={form[key]}
                    disabled={create.isPending}
                    onChange={(value) => setForm({ ...form, [key]: value })}
                  />
                ) : (
                  <Input
                    id={`${id}-${key}`}
                    value={form[key]}
                    inputMode={key.endsWith('Id') ? 'numeric' : 'text'}
                    maxLength={key.endsWith('Id') ? 16 : 64}
                    disabled={create.isPending}
                    onChange={(event) =>
                      setForm({ ...form, [key]: event.target.value })
                    }
                  />
                )}
              </Field>
            ))}
            <Field>
              <FieldLabel htmlFor={`${id}-timezone`}>
                {t('Timezone')}
              </FieldLabel>
              <Input
                id={`${id}-timezone`}
                value={form.timezone}
                disabled={create.isPending}
                onChange={(event) =>
                  setForm({ ...form, timezone: event.target.value })
                }
              />
            </Field>
          </FieldGroup>
          <FieldSet className='border-t pt-4'>
            <FieldLegend variant='label'>{t('Output')}</FieldLegend>
            <RadioGroup
              value={mode}
              onValueChange={(value) => setMode(value as ExportMode)}
              className='grid gap-2 sm:grid-cols-3'
            >
              {(
                [
                  ['detail', 'One row per log'],
                  ['summary', 'Aggregated summary'],
                  ['both', 'Detail + summary'],
                ] as const
              ).map(([value, label]) => (
                <Field
                  key={value}
                  orientation='horizontal'
                  className='rounded-lg border p-3'
                >
                  <RadioGroupItem value={value} id={`${id}-mode-${value}`} />
                  <FieldLabel htmlFor={`${id}-mode-${value}`}>
                    {t(label)}
                  </FieldLabel>
                </Field>
              ))}
            </RadioGroup>
          </FieldSet>
          {mode !== 'detail' && (
            <section className='space-y-3'>
              <h3 className='text-sm font-semibold'>{t('Group by')}</h3>
              <div className='flex flex-wrap gap-1.5'>
                {(props.summaryDimensions ?? []).map((dim) => {
                  const active = summaryDims.includes(dim)
                  return (
                    <Button
                      key={dim}
                      type='button'
                      size='sm'
                      variant={active ? 'default' : 'outline'}
                      disabled={create.isPending}
                      onClick={() =>
                        setSelectedDims(
                          active
                            ? summaryDims.filter((item) => item !== dim)
                            : [...summaryDims, dim]
                        )
                      }
                    >
                      {t(SUMMARY_DIM_LABELS[dim] ?? dim)}
                    </Button>
                  )
                })}
              </div>
              {summaryDims.length === 0 && (
                <p className='text-destructive text-sm' role='alert'>
                  {t('Please select at least one dimension to group by')}
                </p>
              )}
            </section>
          )}
          <div className='grid gap-4 border-t pt-4 sm:grid-cols-2'>
            <label className='flex items-center gap-2 text-sm'>
              <Switch
                checked={form.header}
                onCheckedChange={(value) => setForm({ ...form, header: value })}
              />
              {t('Include header row')}
            </label>
            {mode !== 'summary' && (
              <label className='flex items-center gap-2 text-sm'>
                <Switch
                  checked={form.csvBom}
                  onCheckedChange={(value) =>
                    setForm({ ...form, csvBom: value })
                  }
                />
                {t('Add BOM (Excel reads UTF-8 correctly)')}
              </label>
            )}
          </div>
          {rangeValid && !request && (
            <p role='alert' className='text-destructive text-sm'>
              {t('Invalid parameters')}
            </p>
          )}
        </div>
        <SheetFooter className='flex-row items-center justify-end gap-2'>
          <Button variant='outline' onClick={() => props.onOpenChange(false)}>
            {t('Cancel')}
          </Button>
          <Button
            disabled={!request || create.isPending}
            aria-busy={create.isPending}
            onClick={() => {
              if (!request) return
              create.mutate(request)
            }}
          >
            {create.isPending ? t('Loading...') : t('Export')}
          </Button>
        </SheetFooter>
      </SheetContent>
    </Sheet>
  )
}
