# 普通用户个人安全告警未读提示

日期：2026-12-12。状态：用户已确认并完成本地实现与验证，未部署。

## Goals and Scope

普通用户（`role=1` 且非员工）存在尚未查看的本人安全告警时：

- 侧栏“审计日志”右侧显示未读数量；点击整个菜单进入“审计日志 → 我的安全”。
- “我的安全”页签显示同一数量；成功进入该视图后，将本次计数已经覆盖的告警标为已读，两个位置的提示同步消失。
- 0 条不显示；1–99 显示实际数量；至少 100 条显示 `99+`。页面可见时每 60 秒刷新，后台标签页暂停，重新聚焦时刷新过期数据。
- 已读位置按用户 ID 保存在当前浏览器的 localStorage。换浏览器或设备会重新计算未读；不新增服务端已读状态，也不把它作为安全审计事实。

员工继续使用“客户未处理风险”徽章，具备安全监控权限的管理员继续使用“未处理安全告警”徽章；不增加个人未读请求，不把“未读”和“未处理”相加。无管理权限的管理员、Root 的既有范围不变。个人安全列表、详情和处置结果仍全部只读。

## Existing Logic and Related-Path Findings

- `web/src/hooks/use-audit-pending-badge.ts:auditPendingScope` 目前只选择管理员 `security` 或员工 `customers`，普通非员工返回 `undefined`，因此不会请求或显示徽章。
- `web/src/hooks/use-sidebar-data.ts` 已将 `auditPending` 接到“审计日志”；`components/layout/components/nav-group.tsx` 已有展开、收起、移动端数字徽章、tooltip 和带 search 的导航，可直接复用。
- `web/src/features/usage-logs/audit/index.tsx` 对所有登录角色提供 `my-security` 页签，但页签目前只有文字。`self/index.tsx` 仅在选中该页签时挂载 `SelfSecurity`，可作为明确的已读时机。
- `web/src/features/usage-logs/audit/self/api.ts` 和 `controller/audit_self_security.go` 只有本人告警列表与详情，没有未读计数或已读接口。不能借用管理员 `/api/audit/security/pending-count`，其权限和“未处理”语义均不同。
- `service/auditsecurity/self_access.go` 通过 `queryAccountAlertRecords` 查询 actor/target 两条身份通道，并逐条执行 `accountAlertAccessible`。该函数按 `(last_seen,id)` 倒序、过滤后补足 21 条并去重；新计数必须复用同一身份核验，不能只按 `actor_id` 统计。
- `model/audit_security.go` 已有 actor/target 与 `last_seen,id` 的组合索引。`model/audit_query.go` 提供最多 2 连接的独立审计 main 读取池；`controller/audit_security.go:securityQueryContext` 提供 3 秒超时。
- 现有公告通知 `web/src/stores/notification-store.ts` 使用 Zustand persist 保存已读信息，但其数据未按用户隔离，不能直接存放本功能游标。本功能使用独立的按用户 ID 分区存储，避免同浏览器切换账号串状态。
- `web/src/components/ui/badge.tsx` 和 `tabs.tsx` 支持在现有页签内组合 Badge，无需新增通用控件或平行样式。
- 相关合同见 [个人安全只读视图](audit-self-security.md) 和 [员工/管理员未处理徽章](employee-customer-risk-badge.md)。后一文档明确没有已读标记；本设计只新增普通用户的个人提示，不改变其待办定义。

## Data Flow and API Contracts

侧栏/审计页业务 Hook → 当前用户的本地已读游标 → dashboard Bearer 会话 → `UserAuth` 和 session-only 检查 → 3 秒只读查询 → 独立审计池 → 本人可见且晚于游标的告警 → 封顶数量及本次最新游标 → React Query → 侧栏和页签 Badge。

新增：

`GET /api/audit/self/security/unread-count?read_updated_at=1794960010&read_alert_id=71`

- 两个参数必须同时缺省或同时提供；缺省表示该浏览器尚无已读位置。提供时均为正整数，二者共同表示 `(updated_at,id)` 高水位。
- 用户 ID 只从 `middleware.GetSessionAuthIdentity` 获取；不接受 `user_id`、角色、规则、状态或分页参数。匿名、PAT、模型 API Key 沿用现有拒绝合同。
- 成功响应：`{"success":true,"data":{"count":3,"latest":{"updated_at":1794960020,"alert_id":73}}}`。`count` 为 0–100，100 表示至少 100；无未读时 `latest` 省略。
- `latest` 是本次实际通过本人归属核验的最新未读告警，不是客户端提交的任意位置。前端只能推进到该游标，不能借请求参数伪造服务端状态。
- 路由加入现有 `/audit/self/security` 组和 `accessTokenSessionRule`；控制器复用 `securityQueryContext`、`selfSecurityResponse` 和现有 i18n 错误。

未读定义为 `(updated_at,id)` 严格大于本地高水位。`updated_at` 是检测/更新时刻，不是事件发生的 `last_seen`；因此检测器 120 秒回看后新产生的旧事件告警，以及已有告警的再次更新，都会重新成为未读。同一秒通过 ID 决胜。计数不受“我的安全”当前日期筛选、分页或详情打开状态影响。首次没有游标时，现存本人可见告警均属于未读；进入“我的安全”后以本次返回的 `latest` 一次推进，早于它的历史记录也随高水位视为已读。

## Read Cursor Lifecycle and Frontend Behavior

新增独立持久化 store，保存 `Record<userID, {updatedAt,alertId}>`。旧版 `lastSeen` 游标在读取时视为无效并按无游标重新计数：

1. 普通用户登录且有 dashboard session 时启用计数 Query；Query key 包含用户、session ID 和已读游标。
2. 计数成功后，侧栏和“我的安全”页签共享同一 React Query 数据，不各发一套请求。侧栏链接使用 `search:{scope:'my-security'}`，不附加管理端 `view=unresolved`。
3. 只有 `SelfSecurity` 实际挂载、计数成功且个人列表 `page.isSuccess` 时才推进游标；默认停留在“仅自己”、列表加载中/失败或仅收到后台计数都不会误清除。列表重试成功后可以推进。推进只向前，迟到响应不能把游标回退。
4. 游标变化触发新计数并隐藏已覆盖数量。计数响应之后才产生的新告警仍大于 `latest`，会保留为未读；不要求用户逐条打开详情。
5. 账号切换使用各自游标和 Query key，旧账号迟到数据不能写入新账号。退出后本地游标可保留用于下次登录，但其中只有数值 ID/时间，不含事件、IP 或凭据。
6. 请求失败、403 或数据格式异常时隐藏旧徽章，不显示虚假的 0，也不推进游标；非权限错误允许下一周期恢复，403 停止自动重试。沿用现有 `disableDuplicate`、AbortSignal、`staleTime/gcTime` 和静默后台错误配置。

页签复用现有 `TabsTrigger + Badge`，可访问名称包含“我的安全”和未读数量；侧栏 tooltip 使用新增的 `Unread security alerts: {{total}}`。新增前端文案通过 `add-missing-keys.mjs` 和 `bun run i18n:sync` 补齐七种语言，不直接编辑 locale JSON。

## Counting Logic and Edge Cases

服务层新增本人未读计数，通过 `queryAccountAlertRecordsAt(...,"updated_at")` 复用原列表的 21 条可见记录批次和归属规则；原 `queryAccountAlertRecords` 仍固定使用 `last_seen`，既有列表分页不变：

- 以已读更新时间为下界、当前时间为上界，按 `(updated_at,id)` 游标继续读取；过滤同一时间上 ID 不大于已读 ID 的记录。
- 每批仍执行 actor/target 身份核验、清理状态检查和去重。累计最多 100 条即停止；第一批可见记录作为 `latest`。
- 0/1/20/21/99/100/101、同秒不同 ID、actor/target 重复、隐藏记录穿插、历史记录和再次更新均按上述定义处理。
- 不可见或已清理记录不计数；数据库错误、超时或身份核验失败返回错误，不把部分扫描结果作为准确数量。
- 本地高水位不是服务端授权依据。即使用户修改 localStorage，也只能改变本人提示数量，不能读取他人数据或改变告警状态。

## Data Model, Configuration and Errors

无新表、列、后台任务、用户配置或环境变量。已读游标仅存浏览器；服务端接口只读。`audit_security_alerts` 新增两个普通复合索引：`idx_sec_customer_updated(actor_id,updated_at,id,purge_state)` 和 `idx_sec_target_updated(target_user_id,updated_at,id,purge_state)`，由现有 `MigrateAuditSecurity` 创建。

参数错误使用 `MsgInvalidParams`；存储不可用沿用 `audit_security.unavailable` 并记录内部日志。前端后台计数不弹 Toast、不跳全站错误页；个人列表原有错误和重试行为不变。响应和日志不包含凭据、证据正文、其他账号信息或 SQL。

## Main Chain Impact

所有新增工作只发生在 dashboard GET 和当前浏览器内。AI relay goroutine 同步新增 DB/Redis/锁/goroutine 均为 0；不修改认证刷新、告警检测、自动处置、计费、上游调用或响应流，不需要 relay 开关。30k/100k RPM 的每个 AI 请求没有新增工作。

## Shared Resource Audit

| 资源 | 使用方式及与 relay 的关系 |
| --- | --- |
| `audit_security_alerts/findings` | 仅复用个人只读列表已有的候选读取和身份核验；relay 热路径不读取这些表。 |
| 审计 main 读取池 | 复用最多 2 个连接和 3 秒超时，不新建池，不借用 relay 连接；低频 dashboard 查询仍共享数据库 CPU/I/O。 |
| users/tokens/channels、Redis、后端内存缓存 | 不新增访问；已读状态不进入用户设置或 relay 缓存。 |
| 浏览器 localStorage / React Query | 按用户和会话隔离，仅保存游标与封顶计数；不是后端共享状态。 |
| worker、文件、锁 | 均不新增。 |

## Concurrency and Index Design

该接口不按 AI RPM 扩展。M 个可见普通用户会话稳态约产生 `M/60` 次计数请求/秒，聚焦和主动进入另计；后台标签页暂停，React Query 去重侧栏与页签观察者。

每个请求最多收集 100 条可见告警，正常约需 5 个现有 21 条批次的逻辑读取；每批含 actor/target 两路候选、主键字段读取及必要的历史快照核验。隐藏记录密集时实际读取可能更多，受 3 秒超时约束，失败时不返回部分数量。不并发放大两路查询，不新增 goroutine。

原事件时间列表复用 `(actor_id,last_seen,id)` 与 `(target_user_id,last_seen,id)`；未读计数使用新增 `(actor_id,updated_at,id,purge_state)` 与 `(target_user_id,updated_at,id,purge_state)`。须在真实 MySQL/PostgreSQL 用代表性数据检查首批、续批、同秒边界和隐藏候选的 EXPLAIN；LIMIT/100 封顶不能替代扫描量检查。新增索引需要覆盖新库、模拟旧库缺少索引后的升级及再次迁移无 DDL；生产建索引前仍需按发布清单在目标 schema 副本演练。

## Concrete Changes and Verification

1. `service/auditsecurity/self_access.go`：增加封顶未读计数及最新游标 DTO；`customer_access.go` 抽出可选时间列的共用查询但保持原列表调用不变；`model/audit_security.go` 注册两个更新时间索引。
2. `controller/audit_self_security.go`、`router/api-router.go`、`middleware/access_token_routes.go`：增加 session-only GET 路由、参数解析和既有错误映射。
3. `web/src/hooks/use-audit-pending-badge.ts`：增加普通用户 `my-security` 范围、计数响应校验和共享 Hook；保持管理员/员工优先级不变。
4. 新增个人已游标 store；`audit/index.tsx` 和 `self/index.tsx` 接入页签 Badge、直达及挂载后的单调已读推进。侧栏通用组件和受保护的认证/HTTP 基础文件不改。
5. 先补回归测试，再实现：后端覆盖边界、归属、去重、同秒、再次更新、错误和 PAT/匿名拒绝；前端覆盖普通用户显示、其他身份不新增请求、0/1/99/99+、两处同步、点击落点、成功进入才已读、新告警保留、账号切换、失败不清除、轮询/聚焦/取消。
6. 运行受影响 Go 包与路由/认证测试、前端相关 Vitest、TypeScript 检查、lint、生产构建和 `git diff --check`。按已读取的 `docs/production-environment.md` 与 `docs/release-checklist.md`，在隔离的真实 MySQL/PostgreSQL 环境验证查询和权限并记录版本、命令、结果与未执行项；不连接生产或共享开发库。
7. 浏览器以普通用户完成真实登录 → 出现未读 → 点击侧栏 → 我的安全 → 两处清零 → 新告警再次出现，并检查刷新、窄屏、深浅色和七种语言。员工和管理员原未处理入口做对照回归。

## Assumptions

- “未读提示”指截图箭头所指的侧栏“审计日志”和“我的安全”页签，采用与现有风险徽章一致的数字及 `99+`。
- 本次只给普通非员工用户增加该提示；员工和管理员现有待办徽章不被替换。
- 进入“我的安全”即表示已读，不要求逐条打开详情；已读状态只需当前浏览器持久化，暂不要求跨设备同步。

## 实现与验证结果（2026-12-12）

- 后端落点为 `CountSelfSecurityAlerts`、`GetSelfSecurityUnreadCount` 和 `GET /api/audit/self/security/unread-count`。最终计数按 `(updated_at,id)`，最多返回 100 及最新可见游标；路由已登记 session-only，未增加写接口或配置。
- 前端落点为 `useSelfSecurityUnread`、`useSelfSecurityReadStore`、现有侧栏徽章和 `TabsTrigger + Badge`。普通非员工用户使用 `my-security` 范围；员工和管理员优先级不变。`SelfSecurity` 仅在挂载后的第一次计数及列表均成功时推进游标；列表失败不清除，停留期间的新告警保持未读，重新进入后再清除。
- 复审发现的首版问题均有先失败的回归用例：旧事件时间但新检测时间的告警原先计数为 0，修复后为 1；列表失败原先错误推进游标，修复后保持未读并在重试成功后清除。其他用例覆盖数量边界、同秒 ID、actor/target、他人隔离、清理/隐藏、更新后重新未读、取消不返回部分数量及 HTTP 参数/session。
- `go test ./service/auditsecurity ./controller ./router ./middleware -run 'TestSelfSecurity|Test.*AccessToken' -count=1` 通过；完整 `go test ./service/auditsecurity -count=1` 通过，覆盖共用账号查询的既有员工/个人路径。
- 真实 MySQL **8.0.46**、PostgreSQL **18.7** 分别通过全部 `TestSelfSecurity`，包括新库索引、模拟旧版缺少两个索引后的升级、再次迁移无 DDL 和 `TestSelfSecurityQueryPlans`。计划检查区分原 `last_seen` 列表与新 `updated_at` 计数，后者使用 `idx_sec_customer_updated` / `idx_sec_target_updated`。两种数据库还分别完成实际应用的新库启动、删除索引后的升级启动和再次启动；规范化 dump 的非结构差异后 schema 完全一致，重启日志无审计表 DDL。本轮独立容器及临时库已清理，未连接业务库；生产 schema 演练未执行。
- 前端相关 4 个测试文件共 **90** 项通过，其中本功能 Hook/个人视图 27 项，员工和管理员原徽章路径同步回归。`bun run typecheck`、定向 lint、`bun run build` 和实际后端 `go build` 通过。七语言各新增 `Unread security alerts: {{total}}`，经规定脚本写入并执行 `i18n:sync`。
- 使用最终前端构建和实际 Go 服务完成真实浏览器闭环：普通用户登录后侧栏显示未读，点击直达 `?scope=my-security` 并在列表成功后清零；随后写入 `last_seen` 早一小时、`updated_at` 为当前时间的告警，刷新后侧栏重新显示未读 1。临时账号、数据库、服务和构建目录已清理。
- 首轮根目录 `go test ./...` 已执行但未全绿：既有 `TestAdminAssignCustomerToEmployee_EmployeeNotFound`、`TestUserSessionPreviousRefreshHashSchemaUsesNullableVarchar` 发生 nil 指针，`service` 包因 `SQL_DSN` 未配置退出；这些失败不涉及本次修改文件，未为通过而修改或删除。未部署，也未进行与本功能无关的 AI 渠道/计费验收。
