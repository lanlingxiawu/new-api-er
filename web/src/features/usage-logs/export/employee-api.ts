import { api } from '@/lib/api'
import { createServerError } from '@/lib/server-error-message'

import type {
  ExportColumn,
  ExportFormat,
  ExportMode,
  SummaryDimension,
} from './types'

export const EMPLOYEE_EXPORT_BASE = '/api/user/employee/export'
export const EMPLOYEE_TEMPLATE_BASE = '/api/admin/employee-export/templates'

export type EmployeeExportDataSource = 'usage' | 'quota'

export interface EmployeeExportTemplate {
  id: number
  /** What employees submit: a builtin ID ("builtin:...") or the custom row ID. */
  key: string
  /** Builtin templates reuse the admin reconciliation templates and are read-only. */
  builtin: boolean
  name: string
  enabled: boolean
  data_source: EmployeeExportDataSource
  version: number
  columns: string[]
  format: ExportFormat
  mode: ExportMode
  summary_dims: SummaryDimension[]
  options: { csv_bom: boolean; header: boolean; timezone: string }
  allowed_filters: string[]
}

export interface EmployeeExportCapabilities {
  enabled: boolean
  templates: EmployeeExportTemplate[]
  columns: { key: string; label: string }[]
  max_range_sec: number
  max_customers: number
  anomaly_kinds: string[]
  quota_per_unit: number
  max_filter_values: number
}

export interface EmployeeExportCatalog {
  columns: ExportColumn[]
  default_columns: string[]
  max_columns: number
  summary_dimensions?: SummaryDimension[]
}

export function getEmployeeExportColumns(
  dataSource: EmployeeExportDataSource = 'usage'
) {
  const query = dataSource === 'usage' ? '' : `?data_source=${dataSource}`
  return exportRequest<EmployeeExportCatalog>(
    'get',
    `/api/admin/employee-export/columns${query}`
  )
}

/**
 * Preserve response metadata for localized errors and status-aware query retries.
 * Query/mutation handlers own error presentation; imperative callers must handle it.
 */
export async function exportRequest<T>(
  method: 'get' | 'post' | 'put' | 'delete',
  url: string,
  data?: unknown,
  options?: { quiet?: boolean }
): Promise<T> {
  const response = await api.request<{
    success: boolean
    message: string
    data: T
  }>({
    method,
    url,
    data,
    skipErrorHandler: options?.quiet,
    skipBusinessError: options?.quiet,
  })
  if (!response.data.success) throw createServerError(response.data)
  return response.data.data
}

export async function getEmployeeTemplates(
  dataSource: EmployeeExportDataSource = 'usage'
): Promise<{
  builtin: EmployeeExportTemplate[]
  custom: EmployeeExportTemplate[]
}> {
  const custom: EmployeeExportTemplate[] = []
  let builtin: EmployeeExportTemplate[] = []
  let cursor = 0
  do {
    const page = await exportRequest<{
      items: EmployeeExportTemplate[]
      builtin: EmployeeExportTemplate[]
      next_cursor: number
    }>(
      'get',
      `${EMPLOYEE_TEMPLATE_BASE}?cursor=${cursor}&data_source=${dataSource}`
    )
    custom.push(...page.items)
    builtin = page.builtin
    cursor = page.next_cursor
  } while (cursor > 0)
  return { builtin, custom }
}

/** Builtin names are English source strings; custom names are shown as typed by the administrator. */
export function employeeTemplateName(
  template: { name: string; builtin?: boolean; key?: string },
  t: (key: string) => string
) {
  const builtin = template.builtin ?? template.key?.startsWith('builtin:')
  return builtin ? t(template.name) : template.name
}
