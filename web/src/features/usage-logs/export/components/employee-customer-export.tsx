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
import { Download, RefreshCw, X } from 'lucide-react'
import { useId, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Combobox } from '@/components/ui/combobox'
import { Field, FieldGroup, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import {
  Sheet,
  SheetContent,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from '@/components/ui/sheet'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { CompactDateTimeRangePicker } from '@/features/usage-logs/components/compact-date-time-range-picker'
import { LogTypeSelect } from '@/features/usage-logs/components/log-type-select'
import { LOG_TYPE_ALL_VALUE } from '@/features/usage-logs/constants'
import { useDebounce } from '@/hooks'
import { handleServerError } from '@/lib/handle-server-error'
import { useAuthStore } from '@/stores/auth-store'

import {
  EMPLOYEE_EXPORT_BASE as BASE,
  employeeTemplateName,
  exportRequest,
  type EmployeeExportCapabilities,
  type EmployeeExportDataSource,
} from '../employee-api'
import { usageExportFormatLabel } from '../types'
import { EmployeeExportJobs } from './employee-export-jobs'
import {
  EmployeeTroubleshootingFilters,
  type EmployeeTroubleshootingFilters as TroubleshootingFilters,
} from './employee-troubleshooting-filters'
import { ExportFilterSelect } from './export-filter-select'

const FIELD_LABELS: Record<string, string> = {
  date: 'Date',
  username: 'User',
  model_name: 'Model',
  token_name: 'Token',
  group: 'Group',
  use_group: 'Group',
  channel_id: 'Channel ID',
  channel_name: 'Channel',
}
const MODE_LABELS = {
  detail: 'One row per log',
  summary: 'Aggregated summary',
  both: 'Detail + summary',
}

interface EmployeeExportPrefill {
  start?: Date
  end?: Date
  customerId?: number
  logType?: string
}

export function EmployeeCustomerExport(props: {
  prefill?: EmployeeExportPrefill
}) {
  const { t } = useTranslation()
  const userId = useAuthStore((state) => state.auth.user?.id)
  const [open, setOpen] = useState(false)
  const [tab, setTab] = useState('new')
  const [dataSource, setDataSource] =
    useState<EmployeeExportDataSource>('usage')
  const capabilities = useQuery({
    queryKey:
      dataSource === 'usage'
        ? ['employee-export-capabilities', userId]
        : ['employee-export-capabilities', userId, dataSource],
    queryFn: () =>
      exportRequest<EmployeeExportCapabilities>(
        'get',
        `${BASE}/capabilities${dataSource === 'quota' ? '?data_source=quota' : ''}`,
        undefined,
        { quiet: true }
      ),
    enabled: Boolean(userId),
    refetchOnWindowFocus: true,
  })
  if (capabilities.isError && !open) {
    return (
      <Button variant='outline' onClick={() => void capabilities.refetch()}>
        <RefreshCw />
        {t('Retry export access')}
      </Button>
    )
  }
  if (!capabilities.data?.enabled && !open) return null
  return (
    <>
      <Button
        variant='outline'
        onClick={() => {
          setTab('new')
          setOpen(true)
          void capabilities.refetch()
        }}
      >
        <Download />
        {t('Export customer data')}
      </Button>
      <Sheet open={open} onOpenChange={setOpen}>
        <SheetContent
          side='right'
          className='flex w-full flex-col gap-0 sm:max-w-3xl'
        >
          <SheetHeader className='px-5 pb-4 sm:px-6'>
            <SheetTitle>{t('Export customer data')}</SheetTitle>
          </SheetHeader>
          <Tabs
            value={tab}
            onValueChange={(value) => setTab(String(value))}
            className='min-h-0 flex-1 gap-0'
          >
            <TabsList className='mx-5 mb-3 shrink-0 sm:mx-6'>
              <TabsTrigger value='new'>{t('New Export')}</TabsTrigger>
              <TabsTrigger value='history'>{t('Export history')}</TabsTrigger>
            </TabsList>
            <TabsContent value='new' className='min-h-0 flex-1 overflow-hidden'>
              {open && !capabilities.data && (
                <div className='px-5 py-3 sm:px-6'>
                  {capabilities.isError ? (
                    <Button
                      variant='outline'
                      onClick={() => void capabilities.refetch()}
                    >
                      <RefreshCw />
                      {t('Retry export access')}
                    </Button>
                  ) : (
                    <p className='text-muted-foreground text-sm'>
                      {t('Loading...')}
                    </p>
                  )}
                </div>
              )}
              {open && capabilities.data && (
                <EmployeeExportForm
                  key={dataSource}
                  dataSource={dataSource}
                  onDataSourceChange={setDataSource}
                  capabilities={capabilities.data}
                  prefill={props.prefill}
                  onClose={() => setOpen(false)}
                  onCreated={() => setTab('history')}
                />
              )}
            </TabsContent>
            <TabsContent
              value='history'
              className='min-h-0 flex-1 overflow-y-auto px-5 py-3 sm:px-6'
            >
              {open && tab === 'history' && <EmployeeExportJobs />}
            </TabsContent>
          </Tabs>
        </SheetContent>
      </Sheet>
    </>
  )
}

function EmployeeExportForm(props: {
  capabilities: EmployeeExportCapabilities
  dataSource: EmployeeExportDataSource
  onDataSourceChange: (dataSource: EmployeeExportDataSource) => void
  prefill?: EmployeeExportPrefill
  onClose: () => void
  onCreated: () => void
}) {
  const { t } = useTranslation()
  const templateInputId = useId()
  const typeInputId = useId()
  const channelInputId = useId()
  const userId = useAuthStore((state) => state.auth.user?.id)
  const client = useQueryClient()
  const [templateId, setTemplateId] = useState(
    () => props.capabilities.templates[0]?.key ?? ''
  )
  const [all, setAll] = useState(false)
  const [logType, setLogType] = useState(
    () => props.prefill?.logType ?? LOG_TYPE_ALL_VALUE
  )
  const [customers, setCustomers] = useState<number[]>(() =>
    props.prefill?.customerId ? [props.prefill.customerId] : []
  )
  const [customerLabels, setCustomerLabels] = useState<Record<string, string>>(
    {}
  )
  const [range, setRange] = useState<{ start?: Date; end?: Date }>(() => ({
    start: props.prefill?.start ?? new Date(Date.now() - 86400000),
    end: props.prefill?.end ?? new Date(),
  }))
  const [filters, setFilters] = useState<Record<string, string>>({})
  const [troubleshooting, setTroubleshooting] =
    useState<TroubleshootingFilters>({})
  const template = props.capabilities.templates.find(
    (item) => item.key === templateId
  )
  // Capabilities can refresh after a rejection while this form stays open.
  // Hidden conditions must not remain in the request or block validation.
  const activeTroubleshooting: TroubleshootingFilters = Object.fromEntries(
    Object.entries(troubleshooting).filter(
      ([key, value]) => template?.allowed_filters.includes(key) && value != null
    )
  )
  const start = Math.floor((range.start?.getTime() ?? 0) / 1000)
  const end = Math.floor((range.end?.getTime() ?? 0) / 1000)
  const validRange =
    start > 0 && end >= start && end - start <= props.capabilities.max_range_sec
  const channelID = filters.channel_id?.trim() ?? ''
  const validChannelID =
    props.dataSource !== 'quota' ||
    !template?.allowed_filters.includes('channel_id') ||
    channelID === '' ||
    (/^\d+$/.test(channelID) && Number.isSafeInteger(Number(channelID)))
  const commonPayload = {
    data_source: props.dataSource,
    template_id: templateId,
    // Used only by templates without a pinned timezone (the builtin ones).
    timezone: Intl.DateTimeFormat().resolvedOptions().timeZone,
    customer_ids: all ? [] : customers,
    all_customers: all,
    start_timestamp: start,
    end_timestamp: end,
    filters: {
      ...Object.fromEntries(
        Object.entries(filters)
          .filter(
            ([key, value]) =>
              template?.allowed_filters.includes(key) &&
              (props.dataSource !== 'quota' ||
                key !== 'channel_id' ||
                value.trim() !== '')
          )
          .map(([key, value]) => [
            key,
            props.dataSource === 'quota' && key === 'channel_id'
              ? Number(value)
              : value,
          ])
      ),
      ...activeTroubleshooting,
    },
  }
  const payload =
    props.dataSource === 'quota'
      ? commonPayload
      : { ...commonPayload, type: Number(logType) }
  const serialized = JSON.stringify(payload)
  const estimatePayload = useDebounce(serialized, 400)
  const validNumbers = [
    activeTroubleshooting.quota_min,
    activeTroubleshooting.completion_tokens_min,
    activeTroubleshooting.completion_tokens_max,
    activeTroubleshooting.use_time_min,
    activeTroubleshooting.min_retry_count,
  ].every(
    (value) => value == null || (Number.isSafeInteger(value) && value >= 0)
  )
  const validBounds =
    activeTroubleshooting.completion_tokens_min == null ||
    activeTroubleshooting.completion_tokens_max == null ||
    activeTroubleshooting.completion_tokens_min <=
      activeTroubleshooting.completion_tokens_max
  const hasRowFilter = Boolean(
    activeTroubleshooting.anomaly_only ||
    activeTroubleshooting.anomaly_kinds?.length ||
    activeTroubleshooting.min_retry_count != null
  )
  const ready = Boolean(
    template &&
    validRange &&
    validChannelID &&
    validNumbers &&
    validBounds &&
    (all || customers.length)
  )
  const estimate = useQuery({
    queryKey: ['employee-export-estimate', userId, estimatePayload],
    queryFn: () =>
      exportRequest<{ rows: number; capped: boolean; available: boolean }>(
        'post',
        `${BASE}/estimate`,
        JSON.parse(estimatePayload),
        { quiet: true }
      ),
    // Never enable a request with the previous, potentially empty selection.
    enabled:
      props.dataSource === 'usage' && ready && estimatePayload === serialized,
    refetchOnWindowFocus: false,
    staleTime: 30_000,
    retry: false,
  })
  const create = useMutation({
    mutationFn: (request: typeof payload) =>
      exportRequest('post', `${BASE}/jobs`, request),
    onSuccess: () => {
      toast.success(t('Export started'))
      void client.invalidateQueries({ queryKey: ['employee-export-jobs'] })
      props.onCreated()
    },
    onError: (error) => {
      handleServerError(error)
      void client.invalidateQueries({
        queryKey: ['employee-export-capabilities', userId],
      })
    },
  })
  return (
    <form
      className='flex h-full min-h-0 flex-col'
      onSubmit={(event) => {
        event.preventDefault()
        if (ready && !create.isPending) create.mutate(payload)
      }}
    >
      <div className='min-h-0 flex-1 overflow-y-auto px-5 pt-2 pb-6 sm:px-6'>
        <fieldset disabled={create.isPending} className='space-y-5'>
          <FieldGroup className='gap-5'>
            <Field>
              <FieldLabel>{t('Data source')}</FieldLabel>
              <ToggleGroup
                value={[props.dataSource]}
                variant='outline'
                size='sm'
                aria-label={t('Data source')}
                onValueChange={(value) => {
                  const next = value.find((item) => item !== props.dataSource)
                  if (next === 'usage' || next === 'quota') {
                    props.onDataSourceChange(next)
                  }
                }}
              >
                <ToggleGroupItem value='usage'>
                  {t('Usage Logs')}
                </ToggleGroupItem>
                <ToggleGroupItem value='quota'>
                  {t('Quota Data')}
                </ToggleGroupItem>
              </ToggleGroup>
            </Field>
            <Field>
              <FieldLabel htmlFor={templateInputId}>{t('Template')}</FieldLabel>
              <Combobox
                id={templateInputId}
                options={props.capabilities.templates.map((tpl) => ({
                  value: tpl.key,
                  label: employeeTemplateName(tpl, t),
                }))}
                value={templateId}
                onValueChange={(value) => {
                  setTemplateId(value ?? '')
                  setFilters({})
                  setTroubleshooting({})
                }}
                placeholder={t('Select template')}
              />
              <p className='text-muted-foreground text-xs'>
                {t('Export templates are managed by your administrator.')}
              </p>
            </Field>
            {props.dataSource === 'quota' &&
              props.capabilities.templates.length === 0 && (
                <p className='text-muted-foreground text-sm' role='status'>
                  {t(
                    'No quota export template has been configured. Contact your administrator.'
                  )}
                </p>
              )}
            {props.dataSource === 'usage' && (
              <Field>
                <FieldLabel htmlFor={typeInputId}>{t('Type')}</FieldLabel>
                <LogTypeSelect
                  id={typeInputId}
                  value={logType}
                  onValueChange={setLogType}
                  disabled={create.isPending}
                />
              </Field>
            )}
            <Field>
              <FieldLabel>{t('Date Range')}</FieldLabel>
              <CompactDateTimeRangePicker
                start={range.start}
                end={range.end}
                onChange={setRange}
                disabled={create.isPending}
              />
              {!validRange && (
                <p className='text-destructive text-sm' role='alert'>
                  {t('Choose a time range within {{days}} days.', {
                    days: Math.floor(props.capabilities.max_range_sec / 86400),
                  })}
                </p>
              )}
            </Field>
            <Field>
              <FieldLabel>{t('Customers')}</FieldLabel>
              <Label className='flex items-center gap-2'>
                <Checkbox
                  checked={all}
                  onCheckedChange={(checked) => {
                    setAll(Boolean(checked))
                    setCustomers([])
                    setFilters({})
                  }}
                />
                {t('All my customers')}
              </Label>
              {!all && (
                <>
                  <ExportFilterSelect
                    base={BASE}
                    field='customer'
                    label={t('Customer')}
                    value=''
                    disabled={
                      create.isPending ||
                      customers.length >= props.capabilities.max_customers
                    }
                    onSelect={(option) =>
                      setCustomerLabels((current) => ({
                        ...current,
                        [option.value]: option.label,
                      }))
                    }
                    onChange={(value) => {
                      const id = Number(value)
                      if (
                        id &&
                        !customers.includes(id) &&
                        customers.length < props.capabilities.max_customers
                      ) {
                        setCustomers([...customers, id])
                        setFilters({})
                      }
                    }}
                  />
                  <div className='flex flex-wrap gap-2'>
                    {customers.map((id) => (
                      <Badge
                        key={id}
                        variant='secondary'
                        className='max-w-full gap-1'
                      >
                        <span className='truncate'>
                          {customerLabels[id] ?? `#${id}`}
                        </span>
                        <Button
                          type='button'
                          size='icon'
                          variant='ghost'
                          className='size-5 shrink-0'
                          aria-label={t('Remove')}
                          onClick={() => {
                            setCustomers(
                              customers.filter((item) => item !== id)
                            )
                            setFilters({})
                          }}
                        >
                          <X className='size-3' />
                        </Button>
                      </Badge>
                    ))}
                  </div>
                </>
              )}
              <p className='text-muted-foreground text-xs'>
                {t('Up to {{count}} customers per export', {
                  count: props.capabilities.max_customers,
                })}
              </p>
            </Field>
            {template && (all || customers.length > 0) && (
              <div className='grid gap-4 sm:grid-cols-3'>
                {template.allowed_filters
                  .filter((field) =>
                    (props.dataSource === 'quota'
                      ? ['model_name', 'use_group', 'channel_id']
                      : ['model_name', 'token_name', 'group']
                    ).includes(field)
                  )
                  .map((field) => (
                    <Field key={field} className='min-w-0'>
                      <FieldLabel
                        htmlFor={
                          props.dataSource === 'quota' && field === 'channel_id'
                            ? channelInputId
                            : undefined
                        }
                      >
                        {t(FIELD_LABELS[field] ?? field)}
                      </FieldLabel>
                      {props.dataSource === 'quota' &&
                      field === 'channel_id' ? (
                        <>
                          <Input
                            id={channelInputId}
                            value={filters[field] ?? ''}
                            inputMode='numeric'
                            maxLength={16}
                            autoComplete='off'
                            aria-invalid={!validChannelID || undefined}
                            disabled={create.isPending || !validRange}
                            onChange={(event) =>
                              setFilters({
                                ...filters,
                                [field]: event.target.value,
                              })
                            }
                          />
                          {!validChannelID && (
                            <p
                              className='text-destructive text-sm'
                              role='alert'
                            >
                              {t('Invalid parameters')}
                            </p>
                          )}
                        </>
                      ) : (
                        <ExportFilterSelect
                          base={BASE}
                          field={field}
                          label={t(FIELD_LABELS[field] ?? field)}
                          value={filters[field] ?? ''}
                          start={start}
                          end={end}
                          customerIds={all ? undefined : customers}
                          templateId={template.key}
                          dataSource={props.dataSource}
                          logType={
                            props.dataSource === 'usage'
                              ? Number(logType)
                              : undefined
                          }
                          disabled={create.isPending || !validRange}
                          onChange={(value) =>
                            setFilters({ ...filters, [field]: value })
                          }
                        />
                      )}
                    </Field>
                  ))}
              </div>
            )}
            {template && props.dataSource === 'usage' && (
              <EmployeeTroubleshootingFilters
                allowed={template.allowed_filters}
                value={activeTroubleshooting}
                onChange={setTroubleshooting}
                anomalyKinds={props.capabilities.anomaly_kinds ?? []}
                quotaPerUnit={props.capabilities.quota_per_unit}
                maxFilterValues={props.capabilities.max_filter_values ?? 20}
                disabled={create.isPending}
              />
            )}
            {!validBounds && (
              <p className='text-destructive text-sm' role='alert'>
                {t('Minimum must not exceed maximum')}
              </p>
            )}
          </FieldGroup>
          {template && (
            <section className='space-y-3 rounded-md border p-3'>
              <div className='flex flex-wrap items-center justify-between gap-2'>
                <h3 className='text-sm font-medium'>{t('Output')}</h3>
                <div className='flex gap-2'>
                  <Badge variant='outline'>
                    {usageExportFormatLabel(template.mode)}
                  </Badge>
                  <Badge variant='secondary'>
                    {template.data_source === 'quota' &&
                    template.mode === 'detail'
                      ? t('One row per hourly aggregate')
                      : t(MODE_LABELS[template.mode])}
                  </Badge>
                </div>
              </div>
              {(template.mode !== 'summary' ||
                template.data_source === 'quota') && (
                <details>
                  <summary className='cursor-pointer text-sm'>
                    {t('Export columns')} · {template.columns.length}
                  </summary>
                  <div className='mt-2 flex max-h-40 flex-wrap gap-1.5 overflow-y-auto'>
                    {template.columns.map((key) => (
                      <Badge key={key} variant='outline'>
                        {t(
                          props.capabilities.columns.find(
                            (column) => column.key === key
                          )?.label ?? key
                        )}
                      </Badge>
                    ))}
                  </div>
                </details>
              )}
              {template.mode !== 'detail' && (
                <div className='space-y-2'>
                  <p className='text-muted-foreground text-xs'>
                    {t('Group by')}
                  </p>
                  <div className='flex flex-wrap gap-1.5'>
                    {template.summary_dims.map((key) => (
                      <Badge key={key} variant='outline'>
                        {t(FIELD_LABELS[key] ?? key)}
                      </Badge>
                    ))}
                  </div>
                  <p className='text-muted-foreground text-xs'>
                    {template.columns.includes('quota')
                      ? t(
                          'Summary includes request counts, tokens, quota, and cost.'
                        )
                      : t('Summary includes request counts, tokens, and cost.')}
                  </p>
                </div>
              )}
            </section>
          )}
        </fieldset>
      </div>
      <SheetFooter className='shrink-0 border-t px-5 sm:px-6'>
        <div className='flex w-full flex-wrap items-center justify-between gap-3'>
          <div className='text-muted-foreground text-xs' aria-live='polite'>
            {props.dataSource === 'usage' &&
              ready &&
              estimatePayload === serialized &&
              estimate.data?.available &&
              t(
                hasRowFilter
                  ? 'At most {{rows}} rows before anomaly filtering'
                  : 'Scans about {{rows}} rows',
                {
                  rows: `${estimate.data.rows.toLocaleString()}${estimate.data.capped ? '+' : ''}`,
                }
              )}
          </div>
          <div className='flex gap-2'>
            <Button
              type='button'
              variant='outline'
              disabled={create.isPending}
              onClick={props.onClose}
            >
              {t('Cancel')}
            </Button>
            <Button type='submit' disabled={!ready || create.isPending}>
              {create.isPending ? t('Loading...') : t('Start Export')}
            </Button>
          </div>
        </div>
      </SheetFooter>
    </form>
  )
}
