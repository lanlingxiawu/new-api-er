# 审计日志清理保留余额与充值记录

日期：2026-12-16；2026-12-17 确认并纳入 `logs` 充值保留
状态：已在本地实现。未执行现有业务库清理，未部署。

## Goals and Scope

日志维护中的“清理审计日志”、历史日志清理后的审计保留期任务，以及“清理历史日志”对 `logs` 的删除，都要留下资金记录。审计侧以下记录即使早于截止时间也保留：

- 管理员/Root 对用户余额的增加、扣减、覆盖，包括成功和失败记录；
- 管理员补单、支付平台核对后完成充值等 `user.topup_complete` 记录；
- 兑换码创建、修改、删除等管理审计；
- 管理员发放/重置用户订阅及订阅额度相关审计；
- 员工提成业绩调整和回滚审计；
- 已有访问令牌审计中，路由明确属于充值、兑换、邀请额度转入、订阅购买或上述资金管理接口的记录。

`logs.type = LogTypeTopup`（数值 1，界面「充值 / Top-up」）同样永久保留。该类型是充值业务记录的稳定分类，不按 `content` 文本猜测。当前写入点全部落在此类型：

- 在线支付成功：易支付、Stripe、Creem、Waffo、Waffo Pancake、支付宝、微信、Infini；
- 管理员补单完成订单；
- 兑换码兑换成功；
- 订阅购买成功，含外部支付和余额支付；
- 管理员余额增加、扣减、覆盖的成功记录。失败的余额调整只写审计、不写 `logs`。

消费、错误、退款、系统赠送（签到、注册奖励、邀请奖励）、残留的管理/登录行仍按原截止时间删除。错误日志清理本来就只删 `LogTypeError`，不另改。财务数据清理、订单表和钱包余额不在本次范围。邀请额度转入不写 `logs`。

不新增表、列、索引、任务类型、API、权限或配置项。资金类审计和 `LogTypeTopup` 不再受手动截止时间或 `audit_log_setting.retention_days` 影响；其余记录维持原清理语义。

## Existing Logic and Related-Path Findings

| 已核对代码 | 已确认行为及本次衔接 |
| --- | --- |
| `model/log.go:1243-1299` | `CountOldLog` / `DeleteOldLogBatch` 只按 `created_at < target` 删除全部 `logs`，ClickHouse 为一次同步 mutation。历史日志清理必须改成同一谓词排除 `type = 1`，否则计数与删除不一致，或 ClickHouse 仍会删掉充值记录。 |
| `model/audit_log.go:419-475` | `CountOldAuditLog` 只按 `created_at < target` 计数；`DeleteOldAuditLogBatch` 关系库先取 ID 再按 ID 删除，ClickHouse 执行一次同步 `ALTER TABLE ... DELETE`。当前没有资金记录排除条件。 |
| `service/system_task.go:392-558` | 手动 `scope=audit` 和历史日志清理分别复用上述计数/删除原语。手动任务以“可删剩余数为 0”作为完成条件，因此计数与删除必须使用完全相同的保留谓词，否则保留记录会让任务无法收敛。 |
| `service/system_task.go:560-590` | 历史日志完成后，`runAuditLogCleanup` 按保留期附带清理审计，最多 2000 批。该入口也必须保留资金记录。 |
| `controller/system_task.go:14-51`、`middleware/audit.go:99-109,210-223` | API 继续使用 `POST /api/system-task/log-cleanup?scope=audit&target_timestamp=0&audit_target_timestamp=...`；权限和审计留痕不变，无需新增请求参数。 |
| `controller/user_quota.go:15-98` | 余额增加/扣减/覆盖分别写 `user.quota_add`、`user.quota_subtract`、`user.quota_override`，成功和失败均有审计；同时向 `logs` 写一条 `LogTypeTopup`。不能把所有 `user.manage` 或整个 `/api/user/manage` 都保留，因为该路由还包含禁用、删除、升降角色等无关操作。 |
| `controller/topup.go:683-708`、`controller/admin_token_topup.go:15-82` | 管理员补单和管理员访问令牌核对充值都写 `user.topup_complete`。失败请求可能由 `middleware/audit.go` 以同一 action 兜底，故不按 `success` 过滤。 |
| `model/topup.go`、`model/redemption.go:184`、`model/subscription.go:655,857`、`controller/user_quota.go:91` | 上述成功入账都写 `logs.type = 1`。扣减和覆盖也使用该类型，因此保留整个类型，避免按文案拆分时漏掉历史充值。 |
| `model/error_log_cleanup.go` | 错误日志清理以 `type = LogTypeError` 为删除条件，已经不会删除充值记录。 |
| `controller/user.go:1789-1820`、`model/redemption.go:136-185` | 用户兑换成功只写 `logs` 的 `LogTypeTopup`，没有独立成功审计；`controller/redemption.go` 与 `middleware/audit.go:67-71` 则产生兑换码管理审计。 |
| `controller/subscription.go:417-515`、`model/log.go:292-315` | `subscription.user_quota_reset` 通过 `RecordLogWithAdminInfo(..., LogTypeManage, ...)` 写入审计时，顶层 `Action` 为空，真实动作在 `other.op.action`。只检查 `audit_logs.action` 会误删这类记录。 |
| `model/audit_activity.go:63-79` | 展示层已经采用“顶层 action 为空时读取 other.op.action”的兼容规则，清理分类需要覆盖同一历史形状。 |
| `middleware/audit.go:333-398` | 访问令牌请求审计可能没有操作 action，但 `RecordAuditLog` 会从 Gin 上下文写入规范化路由模板。资金路由作为兜底保留依据，不使用原始 URL 或请求正文。 |
| `model/user.go:843-879` | 邀请额度转入余额会修改 `aff_quota` 和 `quota`，当前没有专门操作审计；若通过访问令牌调用，只能依据 `/api/user/aff_transfer` 路由保留对应访问审计。 |
| `model/user.go:1127-1137` | 普通 `user.update` 明确不修改 `quota`、`aff_quota` 等资金列，因此无需把全部用户编辑审计纳入保留范围。 |
| `web/src/features/system-settings/maintenance/history-log-cleanup.tsx:330-355` | 审计确认框声称删除截止时间前所有审计日志；历史日志确认框声称删除所有日志。两处都要写明保留范围。 |
| `web/src/features/system-settings/maintenance/log-settings-section.tsx:302-320` | 保留期说明目前表示所有到期审计都会删除，也需补充资金类例外。 |

相关既有设计：`audit-log-manual-cleanup.md`、`audit-log-retention-and-role-projection.md`。代码优先；本次只改变审计清理候选范围，不改变采集、查询、导出或安全告警存储。

## Retention Classification

使用明确的动作清单，不使用 `content` 模糊匹配，不按用户名、角色、员工身份或成功状态过滤。初版清单与当前写入点一一对应：

| 分类 | action |
| --- | --- |
| 钱包余额 | `user.quota_add`、`user.quota_subtract`、`user.quota_override` |
| 充值完成/补单 | `user.topup_complete` |
| 兑换码管理 | `redemption.create`、`redemption.update`、`redemption.delete`、`redemption.delete_batch`、`redemption.delete_invalid` |
| 订阅资金/额度 | `subscription.bind`、`subscription.plan_reset`、`subscription.user_plan_reset`、`subscription.user_quota_reset` |
| 员工业绩资金 | `employee.performance_adjust`、`employee.performance_revert` |

同一动作同时匹配顶层 `action` 和历史/特殊写入形状的 `other.op.action`。新增资金类 action 时必须同步该清单并增加删除保护测试。

路由只作为无 action 记录的补充依据，覆盖当前实际资金入口：

- `/api/user/topup`、`/api/user/topup/complete`、`/api/user/topup/reconcile`、`/api/user/topup/platform-status`；
- `/api/user/pay`、`/api/user/stripe/pay`、`/api/user/creem/pay`、`/api/user/waffo/pay`、`/api/user/waffo-pancake/pay`、`/api/user/alipay/pay`、`/api/user/wechat/pay`、`/api/user/infini/pay`；
- `/api/user/aff_transfer`；
- `/api/redemption/`、`/api/redemption/batch`、`/api/redemption/invalid`、`/api/redemption/:id`；
- `/api/subscription/balance/pay`、`/api/subscription/epay/pay`、`/api/subscription/stripe/pay`、`/api/subscription/creem/pay`、`/api/subscription/waffo-pancake/pay`；
- `/api/subscription/admin/bind`、`/api/subscription/admin/plans/:id/subscriptions/reset`、`/api/subscription/admin/users/:id/subscriptions/reset`。

`/api/user/manage` 故意不进入路由清单；该入口只有命中上述余额 action 的记录才保留。`option.payment_compliance`、支付配置、套餐元数据编辑和纯查询/导出不是余额变动记录，不纳入动作保留清单。

## Data Flow and API Contracts

1. 管理员仍按原页面选择截止时间并确认；请求、响应、任务状态和权限合同不变。
2. 手动审计任务或保留期任务计算原截止时间。
3. 模型层构造唯一的“可删除旧审计”谓词：`created_at < cutoff AND NOT balance_related`。
4. `balance_related` 由顶层 action、嵌套 `other.op.action`、规范化 route 三部分取 OR；空值归一化为空字符串，避免 SQL `NULL` 三值逻辑意外扩大删除或保留范围。
5. 计数、关系库候选 ID 查询和 ClickHouse mutation 复用同一谓词及参数，不能在 ClickHouse 分支退回仅按时间删除。
6. 关系库仍按 `created_at,event_id` 取有限 ID 后删除；受保护记录不进入计数和候选集，任务最终正常达到 100%。
7. `logs` 使用同一原则：可删谓词为 `created_at < cutoff AND type <> LogTypeTopup`。计数、关系库 `created_at,id` 取 ID、按 ID 删除和 ClickHouse mutation 共用该谓词。`type` 为空或非 1 的旧行仍可删除。
8. 页面仍展示实际删除数；保留记录不计入 `total/processed/remaining/deleted_count`，不新增“保留数量”字段。

嵌套 action 使用各数据库已有 JSON 能力读取，不使用跨库不兼容的统一 JSON 运算符：SQLite `json_extract`、MySQL `JSON_UNQUOTE(JSON_EXTRACT(...))`、PostgreSQL `other->'op'->>'action'`、ClickHouse 沿用现有 worker 的 `JSONExtractString(toJSONString(other), 'op', 'action')` 形式。JSON 损坏或表达式执行错误时清理失败并保留尚未提交的数据，不得为继续任务而退回全量时间删除。

## Data Model, Config and Index Design

无 schema、迁移和配置变化。`audit_log_setting.retention_days=0` 仍表示不清理审计；正数表示清理到期的非资金审计。`logs` 没有独立保留期配置，手动历史清理继续使用原截止时间，只是跳过 `type = 1`。手动清理仍允许独立于保留期执行。

继续复用 `created_at`、`idx_audit_time_event(created_at,event_id)` 和关系库主键。action/route/JSON 条件作为时间索引候选上的残余过滤，不新增索引。资金记录占比高时，关系库可能需要扫描较多受保护行才能凑满一批，但仍在既有后台批超时、批间隔和任务预算内执行；不得为了提速取消保护或使用无界删除。

## Business Logic and Edge Cases

- 截止边界不变：仅清理 `created_at < cutoff` 的可删记录，等于截止时间的记录保留。
- 所有资金 action 无论成功、失败、操作者角色或当前页面筛选均保留。
- 顶层 action 与嵌套 action 任一命中即保留；route 命中也保留，用于兼容无 action 的访问审计。
- 不保留 `/api/user/manage` 下的禁用、启用、删除、升降角色等 `user.manage`/`generic` 记录。
- 重复执行同一清理时，资金审计和充值日志仍存在但可删计数为 0，任务应成功返回 0，不出现“有剩余但删除 0”的伪失败。
- 受保护记录与普通记录交错且数量超过批大小，逐批删除后受保护记录必须完整保留。`logs` 中早于截止时间的消费记录仍删除，同时间的 `type = 1` 保留。
- 已提交删除不可撤销；超时、失租或错误沿用现有任务失败语义，重试只处理仍可删记录。
- 本功能不恢复此前已经删除的数据，也不主动执行生产清理。

## Error Handling and Interaction with Existing Subsystems

沿用 `dataCleanupError`、`ApiErrorI18n`、任务内部日志和脱敏的 `cleanup.failed`。任何数据库方言不支持或 JSON 查询失败都使当前清理失败并记录内部原因，不切换到无保护删除。

不修改充值事务、余额缓存、订单、兑换码、订阅、员工提成、审计写入、安全告警或导出逻辑。安全监控仍可能引用已保留的资金审计；非资金原始审计删除后的既有告警行为不变。错误日志清理和财务数据清理的删除条件不变。

## Frontend Interaction and i18n

- 审计清理确认框改为“永久删除截止时间前的非资金类审计记录”，并明确余额调整、充值/补单、兑换码和订阅额度等记录保留；继续说明安全告警保留。
- 历史日志确认框改为删除截止时间前的非充值日志，并写明类型为充值的记录保留。消费、错误和系统日志仍删除。
- 审计保留期说明补充“余额及充值等资金类记录始终保留”。历史日志没有单独保留期，不新增设置项。
- 不增加按钮、弹窗或设置项，复用现有 `ConfirmDialog`、日期控件和任务进度。
- 更新 en、zh、zh-TW、fr、ru、ja、vi 七种 locale，保持插值变量一致；前端测试断言新说明可见且请求参数不变。

## Main Chain Impact

relay goroutine 新增同步/异步 DB、Redis、锁、等待和 goroutine 均为 0。改动仅存在于既有管理页面和后台日志清理 runner，不改变 AI 请求、计费、充值或结算执行路径，不需要新增功能开关。

30k+/100k RPM 下每个 AI 请求新增成本为 0。清理仍共享日志数据库存储 I/O；关系库使用既有独立单连接维护池，保留期附带路径仍使用原 LOG_DB 池和 2000 批上限，不增加并发清理任务。

## Shared Resource Audit and Concurrency Analysis

| 资源 | 本次行为 |
| --- | --- |
| `audit_logs` | 后台按时间及资金保护谓词计数/删除；relay 不直接读取，既有审计写入和 relay IP 后台观察仍共享该表 |
| `logs` | 历史清理按时间删除非充值行；`type = 1` 不进入计数和候选集。订单、钱包、兑换码、订阅、提成表仍不读取、不删除 |
| `system_tasks/system_task_locks` | 完全复用现有单活动任务、租约和进度 |
| 日志 DB 连接池 | 不增加连接数或新池；每批 SQL 数和 goroutine 数不变 |
| Redis/内存缓存/文件/worker 池 | 不新增访问或修改 |

100k RPM AI 流量下无每请求新增 DB/Redis 调用。清理侧每批仍为一次候选查询加一次按 ID 删除，外加既有计数和任务进度写入；ClickHouse 仍为一次同步 mutation。

## Test-First and Validation Plan

先扩展 `model/audit_log_retention_test.go` 和 `service/audit_log_cleanup_test.go`，再修改实现：

1. 表驱动覆盖每个保留 action 的顶层和嵌套形状，以及每个资金路由；成功/失败、管理员/Root/用户身份均保留。
2. 普通登录、访问令牌、渠道操作、用户删除/禁用、支付配置和非资金 generic 记录仍删除；特别验证 `/api/user/manage` 的无关操作不会误保留。
3. 混合超过一个批次的数据，验证计数只含可删行、分批删除收敛、第二次执行为成功 no-op、截止边界不变。
4. 手动 `scope=audit` 和保留期附带清理分别验证资金审计保留、删除数量准确。
4b. `scope=usage` 的 `CountOldLog` / `DeleteOldLogBatch` 在 SQLite、MySQL、PostgreSQL 上保留全部 `type = 1`（在线充值、补单、兑换、订阅购买、管理员增减覆盖），并删除同时间段的消费、错误、退款、系统行。第二次执行为成功 no-op。ClickHouse 使用同一 `type <> 1` 谓词；环境不可用时记为未执行。
5. 空 action/route/other、JSON 缺失字段和非法截止时间覆盖空值及错误分支；上下文取消时不删除。
6. 在真实隔离 MySQL/PostgreSQL 上运行混合数据清理并核对 EXPLAIN 仍利用时间索引；SQLite 仅作补充。按 `docs/production-environment.md` 和发布清单记录版本、命令及结果。
7. ClickHouse 使用隔离库验证同一谓词、嵌套 action 和 mutation 保留结果；环境不可用时明确记为未执行，不以关系库结果代替。
8. 运行相关 Go 包测试及根模块回归，前端相关 Vitest、`bun run typecheck`、lint 和生产构建。检查变更文件格式及 locale UTF-8 无 BOM。
9. 仅在隔离夹具中断言删除，不对现有业务库执行清理，不全局清空表。

## Planned Changes

- `model/audit_log.go`：集中定义资金 action/route 分类和统一可删谓词，应用于计数、关系库分批删除及 ClickHouse mutation。
- `model/log.go`：`CountOldLog` 与 `DeleteOldLogBatch` 的关系库和 ClickHouse 路径排除 `LogTypeTopup`。
- `model/audit_log_retention_test.go`、`model/log_test.go`、`service/audit_log_cleanup_test.go`：增加上述回归矩阵。既有“旧日志全部删除”断言改为只删除非充值行。
- `web/src/features/system-settings/maintenance/history-log-cleanup.tsx`、`log-settings-section.tsx`：更新确认及保留期说明，不改交互和 API。
- 对应前端测试、七种 locale、本设计文档及既有审计清理设计中受影响的旧描述。
- `setting/operation_setting/audit_log_setting.go` 的保留期注释同步说明资金类例外。

## Verification

2026-12-17 本地验证：

- `go test ./model/ -run TestCleanupPreservesBalanceOnSQLite` 通过。隔离 SQLite 覆盖全部资金 action 的顶层和 `other.op.action`、全部资金路由、`/api/user/manage` 的无关操作仍删除、充值类型保留、消费/错误/退款/系统行删除、分批上限和第二次 no-op。损坏 JSON 使计数失败且不删除；空 JSON 可继续。`EXPLAIN QUERY PLAN` 使用 `idx_audit_time_event`。
- 真实 PostgreSQL 18.7 隔离 schema 中的服务层清理、工作流、旧载荷和索引计划测试通过；真实 MySQL 8.0.46 同组测试通过。ClickHouse 25.8.33.6 的手动审计 mutation 测试通过，顶层/嵌套资金动作和资金路由均保留。本次配置不使用 ClickHouse，未执行 ClickHouse 大规模测试或 `logs` 充值类型专项实删。
- 按 `fixture.json` 在专用 PostgreSQL 18.7 容器构造 80 天数据：每天 5,000,000 条 `logs`，共 400,000,000 条近期行，另加 100,000 条过期行；`audit_logs` 按 1% 构造 4,000,000 条近期行和 100,000 条过期行。80 个每日分桶均核对为 5,000,000 条，17 个日志索引和 16 个审计索引定义逐项一致。`logs` 表及索引约 248.364 GiB，`audit_logs` 约 3.787 GiB；`fsync/full_page_writes/synchronous_commit` 均在测量前恢复为 `on`。
- 真实应用初始化、登录、设置 API 和后台任务完成大规模验收。手动审计任务删除 49,797 条非资金审计，耗时 125.847 秒；历史日志任务删除 99,900 条非充值日志并附带删除 49,850 条非资金审计，耗时 12.083 秒。两个重复任务均成功且删除数为 0。
- 独立 SQL 最终核对：100 条过期充值日志、353 条过期资金审计全部保留；其中 55 条显式顶层/嵌套/路由控制样本全部存在，可删控制样本为 0；400,000,000 条近期日志和 4,000,000 条近期审计保持不变。候选查询计划使用 `idx_created_at_id` 和 `idx_audit_logs_created_at`。这是本机功能验收，不是生产硬件容量或持续负载基准。
- 日志维护 Vitest 16 项、`bun run typecheck`、`bun run build`、`go build ./...`、`go vet ./model/ ./service/` 通过；lint 为 0 error、7 个无关既有 warning。七种 locale JSON 均可解析且无 UTF-8 BOM。
- `model` 全包在真实 PostgreSQL 中有两个用户会话测试失败：`TestRotateUserSessionRefreshRaceAndReuse`、`TestRevokeUserSessionByRefreshHashRequiresSecret`。二者在全新数据库中单独运行也失败，不属于本次清理改动，未为获得全绿而修改或跳过；清理专项均通过。
- 命令、任务、查询计划、数据库版本和回归证据保存在 `_local/audit-log-cleanup-scale-20261217/`。专用容器和卷保留用于复核，未清理任何既有业务库，也未部署。
