import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { FileText, Plus } from 'lucide-react'
import { useId, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Combobox } from '@/components/ui/combobox'
import {
  Dialog,
  DialogContent,
  DialogHeader,
  DialogTitle,
  DialogFooter,
} from '@/components/ui/dialog'
import {
  Empty,
  EmptyHeader,
  EmptyTitle,
  EmptyDescription,
} from '@/components/ui/empty'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import {
  Sheet,
  SheetContent,
  SheetHeader,
  SheetTitle,
  SheetFooter,
} from '@/components/ui/sheet'
import { Switch } from '@/components/ui/switch'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { handleServerError } from '@/lib/handle-server-error'

import {
  EMPLOYEE_TEMPLATE_BASE,
  employeeTemplateName,
  exportRequest,
  getEmployeeTemplates,
  getEmployeeExportColumns,
  type EmployeeExportCatalog,
  type EmployeeExportDataSource,
  type EmployeeExportTemplate,
} from '../employee-api'
import { TROUBLESHOOTING_FILTERS } from '../employee-filters'
import {
  usageExportFormatLabel,
  type ExportMode,
  type SummaryDimension,
} from '../types'
import { ColumnPicker } from './column-picker'

const DIMENSIONS: { value: SummaryDimension; label: string }[] = [
  { value: 'date', label: 'Date' },
  { value: 'username', label: 'User' },
  { value: 'model_name', label: 'Model' },
  { value: 'token_name', label: 'Token' },
  { value: 'group', label: 'Group' },
]
const FILTERS = [
  ...DIMENSIONS.filter((item) =>
    ['model_name', 'token_name', 'group'].includes(item.value)
  ),
  ...TROUBLESHOOTING_FILTERS,
]
const QUOTA_FILTERS = [
  { value: 'model_name', label: 'Model' },
  { value: 'use_group', label: 'Group' },
  { value: 'channel_id', label: 'Channel ID' },
]
const QUOTA_DIMENSION_LABELS: Record<string, string> = {
  date: 'Date',
  token_name: 'Token',
  channel_name: 'Channel',
  model_name: 'Model',
}
const MODE_LABELS = {
  detail: 'One row per log',
  summary: 'Aggregated summary',
  both: 'Detail + summary',
}

function quotaDimensionAvailable(
  dim: SummaryDimension,
  columns: string[]
): boolean {
  switch (dim) {
    case 'date':
      return columns.includes('hour') || columns.includes('created_at')
    case 'token_name':
      return columns.includes('token_id') || columns.includes('token_name')
    case 'channel_name':
      return columns.includes('channel_id') || columns.includes('channel_name')
    case 'model_name':
      return columns.includes('model_name')
    default:
      return false
  }
}

export function EmployeeTemplateManager(props: {
  initialSource?: EmployeeExportDataSource
}) {
  const { t } = useTranslation()
  const client = useQueryClient()
  const [open, setOpen] = useState(false)
  const [dataSource, setDataSource] = useState<EmployeeExportDataSource>(
    props.initialSource ?? 'usage'
  )
  const [search, setSearch] = useState('')
  const [editing, setEditing] = useState<EmployeeExportTemplate>()
  const [deleting, setDeleting] = useState<EmployeeExportTemplate>()
  const templates = useQuery({
    queryKey: ['employee-export-templates', dataSource],
    queryFn: () => getEmployeeTemplates(dataSource),
    enabled: open,
  })
  const catalog = useQuery({
    queryKey: ['employee-export-columns', dataSource],
    queryFn: () => getEmployeeExportColumns(dataSource),
    enabled: open,
  })
  const matches = (tpl: EmployeeExportTemplate) =>
    employeeTemplateName(tpl, t).toLowerCase().includes(search.toLowerCase())
  const builtin = templates.data?.builtin.filter(matches) ?? []
  const custom = templates.data?.custom.filter(matches) ?? []
  const remove = useMutation({
    mutationFn: () =>
      exportRequest(
        'delete',
        `${EMPLOYEE_TEMPLATE_BASE}/${deleting?.id}?data_source=${deleting?.data_source ?? dataSource}`
      ),
    onSuccess: () => {
      setDeleting(undefined)
      void client.invalidateQueries({ queryKey: ['employee-export-templates'] })
    },
    onError: (error) => {
      handleServerError(error)
      void client.invalidateQueries({
        queryKey: ['employee-export-templates'],
      })
    },
  })
  return (
    <>
      <Button
        variant='outline'
        onClick={() => {
          setDataSource(props.initialSource ?? 'usage')
          setOpen(true)
        }}
      >
        <FileText />
        {t('Employee export templates')}
      </Button>
      <Dialog open={open && !editing && !deleting} onOpenChange={setOpen}>
        <DialogContent className='max-h-[90vh] overflow-y-auto sm:max-w-3xl'>
          <DialogHeader>
            <DialogTitle>{t('Employee export templates')}</DialogTitle>
          </DialogHeader>
          <ToggleGroup
            value={[dataSource]}
            variant='outline'
            size='sm'
            aria-label={t('Data source')}
            onValueChange={(value) => {
              const next = value.find((item) => item !== dataSource)
              if (next === 'usage' || next === 'quota') setDataSource(next)
            }}
          >
            <ToggleGroupItem value='usage'>{t('Usage Logs')}</ToggleGroupItem>
            <ToggleGroupItem value='quota'>{t('Quota Data')}</ToggleGroupItem>
          </ToggleGroup>
          <div className='flex gap-2'>
            <Input
              value={search}
              onChange={(event) => setSearch(event.target.value)}
              placeholder={t('Search')}
            />
            <Button
              disabled={!catalog.data}
              onClick={() =>
                setEditing({
                  id: 0,
                  key: '',
                  builtin: false,
                  name: '',
                  enabled: true,
                  data_source: dataSource,
                  version: 0,
                  format: 'csv_gz',
                  mode: 'detail',
                  columns: catalog.data?.default_columns ?? [],
                  summary_dims: dataSource === 'quota' ? [] : ['date'],
                  options: {
                    csv_bom: true,
                    header: true,
                    timezone: Intl.DateTimeFormat().resolvedOptions().timeZone,
                  },
                  allowed_filters:
                    dataSource === 'quota'
                      ? ['model_name', 'use_group']
                      : ['model_name', 'token_name', 'group'],
                })
              }
            >
              <Plus />
              {t('Add')}
            </Button>
          </div>
          {templates.isLoading && <p>{t('Loading...')}</p>}
          {(templates.isError || catalog.isError) && (
            <Button
              variant='outline'
              onClick={() => {
                void templates.refetch()
                void catalog.refetch()
              }}
            >
              {t('Retry')}
            </Button>
          )}
          {templates.data && dataSource === 'usage' && (
            <section className='space-y-2'>
              <h3 className='text-sm font-medium'>{t('Built-in templates')}</h3>
              {builtin.map((tpl) => (
                <div
                  key={tpl.key}
                  className='flex items-center justify-between gap-2 rounded-md border p-3'
                >
                  <div className='min-w-0 flex-1'>
                    <p
                      className='truncate font-medium'
                      title={employeeTemplateName(tpl, t)}
                    >
                      {employeeTemplateName(tpl, t)}
                    </p>
                    <div className='mt-1 flex flex-wrap items-center gap-1.5'>
                      <Badge variant='secondary'>{t('Built-in')}</Badge>
                      <span className='text-muted-foreground text-xs'>
                        {usageExportFormatLabel(tpl.mode)} ·{' '}
                        {tpl.data_source === 'quota'
                          ? t('One row per hourly aggregate')
                          : t(MODE_LABELS[tpl.mode])}
                      </span>
                    </div>
                  </div>
                </div>
              ))}
            </section>
          )}
          {templates.data && (
            <section className='space-y-2'>
              <h3 className='text-sm font-medium'>{t('Custom templates')}</h3>
              {custom.map((tpl) => (
                <div
                  key={tpl.id}
                  className='flex items-center justify-between gap-2 rounded-md border p-3'
                >
                  <div className='min-w-0 flex-1'>
                    <p className='truncate font-medium' title={tpl.name}>
                      {tpl.name}
                    </p>
                    <div className='mt-1 flex flex-wrap items-center gap-1.5'>
                      <Badge variant={tpl.enabled ? 'secondary' : 'outline'}>
                        {tpl.enabled ? t('Enabled') : t('Disabled')}
                      </Badge>
                      <span className='text-muted-foreground text-xs'>
                        {usageExportFormatLabel(tpl.mode)} ·{' '}
                        {tpl.data_source === 'quota'
                          ? t('One row per hourly aggregate')
                          : t(MODE_LABELS[tpl.mode])}
                      </span>
                    </div>
                  </div>
                  <div className='flex shrink-0 gap-2'>
                    <Button
                      variant='outline'
                      size='sm'
                      disabled={!catalog.data}
                      onClick={() => setEditing(tpl)}
                    >
                      {t('Edit')}
                    </Button>
                    <Button
                      variant='outline'
                      size='sm'
                      onClick={() => setDeleting(tpl)}
                    >
                      {t('Delete')}
                    </Button>
                  </div>
                </div>
              ))}
              {templates.data.custom.length === 0 && (
                <Empty>
                  <EmptyHeader>
                    <EmptyTitle>{t('No custom templates yet')}</EmptyTitle>
                    <EmptyDescription>
                      {dataSource === 'quota'
                        ? t(
                            'Add a template to let employees export quota data.'
                          )
                        : t(
                            'Add a template when employees need fields beyond the built-in reconciliation templates.'
                          )}
                    </EmptyDescription>
                  </EmptyHeader>
                </Empty>
              )}
              {templates.data.custom.length > 0 && custom.length === 0 && (
                <p className='text-muted-foreground py-6 text-center text-sm'>
                  {t('No results found')}
                </p>
              )}
            </section>
          )}
        </DialogContent>
      </Dialog>
      {editing && catalog.data && (
        <EmployeeTemplateEditor
          key={`${editing.id}:${editing.version}`}
          template={editing}
          columns={catalog.data.columns}
          maxColumns={catalog.data.max_columns}
          summaryDimensions={catalog.data.summary_dimensions}
          onClose={() => setEditing(undefined)}
        />
      )}
      <Dialog
        open={Boolean(deleting)}
        onOpenChange={(value) => {
          if (!value) setDeleting(undefined)
        }}
      >
        <DialogContent>
          <DialogHeader>
            <DialogTitle>{t('Delete template')}</DialogTitle>
          </DialogHeader>
          <p className='truncate font-medium' title={deleting?.name}>
            {deleting?.name}
          </p>
          <p className='text-muted-foreground text-sm'>
            {t(
              'Employees can no longer use this template. Unfinished exports and download links that use it will stop working.'
            )}
          </p>
          <DialogFooter>
            <Button variant='outline' onClick={() => setDeleting(undefined)}>
              {t('Cancel')}
            </Button>
            <Button
              variant='destructive'
              disabled={remove.isPending}
              onClick={() => remove.mutate()}
            >
              {t('Delete')}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </>
  )
}

function EmployeeTemplateEditor(props: {
  template: EmployeeExportTemplate
  columns: EmployeeExportCatalog['columns']
  maxColumns: number
  summaryDimensions?: EmployeeExportCatalog['summary_dimensions']
  onClose: () => void
}) {
  const { t } = useTranslation()
  const client = useQueryClient()
  const id = useId()
  const [draft, setDraft] = useState(props.template)
  const quota = draft.data_source === 'quota'
  const dimensions = quota
    ? (props.summaryDimensions ?? []).map((value) => ({
        value,
        label: QUOTA_DIMENSION_LABELS[value] ?? value,
      }))
    : DIMENSIONS
  const save = useMutation({
    mutationFn: () =>
      exportRequest(
        draft.id ? 'put' : 'post',
        draft.id
          ? `${EMPLOYEE_TEMPLATE_BASE}/${draft.id}`
          : EMPLOYEE_TEMPLATE_BASE,
        draft
      ),
    onSuccess: () => {
      void client.invalidateQueries({ queryKey: ['employee-export-templates'] })
      toast.success(t('Template saved'))
      props.onClose()
    },
    onError: (error) => {
      handleServerError(error)
      void client.invalidateQueries({
        queryKey: ['employee-export-templates'],
      })
    },
  })
  return (
    <Sheet
      open
      onOpenChange={(value) => {
        if (!value) props.onClose()
      }}
    >
      <SheetContent
        side='right'
        className='flex w-full flex-col gap-0 sm:max-w-3xl'
      >
        <SheetHeader>
          <SheetTitle>
            {draft.id ? t('Edit export template') : t('New export template')}
          </SheetTitle>
        </SheetHeader>
        <div className='min-h-0 flex-1 overflow-y-auto px-4 py-2'>
          <fieldset disabled={save.isPending} className='space-y-4'>
            <div className='space-y-1'>
              <Label htmlFor={`${id}-name`}>{t('Template name')}</Label>
              <Input
                id={`${id}-name`}
                maxLength={64}
                value={draft.name}
                onChange={(event) =>
                  setDraft({ ...draft, name: event.target.value })
                }
              />
            </div>
            <Label className='flex items-center gap-2'>
              <Switch
                checked={draft.enabled}
                onCheckedChange={(enabled) => setDraft({ ...draft, enabled })}
              />
              {t('Enabled')}
            </Label>
            <div className='grid gap-3 sm:grid-cols-2'>
              <div>
                <Label htmlFor={`${id}-format`}>{t('Format')}</Label>
                <p className='text-sm'>{usageExportFormatLabel(draft.mode)}</p>
              </div>
              <div>
                <Label htmlFor={`${id}-mode`}>{t('Output')}</Label>
                <Combobox
                  id={`${id}-mode`}
                  options={[
                    { value: 'detail', label: t('One row per log') },
                    { value: 'summary', label: t('Aggregated summary') },
                    { value: 'both', label: t('Detail + summary') },
                  ]}
                  value={draft.mode}
                  onValueChange={(mode) => {
                    if (!mode) return
                    const nextMode = mode as ExportMode
                    let format = draft.format
                    if (quota) {
                      format = nextMode === 'summary' ? 'xlsx' : 'csv_gz'
                    }
                    setDraft({
                      ...draft,
                      mode: nextMode,
                      format,
                      summary_dims:
                        nextMode === 'detail' ? [] : draft.summary_dims,
                    })
                  }}
                />
              </div>
            </div>
            {draft.mode !== 'detail' && (
              <section className='space-y-2'>
                <h3 className='text-sm font-medium'>{t('Group by')}</h3>
                <div className='flex flex-wrap gap-3'>
                  {dimensions.map((dim) => (
                    <Label key={dim.value} className='flex items-center gap-2'>
                      <Checkbox
                        checked={draft.summary_dims?.includes(dim.value)}
                        disabled={
                          quota &&
                          !quotaDimensionAvailable(dim.value, draft.columns)
                        }
                        onCheckedChange={(checked) =>
                          setDraft({
                            ...draft,
                            summary_dims: checked
                              ? [...draft.summary_dims, dim.value]
                              : draft.summary_dims.filter(
                                  (value) => value !== dim.value
                                ),
                          })
                        }
                      />
                      {t(dim.label)}
                    </Label>
                  ))}
                </div>
                {/* Same switch as the Quota export column: the summary follows the template. */}
                <Label className='flex items-center gap-2'>
                  <Checkbox
                    checked={draft.columns.includes('quota')}
                    onCheckedChange={(checked) =>
                      setDraft({
                        ...draft,
                        columns: checked
                          ? [...draft.columns, 'quota']
                          : draft.columns.filter((key) => key !== 'quota'),
                      })
                    }
                  />
                  {t('Include quota in summary')}
                </Label>
                <p className='text-muted-foreground text-xs'>
                  {draft.columns.includes('quota')
                    ? t(
                        'Summary includes request counts, tokens, quota, and cost.'
                      )
                    : t('Summary includes request counts, tokens, and cost.')}
                </p>
              </section>
            )}
            <Label>{t('Allowed export filters')}</Label>
            <div className='flex flex-wrap gap-3'>
              {(quota ? QUOTA_FILTERS : FILTERS).map((filter) => (
                <Label key={filter.value} className='flex items-center gap-2'>
                  <Checkbox
                    checked={draft.allowed_filters?.includes(filter.value)}
                    onCheckedChange={(checked) =>
                      setDraft({
                        ...draft,
                        allowed_filters: checked
                          ? [...draft.allowed_filters, filter.value]
                          : draft.allowed_filters.filter(
                              (value) => value !== filter.value
                            ),
                      })
                    }
                  />
                  {t(filter.label)}
                </Label>
              ))}
            </div>
            <div className='space-y-1'>
              <Label htmlFor={`${id}-timezone`}>{t('Timezone')}</Label>
              <Input
                id={`${id}-timezone`}
                value={draft.options.timezone}
                onChange={(event) =>
                  setDraft({
                    ...draft,
                    options: { ...draft.options, timezone: event.target.value },
                  })
                }
              />
            </div>
            <div className='flex gap-4'>
              {(['header', 'csv_bom'] as const)
                .filter(
                  (field) => field !== 'csv_bom' || draft.mode !== 'summary'
                )
                .map((field) => (
                  <Label key={field} className='flex items-center gap-2'>
                    <Checkbox
                      checked={draft.options[field]}
                      onCheckedChange={(checked) =>
                        setDraft({
                          ...draft,
                          options: {
                            ...draft.options,
                            [field]: Boolean(checked),
                          },
                        })
                      }
                    />
                    {field === 'header' ? t('Include headers') : t('CSV BOM')}
                  </Label>
                ))}
            </div>
            {(draft.mode !== 'summary' || quota) && (
              <section className='space-y-2'>
                <h3 className='text-sm font-medium'>{t('Export columns')}</h3>
                <ColumnPicker
                  columns={props.columns}
                  selected={draft.columns}
                  maxColumns={props.maxColumns}
                  onChange={(columns) =>
                    setDraft({
                      ...draft,
                      columns,
                      summary_dims: quota
                        ? draft.summary_dims.filter((dim) =>
                            quotaDimensionAvailable(dim, columns)
                          )
                        : draft.summary_dims,
                    })
                  }
                />
              </section>
            )}
          </fieldset>
        </div>
        <SheetFooter className='shrink-0 border-t'>
          <div className='flex justify-end gap-2'>
            <Button
              variant='outline'
              disabled={save.isPending}
              onClick={props.onClose}
            >
              {t('Cancel')}
            </Button>
            <Button
              disabled={
                save.isPending ||
                !draft.name.trim() ||
                !draft.columns.length ||
                (draft.mode !== 'detail' && !draft.summary_dims.length)
              }
              onClick={() => save.mutate()}
            >
              {save.isPending ? t('Saving...') : t('Save')}
            </Button>
          </div>
        </SheetFooter>
      </SheetContent>
    </Sheet>
  )
}
