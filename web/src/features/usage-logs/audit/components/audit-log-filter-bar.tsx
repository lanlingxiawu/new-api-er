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
import type { Table } from '@tanstack/react-table'
import type { ReactNode } from 'react'

import { CompactDateTimeRangePicker } from '../../components/compact-date-time-range-picker'
import {
  LogsFilterField,
  LogsFilterToolbar,
} from '../../components/logs-filter-toolbar'
import type { AuditFilters, AuditRecord } from '../api'
import {
  AuditAdvancedFilterFields,
  AuditPrimaryFilterFields,
} from './audit-filter-fields'

export function AuditLogFilterBar(props: {
  actionEnd?: ReactNode
  table: Table<AuditRecord>
  filters: AuditFilters
  baseline: AuditFilters
  applied: AuditFilters
  canReadSecurity?: boolean
  onChange: (patch: Partial<AuditFilters>) => void
  scope: 'all' | 'self'
  viewerRole: number
  accessOnly?: boolean
  tokenScope: string
  defaultTokenScope: string
  currentTokenRef?: string
  onTokenScopeChange: (value: string) => void
  isFetching: boolean
  onSearch: () => void
  onReset: () => void
}) {
  const dateFilter = (
    <LogsFilterField wide>
      <CompactDateTimeRangePicker
        maxRangeSec={30 * 86400}
        start={
          props.filters.start_timestamp === undefined
            ? undefined
            : new Date(props.filters.start_timestamp * 1000)
        }
        end={
          props.filters.end_timestamp === undefined
            ? undefined
            : new Date(props.filters.end_timestamp * 1000)
        }
        onChange={({ start, end }) =>
          props.onChange({
            start_timestamp: start
              ? Math.floor(start.getTime() / 1000)
              : undefined,
            end_timestamp: end ? Math.floor(end.getTime() / 1000) : undefined,
          })
        }
      />
    </LogsFilterField>
  )
  const mainFilters = <AuditPrimaryFilterFields {...props} />
  const advancedFilters = <AuditAdvancedFilterFields {...props} />
  const advancedCount = [
    props.scope === 'all' && !props.accessOnly && props.filters.token_ref,
    props.filters.request_id,
    props.scope === 'all' && props.filters.username,
    props.filters.ip,
    props.scope === 'all' && props.filters.actor_type,
    props.filters.auth_method,
    props.scope === 'all' && props.filters.route,
    props.scope === 'all' && props.filters.route_missing,
    props.canReadSecurity && props.filters.ip_risk,
  ].filter(Boolean).length
  const filterCount =
    advancedCount +
    [
      props.filters.success,
      props.filters.category,
      props.tokenScope !== props.defaultTokenScope,
    ].filter(Boolean).length
  const hasFilters =
    filterCount > 0 ||
    props.filters.start_timestamp !== props.baseline.start_timestamp ||
    props.filters.end_timestamp !== props.baseline.end_timestamp
  return (
    <LogsFilterToolbar
      compactMobile
      actionEnd={props.actionEnd}
      table={props.table}
      primaryFilters={
        <>
          {dateFilter}
          {mainFilters}
        </>
      }
      advancedFilters={advancedFilters}
      mobilePinnedFilters={dateFilter}
      mobileFilters={
        <>
          {mainFilters}
          {advancedFilters}
        </>
      }
      mobileFilterCount={filterCount}
      advancedFilterCount={advancedCount}
      hasActiveFilters={hasFilters}
      hasAdvancedActiveFilters={advancedCount > 0}
      searchLoading={props.isFetching}
      onSearch={props.onSearch}
      onReset={props.onReset}
    />
  )
}
