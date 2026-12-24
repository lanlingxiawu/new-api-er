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
/**
 * Type definitions for usage logs
 */
import type { RequestRuleTrace } from '@/features/pricing/lib/billing-expr'
import type { PolicyEvent } from '@/features/system-settings/request-policies/api'
import type { LocalizedTextValue } from '@/lib/localized-text'

export interface UsageLog {
  [key: string]: unknown
  id: number
  user_id: number
  username?: string
  token_name?: string
  model_name: string
  channel: number
  channel_name?: string
  group?: string
  request_id?: string
  upstream_request_id?: string
  quota: number
  prompt_tokens: number
  completion_tokens: number
  use_time?: number
  is_stream?: boolean
  other?: string | LogOtherData
  created_at: number
  code?: number
  type?: number
  status?: number
  content?: string
  replaced_content?: string
  prompt?: string
  fail_reason?: string
}

// ============================================================================
// Upstream Log Query (admin only)
// ============================================================================

/** Filters mirror the standard log query semantics; empty fields are omitted. */
export interface UpstreamLogFilters {
  type?: number
  username?: string
  token_name?: string
  model_name?: string
  start_timestamp?: number
  end_timestamp?: number
  channel?: number
  group?: string
  request_id?: string
  upstream_request_id?: string
}

export interface UpstreamLogQueryRequest {
  local_request_id?: string
  channel_id?: number
  key_index?: number
  page?: number
  page_size?: number
  filters?: UpstreamLogFilters
}

export interface UpstreamLogItem {
  id: number
  created_at: number
  type: number
  request_id: string
  upstream_request_id?: string
  model_name: string
  token_name?: string
  quota: number
  prompt_tokens: number
  completion_tokens: number
  use_time: number
  is_stream: boolean
  content?: string
  other?: Record<string, unknown>
  /** 上游账号自己的用户名，用于按用户名本地复核。 */
  username?: string
  /** 以下为上游视角的值，供上游详情复用本站日志详情的排版。 */
  channel?: number
  channel_name?: string
  group?: string
  ip?: string
}

export type UpstreamLogScope = 'exact' | 'filtered' | 'recent'

export interface UpstreamLogQueryData {
  source?: {
    request_id: string
    upstream_request_id: string
    /** False when the local log did not record which channel key was used. */
    key_index_from_log: boolean
  }
  channel: {
    id: number
    name: string
    type: number
    key_index: number
    is_multi_key: boolean
  }
  query: {
    filters: UpstreamLogFilters
    scope: UpstreamLogScope
    /**
     * True when an upstream account access token searched the account's whole history.
     * False means only a channel key's most recent logs were searched, so "no result"
     * does not mean the upstream no longer has the log.
     */
    checked_account: boolean
    page: number
    page_size: number
  }
  total: number
  items: UpstreamLogItem[]
  elapsed_ms: number
}

export interface UpstreamLogChannelOption {
  id: number
  name: string
  type: number
  is_multi_key: boolean
  key_count: number
  status: number
}

// ============================================================================
// Log Category Types
// ============================================================================

/**
 * Log category for different log types
 */
export type LogCategory = 'common' | 'drawing' | 'task'

export type LogsScope = 'admin' | 'employee' | 'self'

// ============================================================================
// Filter Types
// ============================================================================

/**
 * Common filters (shared across all log types)
 */
export interface CommonFilters {
  startTime?: Date
  endTime?: Date
  channel?: string
}

/**
 * Common logs specific filters
 */
export interface CommonLogFilters extends CommonFilters {
  model?: string
  token?: string
  group?: string
  username?: string
  customerUserId?: string
  requestId?: string
  upstreamRequestId?: string
}

/**
 * Drawing logs specific filters
 */
export interface DrawingLogFilters extends CommonFilters {
  mjId?: string
}

/**
 * Task logs specific filters
 */
export interface TaskLogFilters extends CommonFilters {
  taskId?: string
}

/**
 * Union type for all log filters
 */
export type LogFilters = CommonLogFilters | DrawingLogFilters | TaskLogFilters

// ============================================================================
// Common Logs Additional Types
// ============================================================================

/**
 * Parsed data from the 'other' field in usage logs
 */
export interface ChannelAffinityInfo {
  rule_name?: string
  selected_group?: string
  key_source?: string
  key_path?: string
  key_key?: string
  key_hint?: string
  key_fp?: string
  using_group?: string
}

export const USAGE_BILLING_PATH = {
  LOCAL: 'local',
  UPSTREAM: 'upstream',
  OPENAI: 'billing-usage-openai',
  OPENAI_ESTIMATED: 'billing-usage-openai-estimated',
  ANTHROPIC: 'billing-usage-anthropic',
  ANTHROPIC_ESTIMATED: 'billing-usage-anthropic-estimated',
  GEMINI: 'billing-usage-gemini',
  GEMINI_ESTIMATED: 'billing-usage-gemini-estimated',
} as const

export type UsageBillingPath =
  (typeof USAGE_BILLING_PATH)[keyof typeof USAGE_BILLING_PATH]

export interface ToolSurchargeItem {
  name: string
  count: number
  price: number
}

export interface UpstreamExchangeMark {
  get_conn_ms?: number
  conn_ms?: number
  wrote_ms?: number
  first_byte_ms?: number
  end_ms?: number
  wrote_ok?: boolean
  request_body_bytes?: number
}

/** One change a request processing plugin made, as the log owner sees it. */
export type RequestPluginRecordChange = {
  op: string
  path: string
  /** Set for move and copy: where the value came from. */
  from?: string
  /** The new value, when it is safe to show. */
  value?: unknown
  /** Otherwise the kind of value and its length. */
  type?: string
  length?: number
  /** The channel's own settings ran later and replaced this change. */
  overridden?: boolean
}

/**
 * What a plugin did with one attachment of the request. The record never
 * holds the file's name or content.
 */
export type RequestPluginRecordAttachment = {
  kind: string
  mime: string
  /** checked, truncated (only the first part was read) or unchecked. */
  status: string
  /** Why an unchecked attachment was left out, when known. */
  reason?: string
  /** The plugin replaced the attachment's text. */
  rewritten?: boolean
}

/** What one request processing plugin did to a request, public on the log. */
export type RequestPluginRecordEntry = {
  plugin: string
  name?: LocalizedTextValue
  stage: string
  changes?: RequestPluginRecordChange[]
  more_changes?: number
  headers?: {
    set?: string[]
    remove?: string[]
    /** Header names the channel's own settings replaced afterwards. */
    overridden?: string[]
  }
  reasoning_effort?: string
  media?: {
    index: number
    from: { mime: string; bytes: number }
    to: { mime: string; bytes: number }
    lossless?: boolean
  }[]
  findings?: { category: string; count: number }[]
  notice?: LocalizedTextValue
  rejected?: { code: string }
  /** How many parts of the answer a reply check masked. */
  masked?: number
  /** The plugin could not read the request body or the answer, so it did not run. */
  unchecked?: boolean
  /** With unchecked: the audio input of a Realtime session went unchecked. */
  audio?: boolean
  /** The attachments the plugin looked at, in request order. */
  attachments?: RequestPluginRecordAttachment[]
  more_attachments?: number
}

/** The record ends with a count of the entries left out, when it was cut. */
export type RequestPluginRecordItem =
  | RequestPluginRecordEntry
  | { truncated: number }

/** One request processing run as administrators see it. */
export type RequestPluginAdminStep = {
  instance: string
  name?: string
  plugin: string
  version?: string
  stage: string
  action?: string
  duration_ms?: number
  error?: string
  error_class?: string
  rule?: string
  findings?: { rule: string; category?: string; count: number }[]
}

export interface LogOtherData {
  stream_diagnostic_available?: boolean // 新流式流程的异常、拒绝或零输出日志可查看 Root 诊断；此标记不等于上游故障。
  stream_diagnostic_attempt?: number // 本条日志的中转尝试编号，历史记录缺省按 0 处理。
  /** 可公开的流式计费摘要，不含原始响应、底层原因或详细用量证据。 */
  stream_result?: {
    failed: boolean // 是否异常结束；与资金结算是否成功分开判断。
    client_gone: boolean // 下游取消/写入失败标记，具体终止分类由对应流式处理器生成。
    effective_content: boolean // 服务端已成功写出并刷新有效内容，不证明客户端应用已读取。
    confirmed_usage: boolean // 是否含上游确认的用量字段，显式 0 仍是确认字段。
    usage_source: 'none' | 'upstream' | 'estimated' | 'mixed' // 不计费、上游确认、估算或混合来源。
    settlement_state: 'pending' | 'settled' | 'released' | 'failed' | 'partial' // 待结算、完成、释放预扣、失败或部分提交。
    intended_quota?: number // 本次策略计划收取的额度；0 表示应退回预扣。历史日志可能没有该字段。
    reserved_quota?: number // 结算前实际预扣的额度，用于和计划收费对照。历史日志可能没有该字段。
  }
  admin_info?: {
    user_channel_routing?: {
      reason: string
      phase: string
      excluded_count: number
      rejected_count: number
      channel_ids: number[]
      truncated: boolean
      pin_source?: string
    }
    request_policy?: PolicyEvent[]
    request_plugins?: RequestPluginAdminStep[]
    is_multi_key?: boolean
    multi_key_index?: number
    use_channel?: number[]
    local_count_tokens?: boolean
    usage_billing_path?: UsageBillingPath | string
    channel_affinity?: ChannelAffinityInfo
    // Per upstream HTTP attempt, measured from request start. Missing fields
    // were not observed or recorded. Privileged log views only.
    upstream_exchange?: UpstreamExchangeMark[]
    // Upstream error text of a charged stream that failed midway; the consume
    // log content only carries our own message (admin only).
    stream_error?: string
    // What the platform bore when our own time limit ended the request
    // (refund: input and received output; input-only billing: the output).
    // absorbed_quota_min is a lower bound in quota units (admin only).
    timeout_absorbed?: {
      mode: 'refund' | 'input' | 'charge' | string
      kind: 'non_stream' | 'stream' | string
      input_tokens: number
      input_estimated: boolean
      received_output_tokens: number
      absorbed_quota_min: number
      per_call?: boolean
    }
    // Top-up audit fields (type=1, admin only)
    payment_method?: string
    callback_payment_method?: string
    caller_ip?: string
    server_ip?: string
    version?: string
    node_name?: string
    // Operator identity for audit logs (type=3, admin only)
    admin_username?: string
    admin_id?: number | string
    admin_role?: number
    auth_method?: 'session' | 'access_token' | string
    // Quota saturation marker: set when a quota conversion clamped at the
    // supported single-request bound (overflow/underflow) or hit a NaN fallback while computing
    // this request's charge. Admin-only (nested under admin_info).
    quota_saturation?: {
      op: string
      kind: 'overflow' | 'underflow' | 'nan'
      original: number
      clamped: number
    }
    // Reject / intercept reason (admin only)
    reject_reason?: string
    task_plugin?: TaskPluginInfo
  }
  root_info?: {
    task_plugin?: TaskPluginRuntimeInfo
    upstream_task_id?: string
    node_name?: string
  }
  // Structured log content: English source keys plus params, rendered in the
  // viewer's language. `content` keeps the English text for older clients.
  content_parts?: {
    key: string
    params?: Record<string, string | number | boolean>
  }[]
  // Language-independent operation descriptor (audit/login logs).
  // Frontend renders localized content from action + params via i18n templates.
  op?: {
    action?: string
    params?: Record<string, string | number | boolean | string[]>
  }
  // Operation audit details written by the admin-audit fallback in authHelper (type=3, admin only)
  audit_info?: {
    method?: string
    route?: string
    path?: string
    status?: number
    success?: boolean
    params?: Record<string, string>
  }
  // Login audit fields (type=7); visible to the log owner
  login_method?: string
  user_agent?: string
  request_path?: string
  request_conversion?: string[]
  ws?: boolean
  audio?: boolean
  audio_input?: number
  audio_output?: number
  /**
   * Text-only portion of the input, i.e. prompt_tokens minus the image/audio
   * part. Written on the ws, audio and image-input paths; absent otherwise.
   */
  text_input?: number
  text_output?: number
  cache_tokens?: number
  image_cache_tokens?: number
  billing_tokens?: Record<string, number>
  cache_creation_tokens?: number
  cache_creation_tokens_5m?: number
  cache_creation_tokens_1h?: number
  cache_creation_tokens_12h?: number
  claude?: boolean
  model_ratio?: number
  completion_ratio?: number
  model_price?: number
  group_ratio?: number
  user_group_ratio?: number
  xai_video_units?: number
  pricing_xai_video_model?: string
  pricing_duration_seconds?: string
  pricing_requested_resolution?: string
  pricing_resolution?: string
  pricing_reference_image_count?: string
  pricing_video_input?: string
  cache_ratio?: number
  cache_creation_ratio?: number
  cache_creation_ratio_5m?: number
  cache_creation_ratio_1h?: number
  cache_creation_ratio_12h?: number
  is_model_mapped?: boolean
  upstream_model_name?: string
  // Diagnostic only. Whether the names disagree is derived in the UI via
  // isResponseModelMismatch so old rows follow the current comparison rule.
  response_model?: {
    requested_model: string
    upstream_model: string
    returned_model: string
  }
  audio_ratio?: number
  audio_completion_ratio?: number
  frt?: number
  // Tiered (expression-based) billing fields, set by backend when
  // billing_mode === 'tiered_expr'. expr_b64 is the base64-encoded billing
  // expression; the matched tier and request-rule traces come from the actual
  // settlement run.
  billing_mode?: string
  billing_unit?: 'token' | 'request'
  fixed_price?: number
  image_count?: number
  expr_b64?: string
  matched_tier?: string
  request_rules?: RequestRuleTrace[]
  usage_facts?: Record<string, string | number>
  reasoning_effort?: string
  image?: boolean
  image_ratio?: number
  /** Legacy key: holds input image tokens, not output. Subset of prompt_tokens. */
  image_output?: number
  web_search?: boolean
  web_search_call_count?: number
  web_search_price?: number
  file_search?: boolean
  file_search_call_count?: number
  file_search_price?: number
  tool_surcharges?: ToolSurchargeItem[]
  audio_input_seperate_price?: boolean
  audio_input_token_count?: number
  audio_input_price?: number
  image_generation_call?: boolean
  image_generation_call_price?: number
  image_generation_call_count?: number
  is_system_prompt_overwritten?: boolean
  po?: string[]
  request_plugins?: RequestPluginRecordItem[]
  billing_source?: string
  group?: string
  stream_status?: {
    status?: string
    end_reason?: string
    error_count?: number
    end_error?: string
    errors?: string[]
  }
  // The upstream failed without returning any output. The channel decides
  // whether such a failure is charged, so the cost shows which way it went.
  empty_failure?: boolean
  // Violation fee fields
  violation_fee?: boolean
  violation_fee_code?: string
  violation_fee_marker?: string
  fee_quota?: number
  // Legacy top-level reject reason; current servers nest it under admin_info.
  reject_reason?: string
  // Task-related fields (for refund logs, type=6)
  is_task?: boolean
  // The submitting request returned the task result itself (an immediate
  // result, or an OpenAI Images request the gateway waited on).
  task_sync?: boolean
  // The inline result was not persisted, so no artifact can be retrieved.
  result_discarded?: boolean
  task_id?: string
  reason?: string
  // Subscription billing fields
  subscription_plan_id?: string
  subscription_plan_title?: string
  subscription_id?: string
  subscription_pre_consumed?: number
  subscription_post_delta?: number
  subscription_consumed?: number
  subscription_remain?: number
  subscription_total?: number
}

/**
 * Log statistics data
 */
export interface LogStatistics {
  quota: number
  rpm: number
  tpm: number
}

// ============================================================================
// Drawing Logs (MjProxy) Types
// ============================================================================

export interface MidjourneyLog {
  id: number
  user_id: number
  channel_id: number
  code: number
  mj_id: string
  action: string // IMAGINE, UPSCALE, VARIATION, etc. (backend field name)
  submit_time: number // milliseconds
  finish_time?: number // milliseconds
  start_time?: number // milliseconds
  fail_reason?: string
  progress: string
  prompt: string
  prompt_en?: string
  description?: string
  buttons?: string
  properties?: string
  image_url?: string
  status: string // NOT_START, SUBMITTED, IN_PROGRESS, SUCCESS, FAILURE, MODAL
  other?: string
  created_at?: number
  updated_at?: number
}

// ============================================================================
// Task Logs Types
// ============================================================================

export interface TaskLog {
  id: number
  user_id: number
  username?: string
  platform: string // suno, kling, runway, etc.
  task_id: string
  action: string // MUSIC, LYRICS, GENERATE, TEXT_GENERATE, etc.
  channel_id: number
  group: string
  quota: number
  submit_time: number // seconds
  start_time?: number // seconds
  finish_time?: number // seconds
  progress?: string
  progress_message_en?: string
  data?: unknown
  properties?: {
    input?: string
    upstream_model_name?: string
    origin_model_name?: string
  }
  legacy_video_available?: boolean
  // A synchronous result returned inline and never persisted; artifact
  // retrieval is not offered for it.
  result_discarded?: boolean
  fail_reason?: string
  status: string // NOT_START, SUBMITTED, IN_PROGRESS, SUCCESS, FAILURE, QUEUED, UNKNOWN
  other?: string | LogOtherData
  admin_info?: {
    request_id?: string
    request_path?: string
    task_plugin?: TaskPluginInfo
  }
  root_info?: {
    task_plugin?: TaskPluginRuntimeInfo
    upstream_task_id?: string
    node_name?: string
  }
  created_at?: number
  updated_at?: number
}

export interface TaskPluginInfo {
  key: string
  name: string
  version?: string
  author?: TaskPluginAuthor
}

export interface TaskPluginAuthor {
  name: string
  url?: string
}

export interface TaskPluginRuntimeInfo {
  key: string
  version: string
  api_version: number
  generation: number
}

export type TaskArtifactType = 'image' | 'video' | 'audio' | 'file'

export interface TaskArtifact {
  key: string
  type: TaskArtifactType
  mime_type?: string
  content_url: string
}

export interface AudioClip {
  clip_id?: string
  id?: string
  title?: string
  tags?: string
  duration?: number
  audio_url?: string
  image_url?: string
  image_large_url?: string
  metadata?: {
    tags?: string
    duration?: number
  }
}

export interface TaskArtifactProjection {
  artifacts: TaskArtifact[]
  legacyContentUrl?: string
  legacyAudioClips?: AudioClip[]
}

export interface TaskArtifactsResponse {
  success: boolean
  message?: string
  code?: string
  data?: {
    artifacts?: unknown
    legacy_content_url?: unknown
    legacy_audio_clips?: unknown
  }
}

// ============================================================================
// Common Log Types
// ============================================================================

export interface GetLogsParams {
  p?: number
  page_size?: number
  type?: number
  username?: string
  token_name?: string
  model_name?: string
  start_timestamp?: number
  end_timestamp?: number
  channel?: number
  customer_user_id?: number
  group?: string
  request_id?: string
  upstream_request_id?: string
}

export interface GetLogsResponse {
  success: boolean
  message?: string
  data?: {
    items: UsageLog[] | MidjourneyLog[] | TaskLog[]
    total: number
    page: number
    page_size: number
  }
}

export interface GetLogStatsParams {
  type?: number
  username?: string
  token_name?: string
  model_name?: string
  start_timestamp?: number
  end_timestamp?: number
  channel?: number
  customer_user_id?: number
  group?: string
  request_id?: string
  upstream_request_id?: string
}

export interface GetLogStatsResponse {
  success: boolean
  message?: string
  data?: LogStatistics
}

// ============================================================================
// Drawing Log Types
// ============================================================================

export interface GetMidjourneyLogsParams {
  p?: number
  page_size?: number
  channel_id?: string
  mj_id?: string
  start_timestamp?: number
  end_timestamp?: number
}

// ============================================================================
// Task Log Types
// ============================================================================

export interface GetTaskLogsParams {
  p?: number
  page_size?: number
  channel_id?: string
  task_id?: string
  start_timestamp?: number
  end_timestamp?: number
}

// ============================================================================
// Fetch Logs Configuration
// ============================================================================

/**
 * Configuration for fetching logs by category
 */
export interface FetchLogsConfig {
  logCategory: LogCategory
  scope: LogsScope
  page: number
  pageSize: number
  searchParams: Record<string, unknown>
  columnFilters: Array<{ id: string; value: unknown }>
}

// ============================================================================
// User Info Types
// ============================================================================

export interface UserInfo {
  id: number
  username: string
  display_name?: string
  quota: number
  used_quota: number
  request_count: number
  group?: string
  aff_code?: string
  aff_count?: number
  aff_quota?: number
  remark?: string
}
