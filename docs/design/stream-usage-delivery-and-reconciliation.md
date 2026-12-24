# 全协议流式用量回传与对账优化方案

状态：已实施（基于已合并 `upstream/main` `65e80c796` 的 `zhuzhan` 分支，测试已通过）
日期：2026-12-17

## 1. 目标与范围

同时优化两个方向，且覆盖**全协议流式请求**（OpenAI Chat、OpenAI Responses、Claude Messages、Gemini、OpenAI 兼容渠道及跨协议转换），不局限于 GPT：

1. **站内计费与上游对账准确（目标 B）**：
   - 修复非 OpenAI/Azure 渠道在 `openai.Adaptor` 中误删 `stream_options` 的问题，确保支持该参数的上游稳定回传真实 `usage`。
   - 当下游断开（`client_gone`）且上游响应体尚未读到最终真实 `usage`（含 `cached_tokens` / `cache_read_input_tokens` / `reasoning_tokens`）时，在严格有界的窗口与并发配额内继续读完尾帧，用真实上游用量替代无缓存本地估算。
   - 补齐非 Claude 协议的请求级保活能力（可选开启），减少长思考/长 TTFB 模型因中间网关空闲超时导致的被动 `client_gone`。
2. **下游网关/客户端用量可见性（目标 A）**：
   - **在线异常流（下游未断开，但我方实际产生了计费）**：在保持“失败流最后一帧必须是终止错误帧、不伪造正常结束”的前提下，通过可配置策略把**与最终结算完全一致的用量**回传给下游（支持标准协议用量帧前置或错误帧附带 `usage` 字段两种模式）。
   - **离线断流（下游已 `client_gone`，物理上无法在原 SSE 连接推送）**：为下游网关提供基于 API Key（`TokenAuthReadOnly`）和响应头 `X-Oneapi-Request-Id` 的精确按请求 ID 查询消费用量能力，补齐 `GET /api/log/token` 当前无法按 `request_id` 精确定位的缺口。

**范围外**：
- 无法突破 TCP/HTTP 物理限制——已断开的原 SSE 连接不能再写入尾帧。
- 不改变既有计费规则（如上游失败且无有效交付仍为 `usage_source=none` 退款、`non_stream_timeout_billing` 的 `refund`/`input`/`charge` 策略、Realtime 轮次语义均保持不变）。
- 不做后台无限续读或无界异步结算（不脱离请求生命周期持有 `gin.Context`）。

---

## 2. Existing Logic and Related-Path Findings

以下均基于当前分支实际代码逐路径核验：

### 2.1 已核验的当前实现与缺口

| 路径/模块 | 代码位置 | 已核验现状 | 对本问题的影响 |
|---|---|---|---|
| `stream_options` 能力表 | `relay/common/relay_info.go:419-421, 530-555` | `streamSupportedChannels` 定义了 24 个支持 `stream_options` 的渠道类型，并置 `info.SupportStreamOptions = true` | 渠道能力事实来源已存在 |
| `stream_options` 注入 | `relay/compatible_handler.go:63-74`；`relay/channel/openai/adaptor.go:54-58, 90-94` | `ForceStreamOption=true` 时注入 `include_usage: true`；Claude/Gemini 转 OpenAI 路径也按 `info.SupportStreamOptions` 注入 | 正常情况下期望上游返回真实 `usage` |
| **`stream_options` 误删缺陷** | `relay/channel/openai/adaptor.go:257-259` | `if info.ChannelType != ChannelTypeOpenAI && info.ChannelType != ChannelTypeAzure { request.StreamOptions = nil }` | **矛盾点**：所有走 `openai.Adaptor` 的其他渠道类型（如走 `common/api_type.go:94` 默认回落到 `APITypeOpenAI` 的类型、或后续加入 `streamSupportedChannels` 的类型）在注入后又被清空；`advancedcustom/adaptor.go:604-609` 甚至被迫临时伪装 `ChannelTypeOpenAI` 绕过 |
| 上游请求上下文解耦 | `service/relay_timeout.go:207-234` | `BindRelayRequestContext` 仅将我方超时绑定到上游请求，**客户端断开不会取消上游 HTTP 请求** | 上游响应体本身在客户端断开后仍可读，真正提前截断的是本地扫描器 |
| 通用受管流扫描器 | `relay/helper/managed_stream.go:115-123, 153-161, 220-222` | 覆盖 OpenAI Chat、Responses、Gemini、Claude 转换、Chat↔Responses、xAI、Baidu、Cohere、Dify、Zhipu 等。一旦 `c.Request.Context().Done()` 或 `ClientError() != nil` 立即 `return` 并 `resp.Body.Close()` | GPT Chat 的独立 usage 尾帧、Responses 的 `response.completed`、Gemini 末块 `usageMetadata` 若晚到数十毫秒即被丢弃 |
| 严格原生 Claude 扫描器 | `relay/channel/claude/strict_stream.go:644-656, 854-863` | 同样在 `Context().Done()` 或写错时立即 `break` 并 `cleanup()` | 若断开发生在最后一个 `content_block_stop` 之后、`message_delta` 之前，会丢失最终 `output_tokens` |
| `StreamSession` 取消守卫 | `relay/common/stream_session.go:296-306, 370-375` | `ClientFailed` 立即调 `s.CloseUpstream()`；`ObserveEvent` 开头检测 `s.requestContext.Err() != nil` 即直接返回 `context.Canceled` | **关键约束**：若要支持断开后短窗排空，必须为扫描器提供延迟关闭与专用排空观察入口，不能直接复用 `ObserveEvent` |
| 结算来源选择 | `relay/common/stream_outcome.go:115-123`；`service/stream_lifecycle.go:154-296` | `client_gone` 时，只要 `ConfirmedUsage`（`len(Evidence) > 0`）为真，`SelectUsageSource()` 直接选 `"upstream"` 并走 `BuildConfirmedStreamUsage`；若 `OutputReportCurrent` 为真，直接采用上游最终计数 | 只要排空阶段把上游真实 `usage` 写入 `Evidence` 并置 `OutputReportCurrent`，**现有计费结算链天然采用真实用量（含缓存细分）**，无需改写计费公式 |
| 异常流尾帧拦截与执行顺序 | `relay/channel/openai/helper.go:234`；`relay/channel/claude/relay-claude.go:343`；`relay/common/stream_writer.go:126-143`；`service/stream_lifecycle.go:243-315`；`relay/channel/claude/strict_stream.go:929-1042` | 异常结束时不补发合成 usage 帧，且 `StreamWriter` 拦下失败后的 `streamSuccessUsageTail`；同时 `FinalizeStreamUsage` 与 `strictClaudeStream` 都是**先写终止错误帧，后算最终 `selected` 用量** | 1) 下游仍在线的“超时计费/中途有效交付后中断”场景，我方扣了费但下游完全收不到用量；2) 必须先算 `selected` 再写终止帧，才能保证回传给下游的用量与实际扣费 100% 一致 |
| 请求级 TTFB 前保活 | `controller/relay.go:210-213`；`relay/helper/common.go:90-117` | `StartStreamKeepAlive` 当前**仅限 `RelayFormatClaude`** 开启；而 `controller/relay.go:123-130` 已完整支持“已写 SSE 头则发流式错误，未写字节则 `ClearEventStreamHeaders` 发普通 HTTP 错误” | OpenAI Chat / Responses / Gemini 长思考模型在首字节前无保活心跳，更易触发上游/下游代理空闲断流 |
| 下游请求 ID 与日志查询 | `common/constants.go:205`；`middleware/request-id.go:10-16`；`router/api-router.go:634`；`controller/log.go:171-188`；`model/log.go:81, 200-227` | 每次中转响应头已返回 `X-Oneapi-Request-Id`；`logs` 表已有 `idx_logs_request_id` 索引且 `logTraceByRequestIdQuery` 证明不带 DB `ORDER BY` 仅 ~2ms；**但 `GET /api/log/token`（API Key 鉴权）不支持 `request_id` 查询参数**，只返回最近 `MaxRecentItems` 条 | 高频下游网关无法仅凭 API Key + `X-Oneapi-Request-Id` 反查断流请求的最终结算用量 |
| 已有契约测试 | `relay/channel/openai/stream_failure_usage_tail_test.go`、`fork_responses_late_usage_loss_test.go`、`fork_responses_late_usage_settlement_test.go`、`relay/common/stream_writer_test.go` | 锁定了“默认失败流不发旧合成尾帧，最后一帧必须是 error”以及默认 `client_gone` 行为 | 新能力必须由配置开关控制且默认兼容既有回归测试契约 |

### 2.2 最新官方 `main` 核验结论：合并最新主分支不能解决该问题

已拉取并核验线上最新 `upstream/main`（`65e80c796`，2026-12-14；相对本分支 merge-base `81c1fd20` 仅新增 8 个 relay 相关提交：`5f8525d83`、`3333fc676`、`b69778632`、`5f56c685d`、`080997bf2`、`d05ada256`、`2802c7a9e`、`f895c2e77`）：

- 最新 `main` 的核心新增能力是 `d05ada256`（渠道级“无事件/无输出失败不计费”开关）与 `080997bf2` / `f895c2e77`（Claude/Bedrock 按已交付输出决定重试与计费）。
- **本问题的 4 个根因在最新 `upstream/main`（`65e80c796`）中均未解决**：
  1. `upstream/main:relay/helper/stream_scanner.go:388-396` 仍在 `<-c.Request.Context().Done()` 时立即 `cleanup()` 关闭 `resp.Body`，不等待上游尾帧 `usage`；
  2. `upstream/main:relay/channel/openai/adaptor.go:257-259` 仍写死非 OpenAI/Azure 删除 `request.StreamOptions = nil`；
  3. `upstream/main` 在异常终止时不会为在线下游补发与结算一致的权威 `usage`（Responses 在 `type:"error"` 下甚至导致下游记 0；Claude/Bedrock `Stream.Finish` 在有输出报错时只写 error 帧不发 usage）；
  4. `upstream/main:controller/log.go` 的 `GET /api/log/token` 同样不支持按 `request_id` 精确查询。
- 结论：**合并最新 `main` 无法解决该问题**（后续合并最新 `main` 可作为独立同步工作推进，不替代本方案）。

### 2.3 上下游均为官方 `main`（`65e80c796`）时的三跳协议兼容性核验

已逐行核验官方 `main` 作为**上游网关**与**下游网关**时的真实行为，得出以下关键设计依据：

1. **上游为 `main` 时**：
   - `main:relay/channel/openai/relay-openai.go:118-195` 的 `OaiStreamHandler` 会天然滞后 1 帧缓冲 `lastStreamData`，并在扫描结束后才经 `HandleFinalResponse` 写出尾帧 `usage` + `[DONE]`。这意味着上游为 `main` 时，最终 `usage` 帧比直连原厂更易晚到数十毫秒，**断开后短窗排空（优化二）的命中收益极高**。
2. **下游为 `main` 时（各协议零改造解析实测依据）**：
   - **OpenAI Chat**（`main:relay/channel/openai/relay-openai.go:167-193`）：若最后一帧 `lastStreamData` 是 `{"error":...}`（无 `usage`），`main` **会自动回退解析倒数第二帧 `secondLastStreamData` 的 `usage`**，并由 `applyUsagePostProcessing` 提取 `cached_tokens`、`reasoning_tokens`。因此我们发出 `Frame N-1 (choices:[], usage:{...})` + `Frame N (event: error)`，**下游 `main` 零改造即可拿到 100% 精确用量与缓存细分**，同时保留错误帧。
   - **OpenAI Responses**（`main:service/responses_usage.go:42-48, 97-115`）：`main` 的 `ResponsesUsageAccumulator` **原生从 `response.failed` / `response.incomplete` 的 `response.usage` 提取完整用量**；反之，若我们按现状发 `{"type":"error",...}`，`main` 会置 `ResponseFailed()=true` 且无 `response.usage`，最终 `billsPrompt=false` 导致下游 `main` 记 **0 prompt / 0 cached**。因此对 Responses 异常流改发标准 `event: response.failed`（计费时带 `response.usage`，退款时省略 `response.usage`），下游 `main` 零改造即可精确对齐计费与失败状态。
   - **Claude Messages**（`main:relay/channel/claude/relay-claude.go:108-153, 304-327`）：下游 `main` 在收到 `event: error` 前会累计 `message_start` 与 `message_delta` 的 `usage`（含 `cache_read_input_tokens` / `cache_creation_input_tokens` / `output_tokens`）。在 `event: error` 前发 1 帧无 `stop_reason` 的 `message_delta`（仅在无未关闭内容块时；块未闭合时降级为 `error` 帧附带 `usage`），下游 `main` 零改造即可吸收。
   - **Gemini**（`main:relay/channel/gemini/relay-gemini.go:349-363`）：下游 `main` 对每一帧都合并 `usageMetadata`（`MergeGeminiUsageMetadataNonZero`），后续错误帧不会清空已累计用量。在 `event: error` 前发 1 帧仅含 `{"usageMetadata": ...}` 的数据帧，下游 `main` 零改造即可吸收。
   - **保活心跳对下游 `main` 的直接作用**（`main:relay/helper/stream_scanner.go:321-334`）：`main` 的 `scanner.Scan()` 循环在每读到一行（**包括 `: PING` SSE 注释行**）时都会执行 `ticker.Reset(streamingTimeout)`，因此开启全协议 TTFB 前保活（优化四）可直接避免下游 `main` 在长思考/慢首字节模型上因 `streamingTimeout` 提前触发 `client_gone`。

### 2.4 已核验事实 vs 待确认问题

- **已核验事实**：以上本分支与最新 `upstream/main`（`65e80c796`）的代码行为、索引定义、权限中间件、三跳解析逻辑及回归测试均已直接读取源码确认。
- **待确认问题（实现前需用户拍板）**：
  1. 针对上下游默认为 `main` 的部署形态，异常在线流建议主推 `"protocol_chunk"` 模式（其中 Responses 原生采用 `event: response.failed` 携带 `response.usage`，Chat/Claude/Gemini 前置标准用量帧再跟 `event: error`），同时保留 `"off"` 与 `"error_field"`；是否认可？
  2. 断开后排空（Post-Disconnect Drain）默认用 `"near_terminal"` + `5000ms` + 并发上限 `512`（并支持后台切换 `"any_disconnect"`），是否合适？
  3. 代码默认值是否按 Rule 0 保持新热路径开关默认关闭（上线后在后台一键开启），而 `stream_options` 误删修复与 `GET /api/log/token?request_id=` 直接默认生效？

---

## 3. 总体架构与数据流

```
下游请求（任意协议：Chat / Responses / Claude / Gemini / 兼容格式）
  ├─ 响应头立即注入 X-Oneapi-Request-Id（已有）
  ├─ [优化 1] 可选全协议 TTFB 前保活（受配置开关控制，默认仅 Claude，可扩展到全 SSE）
  ├─ [优化 2] 修正 openai.Adaptor.ConvertOpenAIRequest：按 info.SupportStreamOptions 保留 stream_options
  │
  ▼
上游 SSE / NDJSON 流（managedProtocolScanner / strictClaudeStream）
  ├─ 正常完成：照常逐帧转发 + 真实 usage 透传/补全 + 正常结算
  ├─ 分支 A：下游断开（client_gone，非我方超时、非上游错、非插件拦停）
  │    ├─ 满足排空条件 & 非阻塞抢占全局排空并发额度成功：
  │    │    ├─ 不写下游、不改变 end_reason=client_gone
  │    │    ├─ 在当前协程复用已有读者通道，受 min(drainTimeout, 剩余总时限)、最大帧数、最大字节数约束
  │    │    ├─ 调用 ObserveDrainEvent 仅吸收上游确认 usage 与终态信号，拿到最终 usage 立即提前结束
  │    │    └─ 关闭 resp.Body，进入统一结算（已有逻辑自动选 UsageSource="upstream" 含缓存细分）
  │    └─ 不满足条件或并发额度已满：立即关闭 resp.Body，退回既有 client_gone 估算（零阻塞）
  │
  ├─ 分支 B：下游仍在线，但流异常终止（timeout / upstream_error / upstream_incomplete 等）
  │    ├─ 先计算最终结算用量 selected（复用既有 SelectUsageSource + 超时计费策略）
  │    ├─ 若 selected.TotalTokens == 0（如退款 UsageSource="none"）：仅写终止错误帧，绝不发正用量
  │    ├─ 若 selected.TotalTokens > 0 且配置开启在线异常用量回传：
  │    │    ├─ 模式 "protocol_chunk"：在终止错误帧之前先写 1 帧与 selected 完全一致的用量帧，再写终止错误帧（无 [DONE]/message_stop/response.completed）
  │    │    └─ 模式 "error_field"：在终止错误帧 JSON 顶层附加 usage 与 usage_source 字段
  │    └─ 保持终止错误帧始终是最后一帧，进入一次性结算与异步消费日志
  │
  ▼
事后对账（离线断流 client_gone 或任意请求核对）
  └─ [优化 5] 下游凭 API Key + X-Oneapi-Request-Id 调用 GET /api/log/token?request_id=...（或批量 request_ids）
       └─ 走 idx_logs_request_id（无 DB 排序，Go 内存排序），经 formatUserLogs 脱敏返回最终计费日志与缓存/流状态明细
```

---

## 4. 详细设计

### 4.1 优化一：修复 `openai.Adaptor` 误删 `stream_options`

- **改动点**：`relay/channel/openai/adaptor.go:257-259`
  - 原逻辑：`if info.ChannelType != constant.ChannelTypeOpenAI && info.ChannelType != constant.ChannelTypeAzure { request.StreamOptions = nil }`
  - 新逻辑：`if !info.SupportStreamOptions { request.StreamOptions = nil }`
- **影响分析**：
  - `ChannelTypeOpenAI`、`ChannelTypeAzure` 本身在 `streamSupportedChannels` 中，行为完全不变。
  - `ChannelTypeOpenRouter` 不在 `streamSupportedChannels` 中，仍清理 `StreamOptions` 并保留既有的 `request.Usage = {"include": true}`（`adaptor.go:295-297`）。
  - 所有在 `streamSupportedChannels` 中（或作为 providerPlugin）且经 `openai.Adaptor` 转发的渠道（包括 Gemini/Claude 转 OpenAI Chat），不再出现前脚注入、后脚被删的矛盾。
  - 若需支持某些 OpenAI 兼容自建网关渠道启用 `include_usage`，只需核对渠道类型是否已在 `streamSupportedChannels` 中，或后续通过渠道级设置覆写。

### 4.2 优化二：全协议有界断开后尾帧排空（Bounded Post-Disconnect Drain）

#### 4.2.1 触发条件（全部满足才进入排空）
1. 配置 `stream_usage_setting.post_disconnect_drain_enabled == true` 且 `post_disconnect_drain_timeout_ms > 0`。
2. 结束原因是**纯客户端断开**（`c.Request.Context().Err() != nil` 或下游写/刷失败），且：
   - `!service.IsRelayRequestTimeout(c)`（我方超时必须立刻切断上游，绝不拖延）；
   - 没有已确认的上游错误、协议错误或回复插件拦停（`Reason == ""`）。
3. 上游尚未给出覆盖全部已收内容的最终确认用量：
   - 通用会话：`!snap.OutputReportCurrent || len(snap.Evidence) == 0`
   - 原生严格 Claude：`!outputUsageCurrent || len(result.Diagnostic.UsageEvidence) == 0`
4. 命中配置的排空范围 `post_disconnect_drain_scope`：
   - `"near_terminal"`（推荐默认）：流已收到各协议对应的**终态前兆**，说明真实 usage 尾帧大概率在数十至数百毫秒内到达：
     - **OpenAI Chat / 兼容**：至少一个 choice 已出现非空 `finish_reason`（`s.HasCandidateFinish()`）。
     - **OpenAI Responses**：已出现 `response.output_text.done`、`response.output_item.done`、`response.content_part.done`、`response.function_call_arguments.done`、`response.custom_tool_call_input.done`、`response.reasoning_summary_text.done` 之一。
     - **Claude Messages**：至少关闭过一个内容块且当前无未关闭内容块（`len(blocks) == 0 && lastIndex >= 0`），或已收到 `message_delta` 的 `stop_reason`。
     - **Gemini**：至少一个 candidate 已出现非空 `finishReason`。
     - **其他协议**：已收到 `Complete` 或处于末帧阶段。
   - `"any_disconnect"`：只要上游已返回 HTTP 200（`Accepted == true`）即允许进入极短窗排空（适合客户端短超时触发但上游已快生成完毕的场景，仍受全局并发上限与毫秒级超时硬约束）。
5. **非阻塞抢占全局并发名额**：使用无锁 `atomic.Int64` 计数器 `streamDrainInFlight`，若超过 `post_disconnect_drain_max_concurrent`（默认 512）直接跳过排空、立即关闭上游，绝不排队阻塞。

#### 4.2.2 排空边界与硬约束
- **时间上限**：`deadline = min(now + post_disconnect_drain_timeout_ms, relayTotalTimeoutDeadline)`；其中配置硬上限 `10000 ms`（推荐默认 `5000 ms`）。
- **帧数上限**：最多排空 `64` 帧（常量 `maxPostDisconnectDrainFrames = 64`）。
- **字节上限**：最多读取 `2 MiB`（常量 `maxPostDisconnectDrainBytes = 2 << 20`）。
- **提前退出**：一旦拿到覆盖输出的最终确认 usage（如 OpenAI Chat 含 `usage` 的帧或 `[DONE]`、Responses 的 `response.completed`/`response.done`/`response.incomplete`、Claude 的带 `output_tokens` 的 `message_delta` 或 `message_stop`、Gemini 终态后含 `candidatesTokenCount` 的 `usageMetadata`），或遇到 `EOF`/读取错误/上游错误帧，**立即结束排空**，不空等满超时时间。
- **不改语义与不放大估算**：
  - 排空期间不调用下游写回调、不向 `c.Writer` 写任何字节。
  - `end_reason` 始终保持 `client_gone`，`ClientGone` 保持 `true`，`EffectiveContent` 保持断开前的真实交付状态。
  - 排空期间**只更新上游确认 `Evidence` 与 `OutputReportCurrent`**，不推进 `ReceivedOutput` 估算（若排空窗口内未拿到真实 usage，结算与现状完全一致，避免多收未交付内容的估算费）。
- **`ClientFailed` 与上游关闭协作**：
  - 在 `managedProtocolScanner` 启动时标记 `info.StreamSession.SetDeferCloseOnClientFail(true)`（`defer` 退出时仍保证 100% 关闭 `resp.Body`），防止下游 `StreamWriter.Write` 报错瞬间就在 `ClientFailed` 里抢先 `CloseUpstream()` 导致排空读到 `ErrClosedPipe`。
  - 其他未走 `managedProtocolScanner` 的路径（如 AWS SDK、WebSocket）该标志保持 `false`，行为零变化。
- **原生严格 Claude 路径同步支持**：
  - `relay/channel/claude/strict_stream.go` 已有完全一致的 `frames` 通道和读者协程结构，在 `break loop` 后、`cleanup()` 前复用同一排空开关、并发计数器和预算，若捕获到 `message_delta` 的最终 `output_tokens` 则更新 `result.Diagnostic.UsageEvidence` 并置 `outputUsageCurrent = true`。
- **诊断可观测性**：
  - 在 `StreamDeliveryEvidence`（仅 Root 诊断与 `admin_info` 可见，不进入普通用户公开字段）增加只读观测字段：`PostDisconnectDrained bool`、`PostDisconnectDrainCapturedUsage bool`、`PostDisconnectDrainDurationMs int64`。

### 4.3 优化三：在线异常流回传实际结算用量（全协议）

#### 4.3.1 前置重构：先定账、后写终止帧
- 在 `service/stream_lifecycle.go`（`FinalizeStreamUsage`）和 `relay/channel/claude/strict_stream.go` 中：
  - 将 `selected` 用量计算（`SelectUsageSource`、超时计费策略、部分/零输出补估）前移到 `WriteStreamTerminalError` **之前**执行。
  - 已核验：`SelectUsageSource` 和 `estimatedStreamOutput` 均不依赖 `ErrorDelivered`，前移不改变任何现有计费结果；`WriteStreamTerminalError` 写完后仍刷新 `DeliveryEvidence.ErrorDelivered`。

#### 4.3.2 严格按各厂商官方协议标准回传（由单一总开关 `stream_usage_setting.enabled` 控制）
仅当同时满足：**开关开启（`stream_usage_setting.enabled == true`） + 流异常终止（`outcome.Failed`） + 下游仍在线（`!outcome.ClientGone`） + 实际计费用量非零（`selected.TotalTokens > 0`，即 `UsageSource != "none"`） + `StreamResponseGate.AllowsStream()`** 时触发；上游失败全额退款（扣 0）时**绝不发送正用量**；**绝不在任何协议的 `event: error` 上附加非标准字段**（面向任意标准官方 SDK / 第三方客户端，不针对特定下游网关定制）。

各协议严格遵循官方协议规范（绝不发 `[DONE]` / `message_stop` / `response.completed`）：
- **OpenAI Chat Completions** (`RelayFormatOpenAI`)：
  - 仅在客户端请求开启 `include_usage`（`info.ShouldIncludeUsage == true`）时，在终止错误帧前写出 1 帧官方标准 `chat.completion.chunk`（`choices: []`、`usage: <OpenAIUsage(selected)>`），再写终止错误帧；若客户端显式设置 `stream_options.include_usage=false`，则严格遵守协议不发该 usage chunk。
  - 使用 `FinalizeStreamUsage` 算出的权威 `selected`（清理内部非标准字段），避免旧合成尾帧与实际结算不一致。
- **OpenAI Responses** (`RelayFormatOpenAIResponses`)：
  - 严格发送官方标准 `event: response.failed`（若上游原本就是 `response.failed` 则补齐缺失的 `response.usage`），载荷形如 `{"type":"response.failed","response":{"id":...,"object":"response","status":"failed","model":...,"error":{"code":...,"message":...},"usage":<ResponsesUsage(selected)>}}`（与项目内 `relaykit` 既有的 `ChatToResponsesStreamState.Fail` 协议结构一致；退款流 `TotalTokens==0` 时省略 `usage`）。
- **Anthropic Claude Messages** (`RelayFormatClaude`)：
  - 仅当 `message_start` 已发出且当前**没有未关闭的 content block**（避免违反 Claude 协议 `content_block_stop` 状态机顺序）时，在 `event: error` 之前发 1 帧官方标准 `event: message_delta`（`delta: {}`，**不伪造 `stop_reason`**，`usage: <ClaudeUsage(selected)>`）；
  - 若仍有未关闭的 content block，则只发纯官方标准 `event: error`（**不注入非标准 `usage`/`usage_source` 字段，不伪造未发生的 `content_block_stop`**）。
- **Google Gemini** (`RelayFormatGemini`)：
  - 依据官方 `GenerateContentResponse`（`candidates` 为可选字段）在标准 Google RPC `event: error` 之前发 1 帧 `{"usageMetadata": <GeminiUsageMetadata(selected)>}`（严格将 `thoughtsTokenCount` 从 `candidatesTokenCount` 中拆分，不重复计入）。

### 4.4 优化四：全协议 TTFB 前保活支持（复用既有保活开关，减少被动 `client_gone`）

- 现状：`controller/relay.go:210` 仅对 `RelayFormatClaude` 在 `generalSettings.PingIntervalEnabled` 时启动 `StartStreamKeepAlive`。
- 优化：不再新增开关，直接复用现有 `general_setting.ping_interval_enabled`（管理后台：`模型设置 → 保活心跳`），开启时将 `controller/relay.go` 的保活范围从仅 Claude 扩展到支持 SSE 心跳的流式格式（`RelayFormatOpenAI`、`RelayFormatOpenAIResponses`、`RelayFormatClaude`；排除 `RelayFormatOpenAIRealtime` WebSocket 以及显式设置 `DisablePing = true` 的原生 `RelayFormatGemini`）。
- 边界保护（已核验 `controller/relay.go:123-130` 与 `relay/helper/common.go:90-155`）：
  - 若上游在首个 `ping_interval` 之前返回 4xx/5xx，尚未写出任何字节，`ClearEventStreamHeaders(c)` 会清掉 SSE 头并正常返回原 HTTP 状态码 JSON 错误，重试逻辑不受影响。
  - 若等待时间超过 `ping_interval` 已发送首个 `: PING\n\n`，`c.Writer.Written()` 为真，后续若所有重试失败由 `writeRelayStreamError` 发送协议对应的 SSE 错误帧。
  - 需确认 `PingData(c)` 发送的是标准 SSE 注释 `: PING\n\n`（客户端 SSE 解析器按规范忽略注释行），且仅用于 SSE 接口，不用于非流式或二进制音频流。

### 4.5 优化五：下游凭 API Key + `X-Oneapi-Request-Id` 精确对账查询

解决“下游已 `client_gone` 时无法通过原连接收到用量”的闭环。

#### 4.5.1 API 契约（复用既有路由与鉴权）
- **Endpoint**：`GET /api/log/token`（已有路由 `router/api-router.go:634`）
- **Auth Level**（Rule 11）：保持现有 `middleware.TokenAuthReadOnly()`（通过 `Authorization: Bearer sk-...` 校验 API Key，仅允许查询该 `token_id` 自己的日志；被禁用的 Key 拒绝访问；保留 `PublicQueryRateLimit()`）。
- **新增可选 Query 参数（完全向后兼容）**：
  - `request_id`（string，最长 64 字符）：精确查询单个 `X-Oneapi-Request-Id` 对应的消费/错误日志。
  - `request_ids`（string，逗号分隔，最多 50 个，去重、单个最长 64 字符）：批量对账查询（大幅降低下游网关高频对账的请求次数，避开 `PublicQueryRateLimit` 瓶颈）。
  - `type`（可选 int，如 `2` 仅查消费日志 `LogTypeConsume`）。
  - 两个参数均未传时，保持原有行为（返回该 token 最近 `MaxRecentItems` 条日志）。
- **响应格式**（与现有 `GetLogByKey` 完全一致）：
  ```json
  {
    "success": true,
    "message": "",
    "data": [
      {
        "id": 1,
        "created_at": 1765963200,
        "type": 2,
        "model_name": "gpt-5",
        "quota": 1234,
        "prompt_tokens": 389301,
        "completion_tokens": 1542,
        "is_stream": true,
        "request_id": "20261217...",
        "other": "{\"cache_tokens\":389298,\"stream_status\":{\"status\":\"error\",\"end_reason\":\"client_gone\"},\"stream_result\":{\"usage_source\":\"upstream\",\"settlement_state\":\"settled\",\"effective_content\":false}}"
      }
    ]
  }
  ```
- **错误响应**（Rule 9）：参数非法（如 `request_ids` 超过 50 个或单值超长）通过 `common.ApiErrorI18n` / `common.ApiErrorMsg` 返回标准 HTTP 200 `{"success": false, "message": "..."}`；数据库错误记录 `logger.LogError` 并返回 `common.ApiErrorI18n(c, i18n.MsgDatabaseError)`。
- **隐私安全**：查询结果必须经过 `formatUserLogs(logs, 0)`，剥离 `admin_info`、`root_info`、`audit_info`、`channel_name` 及敏感错误信息，严禁跨 `token_id` 越权访问。
- **异步写入延迟说明**：由于消费日志走异步批量入库且可能经历最多数秒的排空窗口，下游网关在断流后建议延迟 3–5 秒查询，或按分钟级定时用 `request_ids` 批量补齐对账。

#### 4.5.2 数据库查询与索引设计（Rule 2 & Rule 8.3）
- **无需新增表或迁移**：`logs` 表已存在 `idx_logs_request_id`（`model/log.go:81`）。
- **跨三库 + ClickHouse 兼容查询**（复刻 `model/log.go:219-227` 已验证的防慢查询模式）：
  ```go
  // 不在 SQL 中加 ORDER BY created_at DESC / id DESC，
  // 防止 PostgreSQL 放弃 idx_logs_request_id 退化为全表倒序扫描（240 万行实测 40s -> 2ms）。
  tx := LOG_DB.WithContext(ctx).Model(&Log{}).
      Where("request_id IN ? AND token_id = ?", requestIDs, tokenId).
      Limit(len(requestIDs) * 4) // 单次请求重试通常 1-3 行，严格有界
  ```
  - 查出最多 `<= 200` 行后在 Go 内存中按 `CreatedAt DESC, Id DESC` 排序并执行 `formatUserLogs(logs, 0)`。
  - 列引用全部走 GORM 标准字段名，无方言专属语法，SQLite / MySQL >= 5.7.8 / PostgreSQL >= 9.6 / ClickHouse 全兼容。
  - 注意：`request_id` 过滤配合 `idx_logs_request_id` 具备极高选择性，无需对海量 `logs` 表新增大索引导致线上锁表/写放大。

---

## 5. 配置参数设计（Rule 12，精简为单开关）

为避免过多零碎开关增加运维成本，仅新增 **1 个总开关**，并复用既有保活开关：

- 新增配置模块 `setting/operation_setting/stream_usage_setting.go`（`config.GlobalConfig.RegisterSnapshot("stream_usage_setting", ...)`，热路径零锁原子快照）：

| 配置键（DB `options` key） | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `stream_usage_setting.enabled` | `bool` | `false` | **唯一新增开关（管理后台：`系统设置 → 请求策略 → 请求检查 → 流式异常与断流用量补全`）**。开启后自动以固定安全参数启用：1) 分层有界断流尾帧排空（终态前兆 `5000ms`、已建流非终态短窗 `500ms`，覆盖通用受管流、原生严格 Claude 流与 AWS Bedrock EventStream，单实例并发上限 `512`、上限 64 帧 / 2 MiB）；2) 在线异常已计费流严格按对应厂商官方协议标准回传实际结算用量（退款流绝不发正用量，绝不向 `event: error` 注入非标准字段）。 |

- **不再新增保活开关**：直接复用既有 `模型设置 → 保活心跳（general_setting.ping_interval_enabled）`，开启时自动覆盖支持 SSE 心跳的流式格式（OpenAI Chat / Responses / Claude；排除 WebSocket Realtime 与 `DisablePing=true` 的原生 Gemini）。
- **无需开关的能力**：`openai.Adaptor` 按 `info.SupportStreamOptions` 保留 `stream_options`、`GET /api/log/token?request_id=` / `request_ids=` 查询直接默认生效。
- **持久化与管理端接入**：通过 `model/config_group.go`（`PUT /api/option/group`）、`service/settingsaccess/scopes.go`（`request-policies.filtering`）与前端 `web/src/features/system-settings/request-policies/request-checks-section.tsx` 完整打通，并同步更新全部 7 个前端语言包（`en`/`zh`/`zh-TW`/`fr`/`ja`/`ru`/`vi`）。

---

## 6. 关键边界情况与错误处理（Rule 9 & Rule 0）

| 边界场景 | 预期行为 |
|---|---|
| 我方超时触发（`relay_timeout`） | **绝不进入排空**，立刻关闭上游连接；若用户超时策略为 `charge` 或 `input`（`selected.TotalTokens > 0`），且开启 `billed_error_usage_mode`，则在 `relay_timeout` 终止错误帧前/内带上最终结算用量 |
| 上游错误且无有效交付（`UsageSource == "none"`，全额退款） | **绝不进入排空**；**绝不回传正用量**（无论 `billed_error_usage_mode` 如何配置） |
| 客户端断开且全局排空并发已满 | `atomic.Int64` 非阻塞失败，立即退回原立即关闭逻辑，不排队、不影响其他正常中转请求 |
| 排空过程中上游持续吐长文不给 usage | 触发 `maxPostDisconnectDrainFrames (64)`、`maxPostDisconnectDrainBytes (2 MiB)` 或 `drainTimeout` 任一上限即立刻关闭上游；不推进 `ReceivedOutput` 估算，回落到断开前的原估算口径 |
| 排空过程中发生 panic 或非法 JSON | 独立 `recover()` 兜底（Rule 0），记录调试/告警日志，静默退出排空并关闭上游，不影响正常 `FinalizeStreamUsage` 一次性结算 |
| 回复插件拦停（`reply_stopped`） | 不进入排空；按既有回复插件结算与错误帧逻辑处理 |
| Claude 在内容块未闭合时异常中断并计费 | 严格遵守 Anthropic 协议状态机，禁止在未关闭 block 时插入 `message_delta`，也不向 `event: error` 注入非标准字段，仅发纯标准 `event: error`（断连/未闭合场景的精确对账由 `GET /api/log/token?request_id=` 承接） |
| 开启后下游写用量帧时突然断连 | 捕获写错误并记录 `ErrorDelivered=false`，不再重试写第二次，结算保持不变（仍按已选定的 `selected` 一次性结算） |
| 下游持 A Token 的 Key 查 B Token 的 `request_id` | SQL 强制带 `AND token_id = ?`，返回空数组 `[]`，不泄露存在性 |
| `GET /api/log/token?request_id=` 在日志异步落盘前被调用 | 返回 `[]`，非报错；文档明确告知客户端重试退避（3–5s） |

---

## 7. Main Chain Impact（Rule 0 必填）

1. **同步执行（relay goroutine 上）**：
   - 正常完成的请求：仅多一次无锁原子快照读取（`GetStreamUsageSetting()`，纳秒级）和 `StreamSession` 内一个布尔状态维护（标记是否出现终态前兆）；**0 次额外 DB/Redis/网络 I/O，0 个新协程**。
   - 仅在配置开启且发生 `client_gone` 满足排空条件时，当前请求协程额外停留最多 `post_disconnect_drain_timeout_ms`（且拿到尾帧立即结束，典型 20–200ms），复用既有读者通道，**不新建 goroutine**。
   - 仅在配置开启且在线异常流实际产生计费时，终止写入阶段多写 1 帧 SSE（< 1 KiB）或往错误 JSON 附带 `usage` 字段。
2. **异步执行**：
   - 计费结算、消费日志、成本流水沿用既有异步队列，调用次数完全不变。
   - `GET /api/log/token?request_id=...` 属于管理/查询 API 路径，不在 AI 中转主链上。
3. **即时回滚 / 特性开关**：
   - 排空、在线异常用量回传、全协议 TTFB 保活三项均受 `stream_usage_setting.*` 热开关控制，关闭后下一个请求立即恢复原行为，无需重启或发版。
4. **30k → 100k RPM 影响推理**：
   - 正常请求路径延迟增量 < 1 μs。
   - 极端断流风暴（例如某大客户瞬间断掉 5000 个流）：`post_disconnect_drain_max_concurrent`（默认 512）硬上限会立刻截断多余排空，确保被短暂持有的上游连接数严格有界（<= 512），不会导致上游 HTTP 连接池耗尽或压垮正常流。

---

## 8. Shared Resource Audit（Rule 0 必填）

| 共享资源 | 本方案访问方式 | 主链是否共用 | 隔离与保护结论 |
|---|---|---|---|
| Redis | `GET /api/log/token` 沿用现有 `PublicQueryRateLimit` 限流键与 Token 缓存；**中转热路径无新增任何 Redis 访问** | 是（Token 缓存） | 零新增 key，零新增主链 Redis 往返 |
| 数据库 `logs` 表 | `GET /api/log/token?request_id=...` 只读查询，命中现有 `idx_logs_request_id`（无 DB 排序） | 否（主链异步写 `logs`，不读 `logs`） | 单次查询上限 200 行、~2ms，且受 `PublicQueryRateLimit` 限流；主链无新增 DB 读写 |
| 进程内配置快照 | 新增 `streamUsageSettingSnapshot`（`config.Snapshot`，原子指针读取） | 是（主链只读） | 无锁原子读，不与其他配置争锁 |
| 全局排空并发计数器 | 新增 `atomic.Int64`（`streamDrainInFlight`） | 是（仅 `client_gone` 时 CAS/Add） | 无锁原子计数，不持锁跨 I/O，绝不阻塞主链 |
| 上游 HTTP 连接池 | 排空期间推迟关闭最多 `post_disconnect_drain_max_concurrent` 条已断连请求的上游连接（最长 `drain_timeout_ms`） | 是（共享上游 `http.Transport`） | 通过默认 `near_terminal`（实际多在 <200ms 结束）+ 硬并发上限（512）+ 硬超时（5s）把连接池增量严格封顶，不饿死正常流量 |
| Goroutine / Worker 池 | 排空复用当前请求协程及既有读者协程；**不新增任何 goroutine 或 worker 池** | 是 | 零额外协程分配 |

---

## 9. Concurrency Analysis（Rule 8 必填）

在 **30,000 RPM（500 RPS）** 与 **100,000 RPM（1,667 RPS）** 下：
- **每请求增量**：DB 调用 `0`，Redis 调用 `0`，新增锁 `0`，新增 goroutine `0`。
- **连接池占用估算**：
  - 正常流（假设占 95%–99%）：零变化。
  - 假设极端情况 5% 请求发生 `client_gone`（100k RPM 时约 83 RPS）：
    - 在 `near_terminal` 模式下，仅终态附近断连触发排空，且尾帧通常在 100–300ms 内到达，稳态额外占用连接仅约 `10–25` 条；
    - 即使全部退化到满超时 5s，额外占用上限也被 `post_disconnect_drain_max_concurrent`（默认 512）严格钳死，远小于 100k RPM 网关的常规连接池容量。
- **内存占用估算**：
  - 单条排空流不累积正文，仅复用既有 4 KiB–200 MiB 有界帧扫描缓冲且总排空字节硬上限 2 MiB，峰值内存增量可控。
- **离线查询 `GET /api/log/token`**：支持单次 `request_ids` 最多 50 个批量查，单次 1 条 SQL（`IN (...)` 走 `idx_logs_request_id`），在 100k RPM 下下游即便全量对账也仅需 ~33 QPS（若只查异常/断流请求则 < 2 QPS），对日志库压力极低。

---

## 10. 测试设计（Test-First，Rule 15.2）

实现代码前先按以下矩阵编写单元测试与夹具测试（全离线 mock，不调用真实付费上游，Rule 15.4）：

1. **`openai.Adaptor` `stream_options` 保留测试**（`relay/channel/openai/`）：
   - `SupportStreamOptions=true` 的非 OpenAI/Azure 渠道（直接 Chat、Claude→Chat、Gemini→Chat）保留 `stream_options.include_usage=true`；
   - `SupportStreamOptions=false` 的渠道（含 OpenRouter）仍置 `StreamOptions=nil` 且 OpenRouter 仍保留 `usage: {"include": true}`。
2. **有界断开后排空矩阵**（`relay/helper/`、`relay/channel/openai/`、`relay/channel/claude/`、`relay/channel/gemini/`）：
   - **协议覆盖**：OpenAI Chat（`finish_reason` 后跟 `choices: []` usage 帧）、OpenAI Responses（`output_item.done` 后跟 `response.completed` 含 389k `cached_tokens`）、原生严格 Claude（`content_block_stop` 后跟 `message_delta` 最终 `output_tokens`）、Gemini（`finishReason` 后跟最终 `usageMetadata`）。
   - **范围与开关**：开关关闭（回归既有 `fork_responses_late_usage_loss_test.go` 全通过）、`near_terminal` 下中途断开不排空 vs 终态前兆后排空、`any_disconnect` 下中途断开短窗排空。
   - **硬边界**：超时截断、超帧数（64）截断、超字节（2 MiB）截断、并发上限（`max_concurrent=1`）满额时第二条立即跳过不阻塞、排空未拿到 usage 时绝不放大 `ReceivedOutput` 估算、我方 `relay_timeout` 绝不触发排空、上游 error 帧立即停止排空、排空后 `end_reason` 仍保持 `client_gone` 且结算走 `upstream`（保留缓存明细）。
3. **在线异常流回传用量矩阵**（`service/`、`relay/channel/openai/`、`relay/channel/claude/`、`relay/channel/gemini/`）：
   - **模式 × 计费结果交叉**：`"off"` / `"protocol_chunk"` / `"error_field"` ×（上游失败无交付退款 `TotalTokens=0` / 有效交付后上游中断 / 我方超时 `refund` / 我方超时 `input` / 我方超时 `charge`）。
   - **关键不变量**：退款流（`none`）任何模式都不发正用量；最后一帧始终是终止错误帧；无 `[DONE]`/`message_stop`/`response.completed`；Claude 内容块未关闭时不发非法 `message_delta`；回传的 `usage` 与 `FinalizeStreamUsage` 返回值逐字段一致；开启错误提示遮蔽规则时上游原文不泄露。
4. **全协议 TTFB 前保活测试**（`controller/`、`relay/helper/`）：
   - 开关关闭时仅 Claude 启动；开启后 OpenAI/Responses/Gemini 慢首字节发送 `: PING\n\n`；快速 400/429 错误在首拍前仍返回原 HTTP 状态码 JSON 而非 SSE。
5. **`GET /api/log/token` 按 `request_id` / `request_ids` 查询测试**（`model/`、`controller/`）：
   - 单查、批量查（1、50、51 边界）、无参数兼容旧行为、跨 `token_id` 隔离（查他人 `request_id` 返回空）、`formatUserLogs` 脱敏断言（无 `admin_info`/`root_info`/`channel_name`）、DryRun SQL 断言不含 `ORDER BY`（防 PostgreSQL 慢查询退化，复刻 `TestLogTraceByRequestIdQuery_DoesNotSortInDatabase`）。
6. **配置快照与管理端设置测试**（`setting/operation_setting/`）：默认值、边界钳制、非法枚举归一化、并发读写 `-race` 验证。
7. **上下游 `main` 渠道联调验收（Rule 15.4）**：部署验收时按“下游 `main` → 本分支 → 上游 `main` → 认证 mock”链路验证四协议（Chat / Responses / Claude / Gemini）在正常、终态前兆断流、在线异常计费、零交付退款、慢 TTFB 保活下的实际账单与回传用量一致性。

---

## 11. 实施状态与实际代码对照（Rule 7.4）

已完成 `upstream/main`（`65e80c796`）合并提交（`b274c3982`）及全部 5 项优化的测试先行实施与回归验证：

1. **优化一（`stream_options` 保留修复与上游兼容补齐）**：
   - `relay/channel/openai/adaptor.go` 改为按 `info.SupportStreamOptions` 保留或清空 `StreamOptions`；`relay/common/relay_info.go` 将 `ChannelTypeCustom`、`ChannelTypeMistral`、`ChannelTypeXinference`、`ChannelTypeThirdPartySD2` 纳入 `streamSupportedChannels`（OpenRouter 保持自身 `usage: {"include": true}`）。
   - `relay/common/stream_session.go` 与 `relay/channel/openai/usage.go` 为 `OpenAI` / `NewAPI` / `Sub2API` / `Custom` / `AdvancedCustom` / `vLLM` / `SGLang` 补齐 `usage.prompt_cache_hit_tokens` 与顶层 `usage.cached_tokens` 兼容回退（标准 `prompt_tokens_details.cached_tokens` 仍优先，非相关原生渠道如 Anthropic 不受影响）；单测见 `relay/channel/openai/stream_options_test.go`、`relay/channel/openai/cross_protocol_upstream_test.go`、`relay/common/stream_cache_evidence_test.go`。
2. **优化二（全协议分层有界断开后尾帧排空，含 AWS Bedrock）**：
   - 新增单一总开关配置快照 `setting/operation_setting/stream_usage_setting.go`（`stream_usage_setting.enabled`，默认关闭，固定安全参数：终态前兆 `5000ms` / 非终态已建流短窗 `500ms` / 并发 `512` / 64 帧 / 2 MiB），并在 `service/settingsaccess/scopes.go` 纳入 `request-policies.filtering` 作用域；单测见 `setting/operation_setting/stream_usage_setting_test.go`。
   - 新增无锁并发槽位与常量 `relay/common/stream_drain.go`、会话排空状态与预算计算 `relay/common/stream_session.go`（`SetDeferCloseOnClientFail`、`PostDisconnectDrainBudget`、`NeedsPostDisconnectDrain`、`ObserveDrainEvent`、`RecordPostDisconnectDrain`）及诊断字段 `relay/common/stream_diagnostic.go`；单测见 `relay/common/stream_drain_test.go`。
   - 在通用受管扫描器 `relay/helper/managed_stream.go`、原生严格 Claude 流处理器 `relay/channel/claude/strict_stream.go` 与 AWS Bedrock EventStream `relay/channel/aws/relay-aws.go`（通过 `context.WithoutCancel` + `context.AfterFunc` 在建流前仍即时取消、建流后断连走有界排空）接入分层有界排空（64 帧 / 2 MiB / `min(budget, remainingRelayDeadline)` 上限、`recover()` 兜底、不推进 `ReceivedOutput`、不改 `client_gone`）；全协议与边界单测见 `relay/channel/openai/post_disconnect_drain_test.go`、`relay/channel/claude/post_disconnect_drain_test.go`、`relay/channel/gemini/post_disconnect_drain_test.go`、`relay/channel/aws/post_disconnect_drain_test.go`。
3. **优化三（在线异常流按官方协议标准回传实际结算用量，含跨协议上游路径）**：
   - 新增严格协议格式化模块 `service/stream_billed_error_usage.go`，并重排 `service/stream_lifecycle.go` 与 `relay/channel/claude/strict_stream.go` 使 `selected` 用量先于终止错误帧计算；严格遵循各厂商官方协议（OpenAI Responses 原生 `event: response.failed` 带 `response.usage`；OpenAI Chat 仅在 `info.ShouldIncludeUsage=true` 时前置标准 `choices:[]` usage chunk；Claude 仅在 `message_start` 后且无未闭合块时前置无 `stop_reason` 的 `message_delta`，有未闭合块时只发纯标准 `event: error`；Gemini 前置 `usageMetadata` 且拆分 `thoughtsTokenCount`）；绝不在任何协议的 `event: error` 上注入非标准字段，退款流（`UsageSource=="none"` / `TotalTokens==0`）绝不发正用量。
   - 同步补齐跨协议转换路径：`relay/channel/claude/relay_responses.go`、`relay/channel/gemini/relay_responses.go`、`relay/channel/openai/responses_via_chat.go` 在已产出并计费的失败流调用 `service.FailResponsesStream` 前写入 `state.SetUsage(...)`（零输出退款流不写正用量）；`relay/channel/openai/chat_via_responses.go` 在流式失败时改为按协议输出标准 SSE 帧（覆盖 Chat / Claude / Gemini，不再输出裸 `c.JSON`）。
   - 单测见 `relay/channel/openai/billed_error_usage_test.go`、`relay/channel/openai/cross_protocol_upstream_test.go`、`relay/channel/claude/billed_error_usage_test.go`、`relay/channel/claude/relay_responses_usage_test.go`、`relay/channel/gemini/billed_error_usage_test.go`、`relay/channel/gemini/relay_responses_usage_test.go`。
4. **优化四（全协议 TTFB 前保活）**：`controller/relay.go` 通过 `shouldStartPreFirstByteKeepAlive` 直接复用既有 `general_setting.ping_interval_enabled`，开启时覆盖全部 SSE 格式（排除 Realtime WebSocket）；单测见 `controller/relay_keepalive_test.go`。
5. **优化五（`GET /api/log/token` 按 `request_id` / `request_ids` 精确对账查询）**：`model/log.go` 新增 `GetLogByTokenIdAndRequestIdsWithContext`（无 DB 侧 `ORDER BY`，命中 `idx_logs_request_id`，Go 内存排序并经 `formatUserLogs` 脱敏），`controller/log.go` 新增 `request_id` / `request_ids`（最多 50 个、单值最长 64 字符）与可选 `type` 校验；单测见 `model/log_token_request_id_test.go`、`controller/log_token_request_id_test.go`。
6. **管理端前端与持久化已打通**：在 `系统设置 → 请求策略 → 请求检查`（`web/src/features/system-settings/request-policies/request-checks-section.tsx`）新增单一开关 `流式异常与断流用量补全`（`stream_usage_setting.enabled`），通过 `PUT /api/option/group` + `model/config_group.go` + `request-policies.filtering` 作用域持久化并实时发布配置快照；7 个语言包已通过 `i18n:sync` 同步完成；全协议 TTFB 保活直接复用现有 `模型设置 → 保活心跳（general_setting.ping_interval_enabled）`。
