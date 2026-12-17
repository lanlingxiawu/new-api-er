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
import { api } from '@/lib/api'

import type {
  BusinessStatsCircuitBreakerStatusResponse,
  ConfirmPaymentComplianceResponse,
  DatabasePoolRuntimeStatusResponse,
  DeleteLogsResponse,
  FetchUpstreamRatiosRequest,
  LedgerPipelineStatusResponse,
  RelayLogPipelineStatusResponse,
  RelayLogReplayStartResponse,
  RelayErrorPresetsResponse,
  RelayErrorPreviewRequest,
  RelayErrorPreviewResponse,
  LogCleanupTask,
  SystemOptionsResponse,
  SystemTaskListResponse,
  SystemTaskFilters,
  SystemTaskResponse,
  UpdateOptionRequest,
  UpdateOptionGroupRequest,
  UpdateOptionGroupResponse,
  UpdateOptionResponse,
  UpdatePasskeyDomainsRequest,
  UpdatePasskeyDomainsResponse,
  UpstreamChannelsResponse,
  UpstreamRatiosResponse,
  PriceMonitorApplyPriceItem,
  PriceMonitorApplyPriceResponse,
  PriceMonitorChannelCostsResponse,
  PriceMonitorCostRatioResponse,
  PriceMonitorResultsResponse,
  PriceMonitorStatusResponse,
} from './types'

export async function getScopedSystemOptions(scope: string) {
  const res = await api.get<SystemOptionsResponse>('/api/option/', {
    params: { scope },
  })
  return res.data
}

export async function getPriceMonitorStatus() {
  const res = await api.get<PriceMonitorStatusResponse>(
    '/api/price_monitor/status',
    { disableDuplicate: true }
  )
  return res.data
}

export async function getPriceMonitorResults(params: {
  model?: string
  source_keys?: string
  comparison?: string
  page: number
  page_size: number
}) {
  const res = await api.get<PriceMonitorResultsResponse>(
    '/api/price_monitor/results',
    { params, disableDuplicate: true }
  )
  return res.data
}

export async function applyPriceMonitorPrice(request: {
  checked_at: number
  pricing_version: number
  items: PriceMonitorApplyPriceItem[]
  /** 明知低于保本下限仍要提交（亏损引流等刻意定价）。服务端会记审计。 */
  force?: boolean
}) {
  // 失败提示由调用方统一给出：低于保本下限时要留在弹窗里让管理员确认，
  // 不能再被全局拦截器弹一次 toast。
  const res = await api.post<PriceMonitorApplyPriceResponse>(
    '/api/price_monitor/apply_price',
    request,
    { skipBusinessError: true, skipErrorHandler: true }
  )
  return res.data
}

export async function getPriceMonitorChannelCosts() {
  const res = await api.get<PriceMonitorChannelCostsResponse>(
    '/api/price_monitor/channels',
    { disableDuplicate: true }
  )
  return res.data
}

export async function updatePriceMonitorCostRatio(
  channelId: number,
  costRatio: number,
  source: 'manual' | 'upstream' = 'manual'
) {
  const res = await api.put<PriceMonitorCostRatioResponse>(
    `/api/price_monitor/channels/${channelId}/cost_ratio`,
    { cost_ratio: costRatio, source }
  )
  return res.data
}

export async function runPriceMonitor() {
  const res = await api.post<UpdateOptionResponse>('/api/price_monitor/run', {})
  return res.data
}

export type PriceMonitorSettingsRequest = {
  enabled: boolean
  channel_cost_monitor_enabled: boolean
  interval_minutes: number
  timeout_seconds: number
  include_models_dev: boolean
  model_whitelist: string
  custom_endpoints: Record<string, string>
  upstream_log_queries_per_host: number
  upstream_ratio_refresh_hours: number
  upstream_ratio_max_age_days: number
}

export async function updatePriceMonitorSettings(
  request: PriceMonitorSettingsRequest
) {
  const res = await api.put<UpdateOptionResponse>(
    '/api/price_monitor/settings',
    request
  )
  return res.data
}

export async function updateSystemOption(request: UpdateOptionRequest) {
  const res = await api.put<UpdateOptionResponse>('/api/option/', request)
  return res.data
}

export async function updateSystemOptionGroup(
  request: UpdateOptionGroupRequest
) {
  const res = await api.put<UpdateOptionGroupResponse>(
    '/api/option/group',
    request
  )
  return res.data
}

export async function getDatabasePoolRuntimeStatus() {
  const res = await api.get<DatabasePoolRuntimeStatusResponse>(
    '/api/option/db-pool/stats',
    { disableDuplicate: true }
  )
  return res.data
}

export async function getBusinessStatsCircuitBreakerStatus() {
  const res = await api.get<BusinessStatsCircuitBreakerStatusResponse>(
    '/api/option/business-stats-circuit-breaker/status',
    { disableDuplicate: true }
  )
  return res.data
}

export async function getLedgerPipelineStatus() {
  const res = await api.get<LedgerPipelineStatusResponse>(
    '/api/admin/system/ledger-pipeline/status',
    { disableDuplicate: true }
  )
  return res.data
}

export async function getRelayLogPipelineStatus() {
  const res = await api.get<RelayLogPipelineStatusResponse>(
    '/api/admin/system/relay-log-pipeline/status',
    { disableDuplicate: true }
  )
  return res.data
}

export async function startRelayLogFallbackReplay() {
  const res = await api.post<RelayLogReplayStartResponse>(
    '/api/admin/system/relay-log-pipeline/replay',
    {}
  )
  return res.data
}

export async function updatePasskeyDomains(
  request: UpdatePasskeyDomainsRequest
) {
  const res = await api.put<UpdatePasskeyDomainsResponse>(
    '/api/option/passkey/domains',
    request,
    {
      validateStatus: (status) =>
        (status >= 200 && status < 300) || status === 409,
    }
  )
  return res.data
}

export async function confirmPaymentCompliance() {
  const res = await api.post<ConfirmPaymentComplianceResponse>(
    '/api/option/payment_compliance',
    { confirmed: true }
  )
  return res.data
}

export async function startLogCleanupTask(
  targetTimestamp: number,
  scope: 'usage' | 'audit' = 'usage'
) {
  const res = await api.post<SystemTaskResponse<LogCleanupTask>>(
    '/api/system-task/log-cleanup',
    null,
    {
      params:
        scope === 'audit'
          ? {
              scope,
              target_timestamp: 0,
              audit_target_timestamp: targetTimestamp,
            }
          : { target_timestamp: targetTimestamp },
    }
  )
  return res.data
}

export async function getCurrentLogCleanupTask() {
  const res = await api.get<SystemTaskResponse<LogCleanupTask | null>>(
    '/api/system-task/current',
    {
      params: { type: 'log_cleanup' },
    }
  )
  return res.data
}

export async function getSystemTask(taskId: string) {
  const res = await api.get<SystemTaskResponse<LogCleanupTask>>(
    `/api/system-task/${taskId}`
  )
  return res.data
}

export async function listSystemTasks(
  limit = 20,
  filters: SystemTaskFilters = {}
) {
  const res = await api.get<SystemTaskListResponse>('/api/system-task/list', {
    params: { limit, ...filters },
  })
  return res.data
}

export async function clearAllRequestLogs() {
  const res = await api.delete<DeleteLogsResponse>('/api/request-log/all')
  return res.data
}

export async function resetModelRatios() {
  const res = await api.post<UpdateOptionResponse>(
    '/api/option/rest_model_ratio'
  )
  return res.data
}

export async function getUpstreamChannels() {
  const res = await api.get<UpstreamChannelsResponse>(
    '/api/ratio_sync/channels'
  )
  return res.data
}

export async function fetchUpstreamRatios(request: FetchUpstreamRatiosRequest) {
  const res = await api.post<UpstreamRatiosResponse>(
    '/api/ratio_sync/fetch',
    request
  )
  return res.data
}

export async function previewRelayErrorDisplay(
  request: RelayErrorPreviewRequest
) {
  const res = await api.post<RelayErrorPreviewResponse>(
    '/api/option/relay-error-display/preview',
    request
  )
  return res.data
}

export async function getRelayErrorDisplayPresets(scope: string, lang: string) {
  const res = await api.get<RelayErrorPresetsResponse>(
    '/api/option/relay-error-display/presets',
    { params: { scope, lang } }
  )
  return res.data
}
