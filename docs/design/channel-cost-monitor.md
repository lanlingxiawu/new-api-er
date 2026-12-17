# 渠道成本监控：上游平台、倍率自动跟随与异常熔断

状态：已实现（2026-12-12）。D1–D5、D7 按推荐方案，D6 保留自动禁用。

相关文档：`sub2api-upstream-support.md`（sub2api 倍率接口与限额）、`price-monitor-channel-cost-check.md`（成本系数核对）、`channel-daily-quota-limit.md`（条件式状态转换模式）。

## 1. 目标与范围

### 1.1 目标

在渠道编辑抽屉增加 **上游平台：NewAPI / Sub2API**，并对“已启用且手动开启成本监控”的渠道：

1. 每 10 分钟采集该渠道在上游实际生效的倍率；
2. 倍率变化在阈值内：自动更新本站成本系数（`channel_cost_configs.cost_ratio`）；
3. 倍率异常变化：不改成本，熔断（自动禁用）渠道并通知；
4. 成本被管理员手动修改后“固化”，自动任务不再覆盖；
5. 渠道名称列显示监控状态图标。

### 1.2 明确不做（用户 2026-12-12 确认）

- 不回填、不重算任何历史成本、利润、提成；`consumption_costs`、`employee_commission_logs`、日统计保持原样。
- 不批量修改现有渠道，不自动给任何渠道开启监控。
- 不尝试绕过 CF / Turnstile / 人机验证 / 无法自动完成的 2FA，遇到即跳过并提示人工处理。
- 复制渠道不复制监控配置（副本显示“未开启”）。

## 2. 现有逻辑与相关路径核查（Existing Logic and Related-Path Findings）

以下均为已读代码核实的事实；“补漏”标注的是原方案没有覆盖或需要修正的地方。

### 2.1 成本存储、缓存与写入入口

- 成本在 `channel_cost_configs`（`model/employee.go` 的 `ChannelCostConfig`：`channel_id` 唯一、`cost_ratio`、`remark`、时间戳），无版本列。
- 读取：`GetChannelCostRatio` 走 L1 内存 → Redis `channel_cost_ratio:<id>` → DB，TTL 来自 `CacheIdxChannelCostRatio`（默认约 5 分钟，带抖动），single-flight 合并回源。
- 写入后 `invalidateChannelCostCache` 只删 **本进程 L1 + Redis**，其他节点 L1 要等 TTL。
- 写入入口（`git grep` 全量核对，共 4 处 + 1 处删除）：

| 入口 | 位置 | 现状 |
|---|---|---|
| 渠道编辑保存 | `model/channel.go:936` | 每次完整保存都写；**remark 被写成空串**（补漏：现有行为会清掉员工管理里填的备注） |
| 批量创建渠道 | `model/channel.go:671` | 新渠道写入，remark 为空 |
| 价格巡检修改/采用上游倍率 | `controller/price_monitor_channel_cost_http.go:73` | 校验 0–100、有限数；保留原 remark |
| 员工管理成本接口 | `controller/employee.go:948` | 直接 upsert |
| 员工管理删除成本 | `controller/employee.go:962` `DeleteChannelCostConfig` | 恢复默认 1.0（补漏：原方案未列） |

- `upsertChannelCostConfig` 是“先读后写”，无条件更新，自动任务与人工修改会互相覆盖。
- 抽屉的成本值来自 `GetChannel`（`controller/channel.go:637`），读的是**缓存**；前端 `channel-form.ts:1225` 每次保存回传 `cost_ratio`。抽屉打开期间若自动任务改了成本，保存会把旧值写回（补漏：必须做条件写）。
- 管理员令牌改渠道：`service/admin_token_channel.go:83/89` 白名单含 `cost_ratio`。

### 2.2 上游倍率采集（可复用）

- **NewAPI**：`priceMonitorOfficialResolver.fetch`（`controller/price_monitor_channel_cost.go`）用渠道设置里**已有**的 `AccountBalanceToken` + `AccountBalanceUserID`（+ 可选 `AccountBalanceURL`）调 `/api/token/`、`/api/token/search`、`/api/user/self`、`/api/user/self/groups`；多分组取最高；`auto` 分组返回不支持。
  - 补漏/优化：NewAPI 监控**不需要新建凭证存储**，直接复用“账号余额”那组字段（余额查询、价格巡检已在用，且 GET 时已脱敏 `maskedChannelSensitiveToken`）。
- **Sub2API**：`fetchSub2APIKeyBilling` 用**渠道密钥**调 `/v1/sub2api/billing`，返回 `resolved_rate_multiplier`（已含账号专属倍率）、高峰配置。
  - 补漏/优化：Sub2API 监控**只需渠道密钥，不需要账号登录**；原方案里的 Sub2API 账号密码 + refresh token 轮换整套逻辑，对本功能不是必需。
  - `sub2apiWorstCaseRatio` 会把高峰倍率乘进去取最坏值；自动写成本不能直接用这个值（见 §5.3）。
  - 进程级被拒密钥限额 `priceMonitorSub2APIKeyLimiter`（每主机 60 秒 ≤ 20 把被拒）与价格巡检共用；新任务必须走同一个限额器，并有自己的预留名额。
- 价格巡检已有 `SourceFingerprint`（地址/密钥/账号设置摘要），配置变化即作废旧倍率。补漏：监控基线同样要按指纹失效，否则改了地址/密钥后会拿新上游倍率与旧基线比较，误熔断。NewAPI 的可选账号余额地址也决定实际采集源，必须纳入指纹；最终实现见 §17。
- HTTP 客户端：`priceMonitorUpstreamHTTPClient` 独立连接池，渠道配了代理时走渠道代理，不与 relay 共用。

### 2.3 NewAPI 账号密码登录的事实（补漏，影响方案）

- 上游 NewAPI 的 `GET /api/user/token`（`GenerateAccessToken`）会**替换用户唯一的访问令牌**。若本站登录后调用它取令牌，会让管理员在别处使用的旧令牌（包括本站“账号余额”配置）立即失效 —— **禁止调用**。
- `/api/user/login` 挂 `TurnstileCheck`，开启 Turnstile 时无法自动登录；2FA 走 `/api/user/login/2fa`。
- 新版 NewAPI（与本仓库同源）登录是 access token + refresh cookie，且有会话数上限（`AUTH_SESSION_LIMIT`，本地曾实际触发）；旧版是签名 cookie session。两代协议不同，自动登录需要分别适配，且每次重新登录都占会话名额。
- 结论：NewAPI 推荐只用访问令牌；账号密码登录作为可选项单独决策（D1）。

### 2.4 熔断与渠道状态

- 自动测试（`controller/channel-test.go:1019`）对“非启用”渠道测试成功会 `EnableChannel`；被动恢复模式只测 `AutoDisabled`；`runChannelTestWorkers` 与 `selectChannelsForAutomaticTest` 只跳过 `ManuallyDisabled` 和每日上限熔断渠道。因此成本熔断若使用 `AutoDisabled`，必须在这几处显式排除，不能只改状态值。
- `UpdateChannelStatus`：失败触发的 `AutoDisabled` 不会覆盖 `ManuallyDisabled`；它是“读行 → 改 → 写”，并在非每日上限的状态变化时清每日上限标记。自动测试、按 Key 恢复和插件定时恢复也可能经它重新启用渠道。
- 每日上限使用 `AutoDisabled` + `daily_limit_disabled_at` 标记列 + 条件式 UPDATE（`model/channel_daily_limit_status.go`）。成本熔断复用这一模式，但**不自动恢复**：新增独立的 `cost_monitor_disabled_at` 标记，不能与每日上限标记互相清除。
- 已确认（D6）：成本熔断使用 **`AutoDisabled`（status=3）+ 独立标记列 + 原因说明**。自动测试、被动恢复、按 Key 自动恢复和插件定时恢复都不得恢复带成本熔断标记的渠道；只有管理员明确启用或在监控中确认新倍率时才清除标记。
- 状态副作用沿用 `syncChannelStatusSideEffects`（缓存 + abilities），状态变更后 `BumpSyncTopic(SyncTopicChannels)` 让其他节点数秒内生效；关闭 WebSocket 用 `service.CloseActiveWebSocketsForChannel`。

### 2.5 跨节点同步机制（可复用）

- `model/system_sync_task.go` + `service/node_sync.go`：按 topic 写一条 `sync_<topic>` 系统任务，各节点每 3 秒检查并执行注册的 reload。
- 优化：新增 topic `channel_costs`，reload = `ResetChannelCostCache()`（清本节点成本 L1）。成本行很少，清空后按渠道 single-flight 回源，代价可忽略。**所有**成本写入入口统一在提交后 bump，顺带修掉现有“其他节点最多 5 分钟旧成本”的问题。

### 2.6 系统任务、删除、复制

- 定时任务注册在 `controller/system_task_handlers.go`，由主节点运行、DB 租约防重入、每次运行一行记录，保留期由 `SystemTaskSetting.RetentionDays` 清理；前端任务名映射在 `web/src/features/system-info/constants.ts`。
- 删除：`deleteChannelCostConfigsTx`（`model/channel_cost_config.go`）被单删、批删、按状态删在同一事务调用；新表加进这里即可覆盖所有删除路径。
- 复制：`CopyChannel` 浅拷贝渠道（含 `setting` 里的账号余额令牌），不读成本行，副本成本回落 1.0（现有行为，与本功能无关，本期不改）。监控表是独立表，副本天然“未开启监控”；但浅拷贝会带上 `channels` 新标记，因此复制时必须显式把 `cost_monitor_disabled_at` 置 0，不能让副本继承熔断状态标记。

### 2.7 通知与审计

- `service.NotifyChannelWatchers(notifyType, render)` 按管理员语言渲染；每 10 分钟的任务如果每轮都通知会刷屏，必须只在**状态转换**时通知。
- 审计白名单在 `model/audit_activity.go:100` 一带，新动作需登记。

## 3. 方案

### 3.1 数据模型

**新表 `channel_cost_monitors`**（每渠道一行，与 `channels`、`channel_cost_configs` 分开；任务的高频状态写入不碰渠道表与渠道缓存）：

| 列 | 类型 | 说明 |
|---|---|---|
| `id` | 主键 | GORM 生成 |
| `channel_id` | int，唯一索引 | |
| `enabled` | bool | 监控开关；不写 `default:true`，代码里赋值 |
| `platform` | varchar(16) | `newapi` / `sub2api` |
| `threshold_percent` | double | 自动跟随阈值，`default:10`（整数默认值，避免 `10.0` 触发重复迁移） |
| `cost_locked` | bool | 固化：自动任务只观测不写成本 |
| `initialize_cost` | bool | 开启时选择“成本设为上游倍率”的待执行标记；首次有效采集后清除 |
| `baseline_ratio` | double | 当前成本对应的上游倍率基线 |
| `baseline_fingerprint` | varchar(64) | 基线对应的地址/密钥/账号设置摘要 |
| `last_ratio` | double | 最近一次有效观测 |
| `last_checked_at`、`last_success_at`、`last_changed_at`、`tripped_at` | bigint | Unix 秒 |
| `state` | varchar(16) | `pending` / `ok` / `updated` / `error` / `tripped` / `locked` / `confirm` / `not_configured` |
| `last_error` | varchar(64) | 原因枚举（不存上游原文） |
| `fail_count` | int | 连续失败次数，用于通知去抖 |
| `observation` | text | 最近一次观测详情 JSON（分组、各密钥倍率、高峰配置），仅展示用 |
| `revision` | bigint | 监控配置与观测的乐观锁版本，`default:0`，每次写入递增 |
| `updated_at` | bigint | |

**`channel_cost_configs` 加一列 `revision bigint default:0`**：每次成本写入 `revision = revision + 1`，所有写入改为条件更新（见 §4.2）。

**`channels` 加一列 `cost_monitor_disabled_at bigint default:0`**：服务端维护的成本熔断时刻；0 表示当前没有待人工处理的成本熔断。该列加入 `channelReadOnlyFields`，客户端不能伪造或清除；新建、复制渠道必须为 0。它只用于阻止自动恢复，不作为 relay 选渠道的新条件，relay 仍只读现有 `status` / `abilities`。

- 均为 GORM AutoMigrate，三库兼容；监控表很小不需要额外索引，渠道表只按主键更新，不为该标记新增索引。需在 MySQL / PostgreSQL / SQLite 上做全新库与升级库、二次启动无 DDL 验证（Rule 2）。

**不新增的东西（相对原方案的精简）**：
- 本期不建 `channel_upstream_sessions`（除非 D1 选择做 NewAPI 账号密码登录）。
- 上游平台不写入 `ChannelSettings`（它在 `relaykit/dto`，改它会牵动 relaykit 模块），只存在监控表。

### 3.2 上游平台与认证方式

| 平台 | 默认判定 | 采集凭证 | 采集接口 |
|---|---|---|---|
| NewAPI | 渠道类型 `ChannelTypeNewAPI`(61) 默认选中；其他类型手动选 | 现有“账号余额”字段：访问令牌 + 用户 ID（+ 可选地址） | 复用 `priceMonitorOfficialResolver` |
| Sub2API | 渠道类型 `ChannelTypeSub2API`(60) 默认选中且不可改 | 渠道密钥 | 复用 `fetchSub2APIKeyBilling` |

- 凭证只发往数据库里该渠道已保存的地址（渠道地址或已保存的 `AccountBalanceURL`），接口不接受前端另传地址。
- NewAPI 未填访问令牌/用户 ID 时，监控状态为“待配置”，不发请求。

### 3.3 定时任务 `channel_cost_monitor`

- 新系统任务，固定 10 分钟，`Enabled()` = 存在 `enabled = true` 的监控行（廉价 COUNT）；主节点运行，租约防重入。
- 渠道集合：`channel_cost_monitors.enabled = true` JOIN `channels.status = 1`（已熔断/已禁用渠道不再采集，避免对上游无意义请求）。
- 并发：按实际上游主机分组，主机间最多 4 个并发，同主机串行；NewAPI 使用账号余额接口的实际地址（未单独配置时为渠道地址），Sub2API 使用渠道地址。每个上游请求 15 秒超时；整轮受任务 ctx 约束（失去租约即停止）。
- 同一轮内同一 NewAPI 账号的令牌列表/分组倍率只取一次（复用 resolver 的账号缓存）。
- Sub2API 多密钥：每轮最多查 5 把，**按轮转窗口**依次覆盖全部启用密钥；各密钥最近一次倍率存于 `observation`，渠道倍率取全部已知密钥中的最高值（保守）。被拒密钥计入共享限额器：价格步骤、倍率巡检、成本监控分别使用 10、15、20 的上限，给后两者各留 5 把余量；同一轮已答复密钥复用，不重复请求。

### 3.4 判定流程（单渠道）

```text
观测失败（超时/429/5xx/401/403/CF/平台不匹配/不支持）：
    state=error，记 last_error，fail_count+1；不改成本、不熔断
    fail_count 首次达到 3 时通知一次
观测成功，ratio=r：
    指纹 != baseline_fingerprint 或 baseline 为空：
        设基线 baseline=r（不改成本），state=pending→ok，通知“基线已重设”
    r 与 baseline 相等（|r/b-1| ≤ 1e-9）：state=ok
    变化率 Δ = r/b - 1
    |Δ| ≤ 阈值：
        cost_locked：只记录，state=locked
        否则：新成本 = 旧成本 × r / b（四舍五入 6 位），条件写入，baseline=r，state=updated，通知+审计
    Δ > 阈值（上涨异常）：
        条件式熔断（§3.5），state=tripped，通知+审计；不改成本
    Δ < -阈值（下降异常）：见 D3
    b = 0（免费分组）且 r > 0：按“上涨异常”处理
```

- **按比例跟随而不是直接写成 r**：现有约定成本 = 上游倍率（价格巡检把两者相等判为“一致”），但部分渠道成本里含充值折扣。按比例跟随在“成本 = 倍率”时与直接写入等价，在含折扣时保留折扣比例。开启监控时抽屉显示当前上游倍率与成本，管理员可选“以当前成本为准”或“把成本设为上游倍率”作为起点（D4）。

### 3.5 熔断与恢复

- 新增 `model.DisableChannelForCostMonitor(channelId, reason)`：`UPDATE channels SET status=3, cost_monitor_disabled_at=?, other_info=? WHERE id=? AND status=1`（条件式，与每日上限同模式）。只有赢得更新的任务执行 `syncChannelStatusSideEffects` + `BumpSyncTopic(SyncTopicChannels)` + 关闭该渠道 WebSocket + 通知/审计；0 行表示渠道已被其他操作改变状态，不重复动作。
- 多密钥渠道整渠道自动禁用（status=3），不逐 key 处理。原因写入 `status_reason`，例如“成本监控熔断：上游倍率 0.5 → 1.2（+140%）”，状态列沿用现有原因展示。
- **禁止自动恢复**：
  - `service.ShouldEnableChannel` 增加成本熔断标记判断，单渠道测试成功和按 Key 自动恢复都不能启用；
  - `selectChannelsForAutomaticTest` 与 `runChannelTestWorkers` 排除带标记渠道，覆盖定时全量测试和被动恢复模式；
  - 插件定时恢复、多密钥状态联动等其他自动启用路径也必须先检查同一标记；自动失败禁用不得清除该标记；
  - 每日上限恢复只处理自己的标记，不能顺带清除成本熔断标记或恢复仍带成本熔断标记的渠道。
- **人工恢复**：
  - 推荐路径：监控面板“确认新倍率”——在一个事务里按比例更新成本、`baseline=r`、清监控行 `tripped_at`；选择同时启用时，同一状态转换将渠道置为启用并清 `cost_monitor_disabled_at`，再执行缓存、abilities、跨节点同步。
  - 单启、批启、标签启用、管理员令牌启用属于管理员明确放行：与状态更新在同一写入里清 `cost_monitor_disabled_at`，但不改成本基线。若未在监控中确认新倍率，下一轮仍按旧基线判定，异常仍在则再次自动禁用，并提示“请在成本监控中确认新倍率”。
  - 新建、复制渠道标记固定为 0；一般编辑接口忽略客户端提交的该字段。

### 3.6 固化

- 所有**人工**成本写入（抽屉、价格巡检手动修改、员工管理接口、删除恢复默认）在同一事务里，若该渠道有监控行则置 `cost_locked = true`、`state=locked`。
- 价格巡检“采用上游倍率”视为与自动跟随同性质，不固化，同时把 `baseline` 设为采用的倍率。
- 解除固化：抽屉里“恢复自动跟随”，以当前成本 + 当前观测重设基线。

## 4. 并发与一致性

### 4.1 写成本

- 统一入口 `UpsertChannelCostConfig(channelId, ratio, remark, expectedRevision *int64, ...)`：
  - `expectedRevision != nil`：`UPDATE ... SET cost_ratio=?, revision=revision+1 WHERE channel_id=? AND revision=?`，0 行即冲突；
  - 新建行用唯一索引兜底，冲突同样按失败处理。
- 自动任务：读出 `revision` 后条件写，冲突说明期间有人工修改 → 本轮放弃，下轮重新判定（人工修改此时已固化）。
- 抽屉：`GET /api/channel/:id` 增加 `cost_revision`（直接读 DB，不走缓存）；前端**仅在成本字段被编辑时**提交 `cost_ratio` + `cost_revision`，冲突返回“成本已被其他操作修改，请刷新后再改”。未编辑成本时不提交，也就不再清空 remark。
- 员工管理接口、价格巡检接口：服务端读当前 revision 后条件写（这两处本来就是单字段操作，冲突概率低，失败提示重试）。

### 4.2 跨节点生效

- 每次成本写入成功后 `BumpSyncTopic("channel_costs")`；各节点 reload 清 L1。Redis 键仍在写入时删除。
- 已知残留竞态：节点 B 在写入提交前读到旧 DB 值、在 Redis 删除后回填，会让 Redis 保留旧值直到 TTL。处理：写入方提交后约 1 秒再删一次 Redis 键（延迟双删，后台 goroutine 带 recover）。

## 5. API 契约

均在渠道路由组；凭证/成本相关沿用现有权限分级（Rule 13）：

| 方法 | 路径 | 权限 | 说明 |
|---|---|---|---|
| GET | `/api/channel/:id/cost_monitor` | ChannelRead | 监控配置与状态（不含任何凭证） |
| PUT | `/api/channel/:id/cost_monitor` | ChannelSensitiveWrite | `{enabled, platform, threshold_percent, baseline_mode?}`；开启时立即触发一次单渠道采集（异步） |
| POST | `/api/channel/:id/cost_monitor/confirm` | ChannelSensitiveWrite | `{ratio, enable_channel}`：确认新倍率、解除熔断 |
| POST | `/api/channel/:id/cost_monitor/unlock` | ChannelSensitiveWrite | 解除固化 |

- 列表 `/api/channel/`、搜索、详情的每个渠道附带 `cost_monitor: {state, last_error, tripped_at, cost_locked}`，**一次批量查询** `WHERE channel_id IN (...)` 回填，不逐条查。
- 新路由在 `middleware/access_token_routes.go` 登记；管理员令牌渠道写白名单不加入这些字段（监控配置只走管理后台会话）。
- 错误统一 `ApiErrorI18n`，新增键（en/zh）：`cost_monitor.not_configured`、`.credential_missing`、`.platform_mismatch`、`.revision_conflict`、`.ratio_invalid` 等；前端 7 语言补齐。

## 6. 前端

- 抽屉“成本”区域：上游平台单选（Sub2API 类型锁定）、监控开关、阈值、当前上游倍率/基线/状态只读展示、固化状态与“恢复自动跟随”；NewAPI 未配访问令牌时提示去填“账号余额”字段。
- 成本字段编辑时提示“手动修改后将固化，自动任务不再调整”，提交带 `cost_revision`。
- 名称列图标（卡片视图复用同一单元格）：正常 / 最近已自动更新 / 采集异常 / 已熔断 / 已固化 / 待配置；Tooltip 显示最近检查时间与原因；未开启不显示。
- 系统任务页名称映射新增 `channel_cost_monitor`。
- 涉及文件：`channel-form.ts`、`channel-mutate-drawer.tsx`、`types.ts`、`api.ts`、`channels-columns.tsx`、`system-info/constants.ts`、`i18n/locales/*.json`。不改 Rule 6 列出的上游自有文件。

## 7. 通知与审计

- 只在状态转换时通知：自动更新成本、熔断、连续 3 次采集失败（恢复正常时发一次恢复通知）、基线重设。
- 审计动作（系统操作者）：`channel.cost_monitor.update`（配置变更）、`channel.cost_monitor.auto_cost`、`channel.cost_monitor.trip`、`channel.cost_monitor.confirm`、`channel.cost_monitor.lock`，登记到审计白名单。

## 8. 错误处理

| 情况 | 行为 |
|---|---|
| CF / Turnstile / 人机验证 / HTML 页面 | `last_error=challenge`，不重试绕过，提示人工处理 |
| 超时、5xx、429 | `error`，不改成本不熔断；429 时本轮跳过该主机 |
| 401/403（令牌失效、密钥未分组） | `credential_rejected` / `sub2api_no_group` |
| 平台选错（如选 Sub2API 但上游不是） | `platform_mismatch` |
| NewAPI `auto` 分组 | `auto_group`，不支持监控 |
| 成本写入冲突 | 本轮放弃，下轮重判 |
| 熔断 UPDATE 0 行（渠道已非启用） | 只记录，不再动作 |
| 任务 panic | handler 内 recover，任务记失败，不影响其他任务 |

## 9. Main Chain Impact

- **同步在 relay goroutine 上：无新增**。relay 只经 `GetChannelCostRatio` 读成本（结算阶段，已有缓存路径），本功能不改读取逻辑。
- 异步/非转发：采集、判定、写成本、熔断、通知全部在主节点系统任务或管理员请求里执行。
- 开关：每渠道 `enabled` 即功能开关；未开启监控时除新增的 `channel_costs` 同步 topic 外无任何行为变化。

## 10. Shared Resource Audit

| 资源 | 本功能 | relay 是否访问 |
|---|---|---|
| `channel_cost_configs` | 低频条件写（仅倍率变化时） | 是，只读（缓存未命中时按唯一索引读一行） |
| Redis `channel_cost_ratio:<id>` | 写入后删除 / 延迟再删 | 是，读写同一键（沿用现有失效协议，不新增键空间） |
| 成本 L1 内存 | 同步 topic 触发整表清空 | 是，读；清空后按渠道 single-flight 回源 |
| `channels` | 熔断时条件 UPDATE 一行；读渠道配置 | 是，只读；单行主键更新，无锁竞争 |
| `abilities`、渠道缓存 | 熔断时同步（与手动禁用相同路径） | 是，沿用现有协议 |
| `system_tasks` | 每 10 分钟一行运行记录 + 成本变化时一行同步任务 | 否 |
| `channel_cost_monitors` | 新表读写 | 否 |
| HTTP 客户端 | 价格巡检的独立客户端 / 渠道代理 | 否，与 relay 连接池隔离 |
| sub2api 被拒密钥限额器 | 共用，独立预留名额 | 否 |

## 11. Concurrency Analysis（100k RPM）

- relay：每请求 0 次新增 DB、0 次新增 Redis、0 把新锁。
- 成本 L1 被同步 topic 清空时：每个渠道最多 1 次 Redis GET（single-flight），渠道数级别，与请求量无关。
- 后台：每 10 分钟，NewAPI 每账号 ≤ 3+N 次请求（N 为需要逐把搜索的密钥），Sub2API 每渠道 ≤ 5 次；DB 每渠道 1 次状态更新，倍率变化时再加 1 次成本写入 + 1 次同步任务。

## 12. 测试计划

- `model`：`revision` 条件写（冲突不覆盖）、新建并发；人工写入置固化；熔断条件 UPDATE 写入 `AutoDisabled` 与标记且不覆盖手动禁用；人工单启/批启/标签/管理员令牌启用清标记，新建/复制为 0，客户端不能伪造；删除渠道级联删除监控行。真实 MySQL + PostgreSQL + SQLite，全新库与升级库，二次启动无 DDL；按行清理。
- `controller/service`（上游用 `httptest.NewServer`）：
  - 阈值边界（等于阈值、略超）、上涨/下跌异常、基线为 0、首次基线、指纹变化重设；
  - 按比例跟随的计算与 6 位舍入；固化时只观测；
  - CF 页面、超时、429、401/403、平台不匹配均不改成本不熔断；
  - Sub2API 不取高峰最坏值、多密钥轮转与取最高；限额器预留名额；
  - 熔断后自动测试、被动恢复、按 Key/插件自动恢复均不恢复；自动失败禁用和每日上限恢复不清成本标记；未确认直接启用后再次熔断；确认接口解除熔断；
  - 通知只在状态转换时发送；
  - 同步 topic：成本写入后其他节点 L1 被清。
- 前端：`bun run typecheck`、`lint`、`oxfmt`；7 语言文案。

## 13. 已确认的决定

- **D1 NewAPI 账号密码登录**：本期只用访问令牌（复用“账号余额”字段），不做账号密码登录，不新增 `channel_upstream_sessions`。
- **D2 Sub2API 高峰倍率**：成本按基础倍率 `resolved_rate_multiplier` 跟随，高峰配置只展示并在图标中提示“高峰时段成本被低估”。
- **D3 倍率大幅下降**：不熔断、不自动改成本，标记“待确认”并通知，由管理员确认。
- **D4 开启监控时的起点**：抽屉显示当前上游倍率与成本，由管理员选“以当前成本为准（按比例跟随）”或“成本设为上游倍率”。
- **D5 固化后是否仍熔断**：固化只阻止自动改成本，异常上涨仍熔断。
- **D6 熔断状态值**：保留**自动禁用**（status=3）+ `channels.cost_monitor_disabled_at` 独立标记；自动测试、被动恢复、按 Key/插件自动恢复均不得放行，只有人工启用或确认新倍率才清除标记。
- **D7 默认阈值**：默认 10%，可每渠道调整。


## 14. 实现与验证记录（2026-12-12）

### 实现落点

- `model/channel_cost_monitor.go`：监控配置、观测状态、自动成本条件写、确认/解除固化、自动禁用。
- `model/employee.go`：成本 `revision`、有限数值与 0–100 校验、人工写入固化、事务与缓存失效。
- `controller/channel_cost_monitor*.go`：NewAPI/Sub2API 采集、轮转与判定、10 分钟系统任务、管理 API、通知和审计。
- `model/channel.go`、`controller/channel-test.go`、`service/channel.go`：自动禁用标记及所有自动恢复拦截；人工启用清标记。
- `main.go`、`model/system_sync_task.go`：`channel_costs` 跨节点 L1 失效。
- `web/src/features/channels/`：独立监控配置区、成本版本提交、名称列图标；价格巡检区分手动/上游写入。
- 首次“成本设为上游倍率”通过 `initialize_cost` 持久化，异步首次采集不会丢失管理员选择。

### 已执行的聚焦验证

- `go test ./model ./controller ./router ./middleware` 的相关用例：通过。
- MySQL 9.7.4（`mysql:lts`，实际 9.7.4）与 PostgreSQL 18.7（`postgres:18.7`）各执行两轮模型迁移/测试：通过；两种数据库的 HTTP 契约测试通过。
- 另建不含 `revision`、`cost_monitor_disabled_at` 和监控表的旧版结构，升级后新列/新表齐全，`legacy-remark` 保留；第二次升级启动无重复迁移错误。
- 重复启动后比较 schema：剔除 MySQL GTID/自增计数和 PostgreSQL `pg_dump` 随机 restrict token 后，两库结构均无变化。
- Sub2API 轮转覆盖第 6 把密钥、只采用基础倍率、价格步骤/倍率巡检用满份额后成本监控仍有 5 把预留名额：通过。
- `go build ./... && go vet ./...`：通过。
- 使用真实 MySQL/PostgreSQL 执行 `go test -p 1 ./...`：全部通过；此前并发全量运行中视频轮询 100ms 时序用例抖动，单测及串行全量均通过。
- `cd relaykit && GOWORK=off go build ./... && GOWORK=off go test ./...`：通过。
- `web/`：`bun run typecheck`、`bun run lint`（0 error，7 个既有 warning）、`bun run build`、聚焦 Vitest：通过。
- 前端全量 Vitest：333 个文件、3868 项测试全部通过。
- 真实服务 + MySQL/PostgreSQL + 正式前端：浏览器登录后打开渠道抽屉，NewAPI 监控保存成功，API 回读为 `enabled=true / state=not_configured / last_error=credential_missing`；Sub2API 默认显示并锁定 `sub2api`。验收后已关闭实例。


## 15. 审计修复（2026-12-12，用户确认）

- NewAPI 与 Sub2API 一样按每轮最多 5 把轮转全部启用密钥，逐密钥保存观测并取全部已知密钥的最高倍率；价格巡检原有前 5 把行为不变。
- 成本熔断渠道被复制时，副本改为中性的手动禁用并清空成本熔断原因，不继承自动禁用状态，也不会被自动测试直接恢复。
- `channel_cost_monitors` 增加 `revision bigint default:0`，配置、观测、确认、解除固化、自动更新和人工固化均按版本条件更新，替代秒级 `updated_at` 乐观锁。
- 自动成本更新成功时同步清除 `tripped_at`。
- 按用户决定，跨节点 L1 在途回源回填旧值的问题本期不处理，现有同步 topic 与 Redis 延迟双删保持不变。


### 审计修复验证

- `TestChannelCostMonitorNewAPIRotationCoversAllKeys`：第 6 把 NewAPI 密钥参与最高倍率计算，账号令牌列表跨轮转复用，完整列表不触发逐把搜索。
- `TestCopyChannelDoesNotCopyCostMonitorTrip`：副本为中性手动禁用，无成本熔断标记或原因。
- `TestChannelCostMonitorRevisionPreventsStaleObservation`：同一 `updated_at` 下，旧版本观测仍被 `revision` 拒绝，首次初始化选择不被覆盖。
- `TestApplyChannelCostMonitorUpdate`：自动更新成功清除 `tripped_at`。
- MySQL 9.7.4 与 PostgreSQL 18.7：从无 `revision` 的旧监控表升级，原行版本为 0，第二次启动无重复迁移错误。
- 前端 typecheck、lint、build 与成本监控 Vitest：通过；完整前端 333 个文件、3868 项测试全部通过。
- 修复后 `go build ./... && go vet ./...` 与 `go test -p 1 ./...`：全部通过。


### 多逻辑关联测试（2026-12-12）

新增 `controller/channel_cost_monitor_integration_test.go`，使用真实数据库和 `httptest` 上游，覆盖完整业务链：

- NewAPI：6 把密钥轮转 → 第 6 把高倍率触发自动禁用 → 自动测试/被动恢复被拦截 → 确认新倍率并启用 → 手动修改成本并固化 → 阈值内变化只观测 → 旧版本自动写入被拒绝。
- Sub2API：6 把密钥轮转 → 高倍率触发自动禁用 → 复制副本为中性手动禁用且无监控行 → 原渠道确认后恢复 → 成本只按基础倍率计算，高峰倍率仅保留在观测中。
- 并发：人工修改成本后，旧版本自动更新不得覆盖新成本或解除固化。

以上场景在 SQLite、MySQL 9.7.4 和 PostgreSQL 18.7 上均通过；未调用真实付费上游。随后使用真实 MySQL 分别运行完整 `go test ./model` 与 `go test ./controller`，均通过，确认新场景与既有测试夹具兼容。


### 监控起点 UI 修复（2026-12-13）

- “监控起点”由弹出式 Select 改为页面内两张单选卡片，长文案可换行，不再被抽屉裁切；提交值仍为 `current` / `upstream`，后端契约不变。
- 监控区移至“其他设置”首位，复用每日限额的 `CardHeading`、分区边框、状态指示和双列字段网格，与每日限额、渠道额外设置、账号余额查询保持同一视觉风格。
- 新增组件测试覆盖内联单选卡片；七种语言同步完成。
- 真实浏览器验收：监控区归属“其他设置”，完整显示“保留当前成本”和“按上游倍率设成本”，无弹出层裁切；typecheck、lint、build 均通过。

### 配置界面信息层级优化（2026-12-14）

- 现有界面核查：开关与平台、阈值混在同一字段网格，第三个字段单独换行；运行状态仅以连续小字展示；确认倍率、解除固化和保存配置混在同一操作行，异常原因与处理入口缺少视觉关联。
- 保持 `PUT /confirm /unlock` API 契约、监控状态机和后台任务不变，仅调整 `channel-cost-monitor-section.tsx` 的布局与状态展示，不新增共享资源或 relay 路径工作。
- 标题区集中放置监控开关与检查频率；平台、阈值组成两列基本配置；保留内联监控起点单选卡片。
- 已启用渠道使用带 `Status` 可访问名称的状态区域，集中展示当前状态、上游倍率、基线倍率、最近检查时间、失败原因和高峰提示；确认倍率、恢复自动跟随归入状态区域，保存配置独立放置。
- 凭证缺失继续使用现有引导文案；所有加载、禁用、校验与错误处理行为保持原契约。组件测试覆盖状态摘要、异常操作归属和 NewAPI 凭证引导。
- 实际界面复核后，单选卡改为左对齐；已保存的 `credential_missing` 状态只保留状态区域内的一处引导，不再与独立 Alert 重复；移动端保存按钮保持右对齐。
- 验证：相关 Vitest 2 个文件共 10 项通过，typecheck、目标文件 lint、生产构建通过。使用当前前后端和独立 SQLite 完成真实登录、API 建渠道、打开编辑抽屉并将阈值从 10 保存为 12；桌面与 390px 移动视口均无可见横向溢出，无浏览器运行错误。未连接现有项目数据库或真实上游，临时服务、数据库和验收脚本已清理。截图保存在 `artifacts/channel-cost-monitor-config-{desktop,mobile,mobile-bottom}.png`。


### 可控上游采集验收（2026-12-13，非真实项目）

使用两个可控 HTTP 上游和独立 SQLite 网关，完成“渠道配置 → 后台采集 → 上游响应 → 监控状态回读”。这些结果只证明解析与业务处理逻辑，不能替代真实 Sub2API 项目验收：

- NewAPI 首轮返回 5 把 `default=1`，监控为 `ok`；第二轮第 6 把返回 `svip=1.5`，观测包含全部 6 把密钥并触发自动禁用，成本保持 0.5。
- Sub2API 返回 `resolved_rate_multiplier=0.8`，监控为 `ok`，成本保持 0.5；`peak_rate_multiplier=2` 仅保留在观测中，未叠加进成本。
- 渠道详情接口可回读全部观测、基线、状态和熔断原因，访问令牌仍脱敏为 `***`。
- 未调用真实付费上游，验收实例、可控上游和临时文件均已清理。


### 本机部署验收（2026-12-13，可控上游）

在本机重新构建并启动实际 new-api 二进制，使用真实前端和独立 SQLite 数据库，完成部署形态验证。上游仍为可控 HTTP 服务，不是真实 Sub2API 项目：

- NewAPI 返回全部 6 把密钥观测，最高倍率 1.5，渠道自动禁用，成本保持 0.5，熔断原因正确回读。
- Sub2API 返回基础倍率 0.8，渠道保持启用，成本保持 0.5，高峰倍率未叠加。
- 验证入口为本机实际启动的网关，不是直接调用 handler 或仅运行单元测试；可控上游和验收实例均已关闭，临时文件已清理。


### 真实最新 Sub2API 项目验收（2026-12-13）

本轮不再使用 mock 替代 Sub2API，而是在本机通过 `deploy/docker-compose.local.yml` 拉取并启动 `weishaw/sub2api:latest`，再将当前工作区重新构建的 new-api 二进制接入该真实项目。未调用任何真实付费模型上游。

- 镜像版本：`0.2.29`；revision：`b0d97176144fddc6e860a011bb43e10397650165`；digest：`sha256:fe0b8037503d51f10a1bbd097379b2d8c5e4ab56b862768a82861a3c6910f3ae`。Sub2API、PostgreSQL、Redis 容器均为健康状态，`/health` 返回 200。
- 通过真实 Sub2API 管理接口创建 `rate_multiplier=0.8` 的分组和测试 API Key，使用此 Key 请求真实 `GET /v1/sub2api/billing` 返回 200：`object=sub2api.key_billing`、`group_rate_multiplier=0.8`、`resolved_rate_multiplier=0.8`。
- new-api 使用独立 SQLite 数据库创建 type=60 渠道并开启监控，真实回读为 `baseline_ratio=0.8`、`last_ratio=0.8`、`state=ok`、`last_success_at>0`，渠道成本保持 `0.5`、状态保持启用。
- 将真实分组改为订阅分组并启用 `peak_rate_multiplier=2` 后，真实计费响应为 `resolved_rate_multiplier=0.8`、`applied_peak_multiplier=2`、`effective_rate_multiplier=1.6`；new-api 观测保存 `peak_multiplier=2`，成本仍为 `0.5`，确认高峰倍率没有叠加进基础成本。
- 真实倍率从 `0.8` 升至 `1.0`（+25%）时，按 10% 阈值触发 `state=tripped`、渠道 `status=3`，成本保持 `0.5`；人工确认 `1.0` 并启用后，成本按比例变为 `0.625`，熔断标记清零。
- 真实倍率从 `1.0` 升至 `1.05`（+5%）时，自动更新成功：`baseline_ratio=1.05`、`state=updated`、成本为 `0.65625`，渠道保持启用。
- 真实倍率再升至 `2.0` 时再次自动禁用，成本保持 `0.65625`；人工确认 `2.0` 并启用后，成本按 `0.65625 × 2.0 ÷ 1.05` 变为 `1.25`，渠道恢复启用且 `cost_monitor_disabled_at=0`。最终真实回读断言全部通过。
- Sub2API 分组修改后的计费响应存在短暂缓存，验收时先等待真实 `resolved_rate_multiplier` 变为目标值，再触发网关采集；没有把缓存中的旧响应误判为网关解析错误。

## 16. 全局监控总开关（2026-12-14，已实现）

### 16.1 目标与边界

增加一个全局总开关，一键暂停或恢复所有已配置渠道的自动采集，不再要求逐渠道关闭。只有“全局开启且渠道开启”才自动采集；全局开关不会把未配置或未单独开启的渠道自动纳入监控，避免对普通直连上游产生非预期请求。

- 全局关闭保留每个渠道的开关、平台、阈值、基线、观测和熔断记录，不重置成本或渠道状态。
- 恢复全局开关后，仅恢复原先已单独开启的渠道；人工确认新倍率、解除固化和人工启用渠道仍可使用。
- 默认全局开启，保证已有部署升级前后的实际行为一致。

### 16.2 Existing Logic and Related-Path Findings

- `channelCostMonitorHandler.Enabled` 当前只检查 `model.HasEnabledChannelCostMonitors()`，`Run` 每 10 分钟执行 `runChannelCostMonitorTask`（`controller/channel_cost_monitor_task.go:23-30`）。
- 渠道保存成功且 `enabled=true` 时会调用 `triggerChannelCostMonitor` 立即采集（`controller/channel_cost_monitor_http.go:131-132`）；只拦截定时任务会留下此入口。
- 立即采集在 goroutine 内重新读取监控行和渠道状态（`controller/channel_cost_monitor_http.go:202-225`），全局关闭必须在启动前和执行中各检查一次。
- `processChannelCostMonitor` 在上游响应后写观测、成本或熔断状态（`controller/channel_cost_monitor.go:274` 起）。若全局关闭发生在请求进行中，必须在任何数据库写入和通知副作用前丢弃本轮结果，不能只停止下一轮。
- 现有价格巡检设置已通过 `price_monitor_setting` 快照和 `PUT /api/price_monitor/settings` 持久化（`setting/price_monitor_setting/config.go`、`controller/price_monitor_http.go:162-180`），可复用同一管理入口；价格巡检 `enabled` 与成本监控总开关相互独立。
- 渠道详情已有 `GET /api/channel/:id/cost_monitor`，可在同一响应中附加全局状态，前端无需读取价格巡检配置，也不需要新增权限。

### 16.3 配置、API 与数据流

- `PriceMonitorSetting` 增加 `ChannelCostMonitorEnabled bool`，JSON/选项键为 `channel_cost_monitor_enabled`，代码默认 `true`；只读现有快照，不在请求路径查询 options 表。
- `priceMonitorSettingsRequest` 使用 `*bool` 接收该字段：旧客户端未提交时保持原值，新客户端保存价格巡检设置时一并写入。继续走现有 `AdminMenuPriceMonitorEdit` 权限、审计和 ConfigManager 持久化，不新增保存接口。
- `model.SaveConfigGroup` 的 `priceMonitorFields` 同步允许该字段，`validatePriceMonitorFields` 按布尔值校验；否则新前端提交会在落库前被拒绝，非法值也可能绕过控制器后留下不一致的 option。
- `GET /api/price_monitor/status` 的现有 `data.config` 自动返回该字段。
- `GET /api/channel/:id/cost_monitor` 的 `data` 保持监控字段不变并新增 `global_enabled`，由控制器组合监控行和全局快照，不增加数据库列或表。
- 数据流：管理员保存总开关 → 现有 options/快照发布 → 定时与立即入口读取快照 → 全局关闭时不请求上游；若关闭发生在采集途中，则响应返回后丢弃，不写观测、成本、渠道状态，也不发通知。

### 16.4 后台执行规则

- `channelCostMonitorHandler.Enabled` 改为全局开启且存在渠道开启；`Run`/`runChannelCostMonitorTask` 入口再次检查，覆盖手动触发和配置变化竞态。
- `triggerChannelCostMonitor` 在投递前及 goroutine 内读取监控行前检查全局状态，随后由 `processChannelCostMonitor` 在采集前再次拦截；全局关闭时允许保存渠道配置，但不发起立即采集。
- `processChannelCostMonitor` 在采集完成后、任何写入前再次检查；全局关闭时返回跳过结果，任务汇总和通知逻辑不得把它计为更新、熔断或恢复。
- 全局开关不改变 `ListEnabledChannelCostMonitors` 的持久化查询语义，避免暂停期间批量改写 `channel_cost_monitors.enabled`。

### 16.5 前端交互与文案

- “价格监控设置”增加独立的“启用渠道成本监控”开关，说明关闭会暂停所有渠道的定时和立即采集，但保留各渠道配置；保存沿用现有设置按钮和确认流程。
- 渠道抽屉通过现有监控 GET 查询 `global_enabled`。全局关闭时显示明确提示：配置会保留，当前不会请求上游，可到价格监控设置恢复；渠道字段仍可编辑保存，历史状态只读展示，不伪装成正常监控。
- 监控保存成功后同时失效渠道详情、列表和单渠道监控查询。新增前端文案同步 7 种语言；后端不新增用户错误类型。

### 16.6 Main Chain Impact / Shared Resource Audit / Concurrency

- 不修改 relay、计费结算或渠道选择。全局快照读取只发生在管理接口和后台监控任务，relay goroutine 新增同步工作为 0。
- 复用 `options` 表和 `price_monitor_setting` 内存快照；不新增 Redis 键、表、连接池或 goroutine 池。全局读取不增加每渠道 DB 查询，100k RPM 下 relay 新增 DB/Redis/锁调用均为 0。
- 监控任务原有的 `channel_cost_monitors`、`channel_cost_configs`、`channels` 写入路径不变；全局关闭只减少上游请求和数据库写入。

### 16.7 测试与验收

- 设置默认值、旧客户端省略字段、显式 true/false 和配置重载；按项目数据库验证矩阵在真实 MySQL、PostgreSQL 及 SQLite 回读选项，无需 schema 迁移。
- 全局关闭时定时与立即采集均为 0 次上游请求；恢复后只处理原先开启的渠道。
- 使用阻塞的可控上游覆盖“采集中关闭”：响应返回后不得写观测、成本、状态或发送通知。
- 人工确认/解除固化不受全局暂停影响；渠道配置在暂停时仍可保存。
- 前端覆盖设置提交、渠道暂停提示、保存后的查询刷新和 7 语言；运行相关 Go/Vitest、typecheck、lint、build，并以隔离真实服务验证全局关闭/恢复和现有渠道配置保留。

### 16.8 实现与验证记录

- 配置、定时任务、立即采集和采集后丢弃逻辑已按本节实现；保存链路同时覆盖控制器字段映射、`SaveConfigGroup` 白名单、布尔校验、快照发布和 option 落库。全局暂停不改变人工确认、解除固化或渠道配置保存行为。
- 新增文案已通过脚本写入 en、zh、zh-TW、fr、ja、ru、vi，并执行 `bun run i18n:sync`。
- SQLite 回归覆盖默认值、旧客户端保留、显式 false/true、非法布尔值和快照发布；真实 MySQL 8.0、PostgreSQL 9.6 容器均通过 `SaveConfigGroup` 的 option 回读及相关控制器用例。MySQL 5.7 在测试框架既有 `employee_commission_tiers.tier_group` 默认值迁移处失败，未执行到本功能用例。
- 真实 `httptest` 上游覆盖暂停时保存渠道配置且零上游请求、恢复后仅采集原开启渠道，以及阻塞上游响应期间关闭后的结果丢弃；人工确认和解除固化另有回归覆盖。
- 两个相关 Vitest 文件共 9 项通过，包含价格巡检与渠道保存后的查询失效断言；`bun run typecheck`、`bun run lint`（0 error，7 个既有 warning）和 `bun run build` 通过。
- 隔离 SQLite 真实服务已验证默认开启、关闭/开启保存、旧客户端省略字段、option 落库和重启后恢复关闭状态。浏览器实际登录后通过价格巡检设置开启并保存成功，状态/结果/成本查询均重新请求；渠道抽屉显示暂停提示且渠道开关与保存按钮可用，重启后渠道配置保留。
- 未配置 `SQL_DSN` 时完整 `controller` 包会在既有 `TestAdminAssignCustomerToEmployee_EmployeeNotFound` 因空数据库指针失败；该用例单独运行也复现，与本次功能无关。

## 17. 采集源识别与主题一致性修复（2026-12-14）

### 17.1 核查发现与实现

- NewAPI 采集会优先使用 `AccountBalanceURL`，原实现却只把渠道转发地址写入基线指纹，并按转发地址做任务主机分组。只修改账号余额地址时可能跨基线比较；不同转发地址共用同一采集地址时也可能并发请求同一主机。
- `priceMonitorRatioSourceFingerprint` 现在仅在配置了账号余额地址时，追加规范化后的实际采集地址。未配置该字段的渠道保留旧指纹，避免升级后无意义地重设全部基线；仅尾斜杠不同不会重设基线，实际地址变化会使旧基线失效。
- 定时任务按 NewAPI 实际账号余额地址分组；Sub2API 仍按渠道地址分组。即使两个渠道的转发地址不同，只要采集主机相同就保持串行。
- 渠道名称列的正常、自动更新、待确认和待配置图标改用 `text-success` / `text-warning` 主题语义色，移除 `text-emerald-600` / `text-amber-500` 固定色值；错误、固化和等待状态沿用既有语义色。
- 本次只调整控制器指纹、任务分组和前端图标，不改变 API、数据结构、全局开关、成本计算或 relay 路径，不新增共享资源。

### 17.2 回归与验证

- `TestPriceMonitorRatioSourceFingerprint` 覆盖账号余额地址变化和尾斜杠等价；修复前地址变化时指纹不变，修复后按预期变化。
- `TestChannelCostMonitorTaskSerializesSharedNewAPICollectionHost` 使用两个不同转发地址、不同上游账号和同一实际采集地址，以阻塞请求验证第二个请求不得在第一个释放前开始。该用例在修复前复现并发，修复后通过；无 `SQL_DSN` 时使用隔离 SQLite，真实 MySQL 8.0.46、PostgreSQL 9.6.24 均通过相关成本监控回归。
- 新增图标组件测试覆盖 `ok`、`updated`、`confirm`、`not_configured` 四种状态的语义色及固定色值回归；相关 4 个前端文件共 18 项测试通过。
- 真实 MySQL 8.0.46 上按 `Test[A-F]`、`Test[G-M]`、`Test[N-R]`、`Test[S-Z]` 四组执行完整 `controller` 包，全部通过。前端按 Vitest 官方 `--shard=1/4` 至 `4/4` 执行，335 个文件、3880 项测试全部通过。
- `go build ./... && go vet ./...`、`bun run typecheck`、`bun run build`、格式检查通过；lint 为 0 error、7 个既有 warning。
- 前端和控制器单次全量命令各两次超过 300 秒工具上限，未出现失败断言；随后用上述分片完整执行并取得通过结果。竞态检查未执行：本机 CGO 关闭且没有 gcc。
- 本次未重新启动真实浏览器做暗色视觉验收，未调用真实付费上游；临时数据库容器均已清理。
