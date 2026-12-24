# 上游倍率获取统一化与优化设计

状态：**已实现**（2026-12-17；D1、D2 均按推荐方案 A 确认并实施）

关联文档：
- [price-monitor-channel-cost-check.md](price-monitor-channel-cost-check.md)（价格巡检：上游分组倍率与成本系数核对）
- [channel-cost-monitor.md](channel-cost-monitor.md)（渠道成本监控：倍率自动跟随与异常熔断）
- [sub2api-upstream-support.md](sub2api-upstream-support.md)（Sub2API 倍率接口与限额）

---

## 1. 目标与范围

### 1.1 目标

将当前分散在**价格巡检**（`controller/price_monitor_channel_cost.go`、`controller/price_monitor_sub2api.go`）与**渠道成本监控**（`controller/channel_cost_monitor.go`、`controller/channel_cost_monitor_task.go`）中的两套上游倍率获取逻辑，收敛为**单一统一的采集器与观测模型**，同时修复核查中发现的跨系统口径冲突、多密钥盲区、指纹不一致和刷新滞后问题：

1. **采集逻辑统一**：密钥提取、URL 规范化、主机分组、NaN/Inf 数值校验、NewAPI/Sub2API 采集、多密钥轮转与聚合、429 同主机熔断、错误原因枚举全部收口到一套实现。
2. **消除多密钥盲区与坏 Key 阻断**：
   - 价格巡检不再硬截断前 5 把密钥，改为与成本监控共用同一多密钥覆盖策略；NewAPI 令牌列表完整且无脱敏冲突时在内存中一次覆盖全部启用密钥，仅在需要逐把网络请求（`/api/token/search`、Sub2API billing）时按每轮 5 把轮转。
   - 多密钥渠道中单把失效/未分组密钥（`key_not_in_account`、Sub2API 401/403）不再阻断同渠道其余有效密钥的倍率采集与熔断判定。
3. **打通两套系统的数据新鲜度与口径**：
   - 修复价格巡检「采用上游倍率」写入错误指纹的 Bug（`GetChannelById(..., false)` 漏查 `key`）。
   - 解决 Sub2API 高峰倍率在价格巡检与成本监控之间的口径冲突。
   - 价格巡检复用成本监控 10 分钟内采集的新鲜观测，减少重复上游请求；成本监控观测到倍率变化并落库后，自动触发价格巡检快照就地重算，消除最长 6 小时的亏损判定/保本下限盲窗。
4. **日志补充路径补齐**：日志补充支持多密钥回退、渠道代理及 `TLSInsecureSkipVerify`，并在价格巡检前端补齐 `challenge` 原因展示。

### 1.2 明确不做

- 不改动 AI 转发主链路（relay）、计费结算公式或渠道选择逻辑。
- 不新增数据库表、不新增迁移列（零 schema 变更）。
- 不新增自动登录 / 绕过 CF 或 Turnstile 人机验证逻辑。
- 不改动 `ratio_sync.go` 的模型价格/列表价抓取协议（仅复用统一的启用密钥提取与 URL 规范化 helper）。

---

## 2. 现有逻辑与相关路径核查（Existing Logic and Related-Path Findings）

以下均经直接读取当前代码逐项核实：

### 2.1 两套并行的上游倍率采集链路

| 维度 | 价格巡检（`price_monitor_channel_cost.go` / `price_monitor_sub2api.go`） | 渠道成本监控（`channel_cost_monitor.go` / `channel_cost_monitor_task.go`） |
|---|---|---|
| 采集入口 | `resolvePriceMonitorUpstreamRatios` → `resolvePriceMonitorChannelRatio` | `runChannelCostMonitorTask` / `triggerChannelCostMonitor` → `channelCostMonitorCollector.collect` |
| 触发频率 | 跟随价格巡检 + `UpstreamRatioRefreshHours`（默认 6h） | 每 10 分钟定时任务 + 开启监控立即采集 |
| 持久化位置 | 主节点 `snapshot.json`（`PriceMonitorSnapshot.ChannelCosts`） | 主库 `channel_cost_monitors` 表（`last_ratio`、`baseline_ratio`、`observation`） |
| 消费方 | 成本系数核对页、亏损判定（`price_monitor_loss.go`）、改价预览与保本下限（`price_monitor_pricing.go`）、场景试算（`price_monitor_evaluate.go`） | 成本自动跟随、异常上涨熔断、渠道抽屉与列表状态 |

### 2.2 已核实的 8 项缺陷与分歧

1. **「采用上游倍率」写入错误基线指纹（实测 Bug）**
   - `controller/price_monitor_channel_cost_http.go:56` 用 `model.GetChannelById(channelId, false)` 查询渠道，`selectAll=false` 会 `Omit("key")`（`model/channel.go:630`），导致 `channel.Key == ""`。
   - 同文件第 72 行随即调用 `priceMonitorRatioSourceFingerprint(channel)` 并传给 `model.AdoptChannelCostUpstreamRatio`，把**空密钥算出的指纹**写进 `channel_cost_monitors.baseline_fingerprint`。
   - 10 分钟后成本监控用 `GetChannelById(id, true)`（带真实 `Key`）运行时必然判定指纹不匹配，重复触发基线重设。

2. **启用密钥筛选不一致 + 价格巡检多密钥 >5 把永久盲区**
   - `channelCostMonitorEnabledKeys`（`controller/channel_cost_monitor.go:98-112`）未检查 `channel.ChannelInfo.IsMultiKey`，若单密钥渠道残留历史 `MultiKeyStatusList[0]` 非启用记录会被误跳过；`priceMonitorEnabledKeys`（`controller/price_monitor_channel_cost.go:807-823`）正确检查了 `IsMultiKey`。
   - `priceMonitorOfficialResolver.fetch`（`:723-726`）与 `priceMonitorSub2APIProber.fetch`（`price_monitor_sub2api.go:411-413`）硬截断 `keys[:5]`，第 6 把及之后的密钥在价格巡检中**永远不会被检查**。若第 6 把密钥处于高倍率分组，价格巡检算出的实测成本与保本下限会系统性偏低。

3. **多密钥部分失败行为相反（成本监控被单把坏 Key 阻断）**
   - 价格巡检中，单把密钥返回 `key_not_in_account`（`price_monitor_channel_cost.go:750`）或 Sub2API 401/403（`price_monitor_sub2api.go:441-446`）会跳过该密钥、继续聚合其余有效密钥，仅全部失败才报错。
   - 成本监控中，`collectNewAPI`（`channel_cost_monitor.go:150-152,184`）和 `collectSub2API`（`:232-235,267`）遇到任意一把无效/未分组密钥即置 `failure` 并让整渠道采集返回错误，导致其余有效密钥即便发生倍率暴涨也**无法更新成本或触发熔断**。

4. **Sub2API 高峰倍率跨系统口径冲突 + `NaN`/`Inf` 缺少防御**
   - 价格巡检写入 `UpstreamRatio = sub2apiWorstCaseRatio(billing)`（含高峰倍率 `resolved × max(1, peak)`）；成本监控按基础倍率 `ResolvedRateMultiplier` 跟随（`channel-cost-monitor.md` D2）。
   - 结果：当 Sub2API 开启高峰倍率（例如基础 `0.8`、高峰 `×2`）时，成本监控将 `cost_ratio` 与 `baseline_ratio` 设为 `0.8`，价格巡检标为 `cost_low`（对比 `1.6`）；管理员在价格巡检点击「采用上游倍率」后，`AdoptChannelCostUpstreamRatio` 将 `cost_ratio` 和 `baseline_ratio` 同时改为 `1.6`，10 分钟后成本监控采到 `0.8`（相对 `1.6` 下降 50%）立刻进入 `confirm / ratio_decreased` 状态。
   - `sub2apiWorstCaseRatio`（`price_monitor_sub2api.go:138-153`）、`priceMonitorOfficialResolver.load`（`price_monitor_channel_cost.go:682`）、`priceMonitorLogItemRatio`（`:868-873`）均未校验 `math.IsNaN` / `math.IsInf`（及 `PeakRateMultiplier < 0`）；若上游返回非法浮点，`common.Marshal(snapshot)` 会直接失败导致整轮快照无法落盘。

5. **两份状态完全隔离：成本监控已发现涨价，价格巡检仍用 6 小时旧倍率**
   - 成本监控每 10 分钟更新 `channel_cost_monitors`；价格巡检每 6 小时（`UpstreamRatioRefreshHours`）独立重查上游写入 `snapshot.json`。
   - 成本监控检测到上游倍率从 `0.5 → 1.2` 并自动改成本或熔断后，价格巡检既不复用成本监控的新结果，也不被通知重算，长达数小时内仍按 `0.5` 计算亏损与改价保本下限。
   - 同时价格巡检对已开启成本监控的渠道重复请求上游，浪费上游限流配额。

6. **主机分组、BaseURL 尾 `/v1`、429 熔断与代理不一致**
   - **主机分组**：`channel_cost_monitor_task.go:76-82` 对 NewAPI 按 `priceMonitorAccountBaseURL`（含 `AccountBalanceURL`）分组串行；`price_monitor_channel_cost.go:279` 仍按 `channel.GetBaseURL()` 分组，多个转发地址共用同一账号余额地址时会并发打同一上游主机。
   - **BaseURL 尾 `/v1`**：`service/upstream_log.go:298` 会剥离末尾 `/v1`，而 `priceMonitorAccountBaseURL`、`priceMonitorSub2APIProber.fetch`、`collectSub2API` 只剥离尾 `/`；若渠道 `BaseURL` 含 `/v1`，请求会打到 `/v1/api/token/` 或 `/v1/v1/sub2api/billing` 返回 404。
   - **同主机 429 熔断**：`channel_cost_monitor_task.go:103-110` 收到 `rate_limited` 后未停止该主机本轮剩余渠道（与 `channel-cost-monitor.md` §8 约定不符）；`price_monitor_channel_cost.go:325-327` 收到 429 后仅将 `logBudget` 归零，未跳过该主机其余渠道的官方/Sub2API 请求。
   - **日志补充路径**：`fetchPriceMonitorLogGroupRatio`（`price_monitor_channel_cost.go:829-862`）仅试 `keys[0]`，且 `service.QueryUpstreamLogs`（`service/upstream_log.go:268`）未支持渠道 `Proxy` 与 `common.TLSInsecureSkipVerify`。

7. **错误原因枚举缺口**
   - `priceMonitorUpstreamErrorReason`（`price_monitor_channel_cost.go:524-526`）返回字面量 `"challenge"`，但 `priceMonitorRatioReason*` 常量、前端 `PriceMonitorRatioReason` 类型（`web/src/features/system-settings/types.ts:243`）与 `ratioReasonText`（`price-monitor-channel-costs.tsx:53`）均缺失该值，价格巡检页直接展示英文原始码 `challenge`。

8. **非 Sub2API 渠道类型在成本监控中被禁止选 `sub2api`**
   - 价格巡检已支持将配置为 OpenAI/Claude 类型的渠道自动识别并按 Sub2API 采集倍率（`sub2api-upstream-support.md` D4）；而成本监控在 `channel_cost_monitor.go:77-79` 与 `channel_cost_monitor_http.go:102-105` 强制要求只有 `ChannelTypeSub2API` 才能选择 `platform=sub2api`。

---

## 3. 统一方案设计

### 3.1 新增统一采集层：`controller/upstream_ratio_collector.go`

将所有上游倍率采集能力收敛到单一内部组件 `upstreamRatioCollector`，价格巡检与渠道成本监控均通过同一接口调用，仅通过 `upstreamRatioCollectOptions` 表达各自的业务策略差异：

```text
价格巡检 (runPriceMonitorCheck)             渠道成本监控 (runChannelCostMonitorTask / trigger)
            │                                              │
            ▼                                              ▼
  [复用成本监控新鲜观测(若未过期且指纹匹配)]    [按平台显式采集: NewAPI / Sub2API]
            │ (未命中则采集)                                │
            └──────────────► upstreamRatioCollector ◄──────┘
                                 │
          ┌──────────────────────┼──────────────────────┐
          ▼                      ▼                      ▼
   NewAPI 官方接口         Sub2API Billing         NewAPI 日志补充
  (同账号缓存+全量匹配    (进程级滑动限额+同轮复用   (仅价格巡检开启;
   +缺失键 5 把轮转)       +5 把轮转窗口)            支持代理+多密钥回退)
```

#### 核心数据结构

1. **统一启用密钥与 URL/主机规范化**：
   - `enabledChannelKeys(channel *model.Channel) []indexedChannelKey`：统一检查 `channel.ChannelInfo.IsMultiKey` 与 `MultiKeyStatusList`；替代 `priceMonitorEnabledKeys` 与 `channelCostMonitorEnabledKeys`（`priceMonitorEnabledKeys` 保留薄包装或直接复用其值列表）。
   - `normalizeUpstreamAPIBaseURL(raw string) string`：去空白、去尾 `/`、去尾 `/v1`（循环清理尾部 `/` 后若以 `/v1` 结尾则去掉 `/v1`）。
     - **兼容性说明**：`priceMonitorRatioSourceFingerprint` 继续使用与既有测试兼容的归一化规则（无 `/v1` 的地址摘要完全不变），不导致升级后全量基线重设。
   - `upstreamCollectionHost(channel *model.Channel, preferAccountURL bool) string`：NewAPI（或有账号凭证且未识别为 Sub2API）按 `priceMonitorAccountBaseURL(channel)` 提取主机，其余按 `channel.GetBaseURL()` 提取主机。价格巡检与成本监控共用，彻底消除共用 `AccountBalanceURL` 时的并发打上游问题。
   - `isFiniteNonNegative(v float64) bool`：统一校验 `!math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0`，覆盖 NewAPI groups、NewAPI logs、Sub2API `ResolvedRateMultiplier` 与 `PeakRateMultiplier`。

2. **统一观测结果 `upstreamRatioObservation`**：
   ```go
   type upstreamKeyRatioObservation struct {
       Index          int      `json:"index"`
       Group          string   `json:"group,omitempty"`
       BaseRatio      *float64 `json:"base_ratio,omitempty"`
       Ratio          *float64 `json:"ratio,omitempty"` // 兼容既有 channel_cost_monitors.observation JSON（等于 BaseRatio）
       Reason         string   `json:"reason,omitempty"`
       PeakMultiplier *float64 `json:"peak_multiplier,omitempty"`
       PeakWindow     string   `json:"peak_window,omitempty"`
   }

   type upstreamRatioObservation struct {
       ok             bool
       baseRatio      float64  // 实际基础倍率（Sub2API=resolved_rate_multiplier；NewAPI=分组最高倍率）
       worstCaseRatio float64  // 最坏情况倍率（Sub2API 高峰>1 时=base×peak；否则等于 baseRatio）
       group          string
       groups         []string
       source         string   // official / sub2api / log
       kind           string   // new-api / sub2api
       reason         string   // 统一枚举（含 challenge）
       peakMultiplier *float64
       peakWindow     string
       nextKeyCursor  int
       keys           []upstreamKeyRatioObservation
   }
   ```
   - 同一份采集结果同时携带 `baseRatio` 与 `worstCaseRatio`：
     - **成本监控**始终消费 `baseRatio`（保持 D2 约定：高峰倍率不叠加进基础成本，只保留 `peak_multiplier` / `peak_window` 展示）；
     - **价格巡检亏损判定与保本下限**始终消费 `worstCaseRatio`（按最坏情况保护平台不亏钱）；
     - **价格巡检成本系数核对与「采用上游倍率」**的口径见 §7 决策点 **D1**。

3. **统一多密钥覆盖与轮转策略**：
   - **状态延续**：`upstreamRatioRotationState{NextKeyCursor int, Keys []upstreamKeyRatioObservation}` 同时保存在：
     - `channel_cost_monitors.observation`（已有 JSON 字段，向后兼容）；
     - `PriceMonitorChannelCost` 的快照字段（`KeyObservations` / `NextKeyCursor`，仅存主节点本地 `snapshot.json`，对外接口响应与分享页均剥离）。
   - **NewAPI 快速全量匹配 + 限额轮转**：
     - 当 `/api/token/` 令牌列表 `account.complete == true` 时，优先对**全部启用密钥**做纯内存脱敏匹配（0 次额外 HTTP 请求）；只有命中脱敏冲突需要调 `/api/token/search` 的密钥，或 `account.complete == false` 时的未命中密钥，才计入每轮最多 `priceMonitorOfficialMaxKeys`（5）次网络搜索预算并推进 `NextKeyCursor`。
     - 结果：绝大多数 NewAPI 多密钥渠道（令牌数 ≤ 1000 且无脱敏冲突）**首轮即覆盖 100% 启用密钥**，无需等两轮；超大规模账号仍严格受每轮 5 次搜索保护，不触发 `SearchRateLimit`。
   - **Sub2API 轮转窗口**：
     - 每轮最多请求 5 把密钥，复用 `priceMonitorSub2APIRun` 与 `priceMonitorSub2APIKeyLimiter`（保留既有 10 / 15 / 20 三级预留限额，不改变防封禁边界）。
     - 合并当前轮新观测与上轮未过期且同指纹的已知密钥观测（剔除本地已禁用的密钥），取所有有效启用密钥的最大值。
   - **部分密钥失败策略（统一）**：
     - 对单把密钥可独立失效的原因（NewAPI：`key_not_in_account`；Sub2API：`credential_rejected`、`sub2api_no_group`）：记录在该密钥的 `upstreamKeyRatioObservation.Reason` 中并继续检查窗口内其他密钥；只要所有已知启用密钥中**至少有一把有效**，即返回成功与有效密钥的最高倍率（不阻断成本跟随与熔断）；全部启用密钥均失效时才返回该失败原因。
     - 对账号级/主机级/语义阻断错误（`rate_limited`、`challenge`、`unavailable`、`not_supported`、`platform_mismatch`、`auto_group`、`group_missing`、`waiting`）：立即终止该渠道本轮采集并返回该原因。

4. **统一同主机 429 熔断**：
   - `runChannelCostMonitorTask` 与 `resolvePriceMonitorUpstreamRatios` 在任一渠道返回 `rate_limited` 时，立即停止向该主机发送本轮剩余渠道的请求：
     - 价格巡检中该主机后续渠道标记 `waiting`（不更新 `AttemptedAt`，下轮优先）；
     - 成本监控中该主机后续渠道本轮直接跳过（不增加 `FailCount`、不覆盖原状态，10 分钟后下轮重试）。

5. **日志补充路径优化（价格巡检专用回退）**：
   - `service.UpstreamLogCredential` 新增可选字段 `Proxy string`；`service/upstream_log.go` 按代理获取隔离客户端（无代理时复用专用 `upstreamLogClient`，并同步应用 `common.TLSInsecureSkipVerify`）。
   - `fetchPriceMonitorLogGroupRatio` 传入渠道代理，并在首把密钥返回 `no_consume_log` 或 `credential_rejected` 时继续尝试下一把启用密钥（最多在剩余主机日志配额内尝试至多 3 把；遇到 `rate_limited`、`not_supported`、`unavailable`、`waiting` 立即停止），每发起一次真实日志查询扣减一次主机 `logBudget`。

---

### 3.2 两套系统的数据联动与一致性

#### 3.2.1 修复 `UpdatePriceMonitorChannelCostRatio` 指纹 Bug
- `controller/price_monitor_channel_cost_http.go:56` 将 `model.GetChannelById(channelId, false)` 改为 `model.GetChannelById(channelId, true)`，确保 `AdoptChannelCostUpstreamRatio` 写入的 `baseline_fingerprint` 与成本监控及价格巡检快照完全一致。

#### 3.2.2 价格巡检复用成本监控新鲜观测
- `runPriceMonitorCheck` 在调用 `resolvePriceMonitorUpstreamRatios` 前，一次性批量查询 `model.GetChannelCostMonitors(channelIDs)`（表极小、每渠道一行，不进 relay 链路）。
- 对任意已启用成本监控且满足以下全部条件的渠道：
  - `monitor.LastSuccessAt > 0`
  - `monitor.BaselineFingerprint == currentFingerprint`
  - `monitor.LastSuccessAt >= previousCost.ObservedAt`
  - `now - monitor.LastSuccessAt < UpstreamRatioRefreshHours`（且未超 `UpstreamRatioMaxAgeDays`）
- 直接从 `monitor`（及其 `observation` JSON）投影出 `PriceMonitorChannelCost`（含 `BaseRatio` / `WorstCaseRatio`、分组、高峰信息、`ObservedAt = monitor.LastSuccessAt`、`RatioSource`、`UpstreamKind`），**跳过本次上游网络请求**。
- 即使 `monitor.LastSuccessAt` 已超过刷新间隔但仍比快照更新，也在重取失败时优先沿用更新的未过期观测。

#### 3.2.3 成本监控变化后即时同步价格巡检快照
- 当 `handleChannelCostMonitorSideEffects`（定时任务与立即采集共用）或 `ConfirmChannelCostMonitor` 导致以下任一事件时：
  - 成本监控观测到新的有效倍率（相对之前 `LastRatio` 变化，或首次取得有效倍率）
  - 成本监控自动更新了 `cost_ratio`（`outcome.updated`）或触发熔断（`outcome.tripped`）
  - 管理员确认了新倍率（`ConfirmChannelCostMonitor`）
- 异步（或在确认接口内同既有 `refreshPriceMonitorAfterChange` 同步）调用 `refreshPriceMonitorSnapshotInPlace()`（仅主节点执行，已有 `priceMonitorRefreshMu` 串行保护与 `priceMonitorRefreshPending` 补算机制）。
- `recomputePriceMonitorSnapshot`（`controller/price_monitor_refresh.go`）在重算前，合并 `channel_cost_monitors` 中同指纹且 `LastSuccessAt > cost.ObservedAt` 的更新观测到 `next.ChannelCosts`，再重算核对状态、亏损判定与保本下限。
- **效果**：成本监控每 10 分钟检测到上游涨价后，价格巡检快照中的上游倍率、亏损风险标记和改价保本下限**立即更新**，不再等待 6 小时刷新窗口。

---

## 4. API 契约、数据结构与配置变化

### 4.1 API 契约

不新增 HTTP 端点，不破坏既有字段兼容：

- `GET /api/price_monitor/channels`：
  - `items[].reason` 新增枚举值 `"challenge"`（前端补齐 7 语言翻译）。
  - `items[]` 新增可选字段 `base_upstream_ratio?: number`（仅在 Sub2API 高峰倍率 > 1、且 D1 选择方案 A2 时用于向前端与「采用上游倍率」区分基础倍率与最坏倍率；若 D1 选择方案 A1 则 `upstream_ratio` 为基础倍率、`effective_upstream_ratio` 或现有亏损字段体现高峰最坏倍率，具体见 §7 D1）。
  - 快照内部轮转字段 `KeyObservations` / `NextKeyCursor` 在 `priceMonitorChannelCostList` 输出前清空，不随接口外发。
- `PUT /api/price_monitor/channels/:id/cost_ratio`：
  - `source="upstream"` 时读取完整渠道计算正确指纹；若渠道为 Sub2API 且带高峰倍率，写入 `channel_cost_monitors.baseline_ratio` 的值与成本监控口径严格对齐（见 §7 D1）。
- `PUT /api/channel/:id/cost_monitor`：
  - 若确认 D2，允许非 Sub2API 渠道类型选择 `platform="sub2api"`；`ChannelTypeSub2API` 仍锁定只能为 `sub2api`。

### 4.2 数据模型与快照

- **数据库**：无新表、无新列、无迁移。
- **价格巡检快照**：
  - `PriceMonitorChannelCost` 新增：
    - `BaseUpstreamRatio *float64`（可选，仅在基础倍率与最坏倍率不同时非空，向后兼容旧快照）；
    - `NextKeyCursor int`、`KeyObservations []upstreamKeyRatioObservation`（仅主节点快照文件持久化，API 响应剥离）。
  - `priceMonitorMatrixVersion` 递增 `24 → 25`，升级后首轮自动重检并按 `priceMonitorCostsDueNow` 立即刷新一次全渠道倍率（复用已有的平滑升级路径）。

### 4.3 配置参数

不新增配置项；沿用 `price_monitor_setting` 既有 `upstream_ratio_refresh_hours`、`upstream_log_queries_per_host`、`upstream_ratio_max_age_days`、`channel_cost_monitor_enabled`。

---

## 5. 错误处理策略

| 场景 | 行为 |
|---|---|
| 上游返回 CF / Turnstile / 人机验证 | 统一枚举 `challenge`；价格巡检与成本监控均展示明确人工处理文案，不重试绕过 |
| 上游返回 429 | 统一枚举 `rate_limited`；本轮立即停止该主机后续请求；价格巡检不计已尝试（下轮优先），成本监控跳过同主机其余渠道 |
| 上游返回 `NaN` / `Inf` / 负倍率 | 视为非法响应（`ratio_invalid` / `unavailable`），绝不写入快照或成本表，避免破坏 JSON 序列化 |
| 多密钥中部分密钥失效（401/403/不在账号） | 记入该密钥观测详情，继续聚合其余有效密钥；仅全部失效时报错 |
| `AccountBalanceURL` 或 `BaseURL` 带尾 `/v1` | 规范化剥离 `/v1` 后再拼接 `/api/...` 或 `/v1/sub2api/billing` |
| 成本监控触发价格巡检就地重算失败 | 只记系统日志，不影响成本监控写入与状态转换 |
| 价格巡检读取 `channel_cost_monitors` 失败 | 降级为正常从上游采集，不阻断巡检 |

---

## 6. Main Chain Impact / Shared Resource Audit / Concurrency Analysis

### 6.1 Main Chain Impact（Rule 0）
- **同步在 relay goroutine 上**：**零改动、零新增开销**。relay 仅沿用既有 `GetChannelCostRatio` 缓存读取路径。
- **异步 / 非转发**：全部采集、聚合、轮转、快照重算均运行在主节点后台任务或管理员请求中；成本监控触发的快照重算受 `priceMonitorRefreshMu` 串行保护，panic 由既有 recover 捕获。

### 6.2 Shared Resource Audit
| 资源 | 本次变更 | relay 是否访问 | 冲突与隔离 |
|---|---|---|---|
| `channel_cost_monitors` | 价格巡检每轮新增 1 次批量只读查询（`WHERE channel_id IN (...)`）；就地重算时 1 次批量只读 | 否 | 表极小（每渠道一行），无锁竞争 |
| `channel_cost_configs` | 仅修复「采用上游倍率」指纹并对齐 Sub2API 基线，写入路径与缓存失效不变 | 是（只读缓存） | 无新增访问 |
| `channels` | `UpdatePriceMonitorChannelCostRatio` 改为 `selectAll=true` 读单行（管理接口，低频） | 是（读缓存） | 按主键单行只读，无锁竞争 |
| `snapshot.json` 与 `priceMonitorStore` | 成本监控倍率变化时触发既有就地重算 | 否 | 沿用 `priceMonitorRefreshMu` + `SaveIfCheckedAt` |
| HTTP 客户端与代理池 | 日志补充复用隔离客户端/渠道代理 | 否 | 不共用 relay 连接池 |
| `priceMonitorSub2APIKeyLimiter` | 继续共用进程级滑动窗口（10 / 15 / 20 三级上限） | 否 | 统一入口更易防重复请求 |

### 6.3 Concurrency Analysis（100k RPM）
- relay 链路：每请求新增 0 次 DB、0 次 Redis、0 把锁、0 个 goroutine。
- 后台任务：价格巡检复用成本监控新鲜观测后，对开启成本监控的渠道**上游请求数净减少**；NewAPI 完整列表一次内存匹配全部启用密钥，0 次新增上游请求。

---

## 7. 已确认的决策点

- **D1（选 A）**：Sub2API 开启高峰倍率时，价格巡检「成本系数核对」与「渠道成本监控」统一按基础倍率 `upstream_ratio`（`resolved_rate_multiplier`），避免跨系统误报与基线震荡；亏损判定、保本下限与试算仍按高峰最坏倍率 `effective_upstream_ratio`（`resolved × max(1, peak)`）保护平台不亏钱。核对页同步展示高峰时段、倍率及保本计价倍率。
- **D2（选 A）**：渠道成本监控允许非 `Sub2API` 类型渠道（如 OpenAI/Claude 渠道接入 Sub2API 上游）选择 `platform = sub2api`；`ChannelTypeSub2API` 仍锁定为 `sub2api`。

## 8. 实现与验证记录（2026-12-17）

### 8.1 实现落点

- [service/upstream_log.go](../../service/upstream_log.go)：`UpstreamLogCredential` 新增 `Proxy` 字段；无代理时延迟初始化专用客户端以遵守 `common.TLSInsecureSkipVerify`，有代理时沿用 `GetHttpClientWithProxy` 并保留超时约束。
- [controller/upstream_ratio_collector.go](../../controller/upstream_ratio_collector.go)：新增统一采集层 `upstreamRatioCollector` 及共用辅助函数（`enabledChannelKeys`、`normalizeUpstreamAPIBaseURL`、`upstreamCollectionHost`、`isValidUpstreamRatio`、`sub2apiRatioBreakdown`、`projectCostMonitorToPriceMonitorCost`）。
- [controller/price_monitor_channel_cost.go](../../controller/price_monitor_channel_cost.go)、[controller/price_monitor_sub2api.go](../../controller/price_monitor_sub2api.go)：价格巡检 NewAPI / Sub2API / 日志补充全部接入统一采集层；新增 `EffectiveUpstreamRatio` 与快照内部多密钥轮转状态（`NextKeyCursor` / `KeyObservations`，API 输出剥离）；按 `AccountBalanceURL` 主机分组；同主机 429 熔断；补齐 `challenge` 常量；复用成本监控新鲜观测（`resolvePriceMonitorUpstreamRatiosWithMonitors`）。
- [controller/channel_cost_monitor.go](../../controller/channel_cost_monitor.go)、[controller/channel_cost_monitor_task.go](../../controller/channel_cost_monitor_task.go)、[controller/channel_cost_monitor_http.go](../../controller/channel_cost_monitor_http.go)：移除重复采集/密钥筛选逻辑，全面接入 `upstreamRatioCollector`；允许非 Sub2API 渠道选 `sub2api`（D2-A）；单把坏 Key 不阻断有效密钥聚合与熔断；同主机 429 跳过本轮剩余渠道；倍率变化/自动更新/熔断/人工确认后触发价格巡检快照就地重算。
- [controller/price_monitor_channel_cost_http.go](../../controller/price_monitor_channel_cost_http.go)：`UpdatePriceMonitorChannelCostRatio` 改为 `GetChannelById(channelId, true)`，修复「采用上游倍率」写入空密钥指纹的 Bug。
- [controller/price_monitor_loss.go](../../controller/price_monitor_loss.go)、[controller/price_monitor_task.go](../../controller/price_monitor_task.go)、[controller/price_monitor_refresh.go](../../controller/price_monitor_refresh.go)、[controller/price_monitor.go](../../controller/price_monitor.go)：亏损判定与保本下限消费 `cost.effectiveUpstreamRatio()`；快照版本升级至 25；巡检与就地重算均合并更新的 `channel_cost_monitors` 观测；避免 `buildPriceMonitorLossContexts` 在已有核对记录时重复查询 `GetChannelCostRatio`。
- 前端：[types.ts](../../web/src/features/system-settings/types.ts)、[price-monitor-channel-costs.tsx](../../web/src/features/system-settings/models/price-monitor-channel-costs.tsx) 及 7 语言 locale 文件补齐 `challenge` 原因文案与高峰保本倍率说明。

### 8.2 验证结果

- 新增回归用例 [controller/upstream_ratio_collector_test.go](../../controller/upstream_ratio_collector_test.go) 与 [price-monitor-channel-costs.test.tsx](../../web/src/features/system-settings/models/__tests__/price-monitor-channel-costs.test.tsx)，并同步更新 [price_monitor_sub2api_test.go](../../controller/price_monitor_sub2api_test.go)、[channel_cost_monitor_test.go](../../controller/channel_cost_monitor_test.go)、[channel_cost_monitor_integration_test.go](../../controller/channel_cost_monitor_integration_test.go)。
- 后端：`go test ./controller -count=1 -run "PriceMonitor|ChannelCostMonitor|Sub2API|EnabledChannelKeys|NormalizeUpstreamAPIBaseURL|NewAPICollector|CollectorPartialKeyFailure|UpstreamRatio|LogFallback"`、`go build ./...`、`go vet ./...` 全部通过（未设置 `SQL_DSN`，需外置数据库的集成用例跳过；隔离 SQLite 覆盖了指纹修复、非 Sub2API 渠道开启 sub2api 监控及同主机 429 跳过）。
- 前端：修改文件 `oxlint`（0 error / 0 warning）、`bun run typecheck`、4 个 Vitest 测试文件（16 项测试）及 `bun run build` 全部通过；7 种语言经脚本写入并完成 `bun run i18n:sync`。未启动实时浏览器验收。
