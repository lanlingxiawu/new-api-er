# 审计日志导出筛选编辑

状态：用户已确认并实现；前端及相关后端验证通过，Go 全量测试的非本次改动路径失败见文末记录。

## 目标与范围

将“导出审计日志 → 新建导出”中的只读筛选摘要改为可编辑筛选控件。弹窗仍以列表当前**已应用**的条件初始化，用户可在本次导出前修改时间、结果、分类及当前权限允许的其他条件；修改只影响本次导出，不反向修改列表草稿、已应用查询或分页。

本次不新增筛选种类，不改变导出任务、文件格式、任务历史、下载、权限或后台配置，也不为导出历史增加筛选。后端已经支持所需筛选和查询语义，预计只修改前端及相应测试。

## Existing Logic and Related-Path Findings

| 代码位置 | 已验证的当前行为与本次接入方式 |
| --- | --- |
| `web/src/features/usage-logs/audit/export/audit-export-panel.tsx:75-102,141,206-217,337-342` | 打开弹窗时对已应用参数拍快照；本地 `filters` 目前只用于修改时间，提交时其余值仍来自快照。“筛选条件”只调用 `auditFilterSummary` 展示文本，这是截图中无法筛选的直接原因。 |
| `web/src/features/usage-logs/audit/components/audit-log-viewer.tsx:91-120,178-214,253-290` | 列表区分草稿 `draft` 和已应用 `filters`；导出接收的是已应用 `params`，包含令牌当前/历史模式合成的条件和 `accessOnly` 的固定分类，不包含未点击搜索的草稿。 |
| `web/src/features/usage-logs/audit/components/audit-log-filter-bar.tsx:35-313` | 已有结果、分类、IP、操作者身份、操作来源、路由、异常 IP、令牌标识、请求 ID、用户名及令牌范围控件，并处理角色和 scope 的显示规则；当前与表格工具栏耦合，需抽出字段组供列表和导出共同复用。 |
| `web/src/features/usage-logs/audit/components/audit-route-select.tsx:37-171` | 路由选项只在下拉打开后请求，250ms 防抖，按 scope、已应用时间、角色和权限建立查询键，支持失败重试和加载更多；导出中复用该组件，以当前导出时间作为选项查询范围。 |
| `web/src/features/usage-logs/audit/export/api.ts:6-53` | `auditExportSnapshot` 已移除分页并把 `success` 字符串转为可选 boolean；self 使用公开字段白名单。`createAuditExport` 已提交完整 `{filters,options}`，无需新 API 封装。 |
| `controller/audit_export.go:46-100` | 后端严格接受 `start_timestamp/end_timestamp/category/success/username/request_id/token_ref/exclude_token_ref/ip/actor_type/auth_method/route/route_missing/ip_risk`，拒绝未知字段和 null；self 拒绝跨用户、身份、路由及风险字段，并由服务端绑定当前用户。 |
| `controller/audit_filters.go:232-259`、`model/audit_log.go:182-251` | 列表与导出共用分类、IP、身份、来源、路由和互斥校验；普通导出通过 `AuditLogQuery` 应用全部条件，非 Root 的角色可见性仍由查询层限制。 |
| `service/auditexport/source.go:85-119,145-226` | 后台任务使用创建时固定的筛选快照；风险导出逐批复核权限和风险修订号，普通/风险读取均走既有导出池、投影和 CSV.GZ 输出，无需修改执行器。 |
| `web/src/features/usage-logs/audit/export/filter-summary.ts` | 摘要仍用于导出历史任务，不能因新建页改为可编辑控件而删除；现有枚举和 false 的显示转换继续复用。 |
| `web/src/features/usage-logs/audit/__tests__/viewer.test.tsx:868-985`、`export/api.test.ts` | 已覆盖已应用令牌条件、false、无分页、缓存隔离及无安全导出权限时保留风险条件；本次在此基础上增加“编辑后提交”的行为测试。 |

相关既有设计为 `audit-log-export.md`、`audit-log-filter-enhancements.md` 和 `audit-log-usability-and-export-access.md`。代码确认当前缺口在新建导出界面，不在后端筛选能力。

## 交互与数据流

1. 用户点击“导出”时，仍从列表已应用参数生成不可变初始快照，去除 `p/page_size/cursor`，保留固定分类和令牌范围隐含条件。
2. 新建页显示现有时间选择器，以及共用的主要筛选和高级筛选字段。字段使用响应式网格，正文继续纵向滚动；“更多选项”只承载时区、表头和 Excel 兼容选项。
3. 所有控件直接编辑本次弹窗的草稿状态，不触发审计列表搜索，也不修改外层列表状态。路由选项只在其下拉打开时查询，并随本次导出的时间范围更新。
4. 点击“开始导出”时统一 trim 文本条件，将“全部”和空输入转为 `undefined`，将结果转为 boolean，再通过现有 `auditExportSnapshot` 白名单生成请求。创建中禁用时间、筛选和输出选项，防止重复提交。
5. 创建成功后沿用现有行为切换到导出历史；历史摘要读取任务自己的 `audit_filters`，不是当前弹窗草稿。关闭弹窗不取消已提交任务。

## 筛选规则与边界

- 管理视图可编辑结果、分类、IP、操作者身份、操作来源、路由、异常 IP、令牌标识、请求 ID 和用户名；选项继续按当前角色裁剪，Root/未知身份不会向普通管理员开放。
- 仅本人视图只显示公开活动合同允许的字段，不显示用户名、操作者身份、路由或异常 IP；用户归属仍由服务端绑定，不能通过请求体指定他人。
- 令牌访问历史视图固定 `category=access_token`，显示“全部/当前/历史令牌”选择，而不是暴露原始指纹输入。当前和历史分别映射到 `token_ref=currentTokenRef`、`exclude_token_ref=currentTokenRef`，全部则清除两者；当前令牌不可用时，受限选项保持禁用或不可提交，用户可明确改为“全部令牌”。
- `route` 与 `route_missing` 继续由同一路由选择器互斥设置；`success=false` 必须保留为布尔 false，不能因空值过滤被丢弃。
- 风险筛选只有在管理视图具备安全 read/export 且后端返回 `risk_export_enabled=true` 时才可编辑和提交。无权限时已有风险值仍可见并保持禁用，继续显示权限说明；不得为让任务通过而自动删除风险条件、扩大导出范围。
- 前端沿用后端下发的 `max_range_sec`，不套用列表的 30 天限制；IP、指纹、路由及其他字段仍由后端严格校验，前端校验不能替代服务端校验。

## API 合同与授权

沿用现有端点，不增加路由、参数或权限：

- `POST /api/audit/export/jobs`：管理控制台会话 + `audit.read` + `audit.export`，风险条件另需安全 read/export。
- `POST /api/audit/self/export/jobs`：本人控制台会话及既有导出开关，服务端固定当前用户和 self 投影。
- 请求体仍为 `{filters:{...},options:{header,csv_bom,timezone}}`，响应仍为 `{success:true,data:{job_id}}`。
- 路由选项继续使用既有 `GET /api/audit/routes`，仅管理视图可用；不新增导出专用选项接口。
- 创建、任务列表、详情、取消/删除、download-url、签名下载和后台 worker 的现有授权及 403 撤权流程全部保持不变。

## 数据模型与配置

不新增或修改 SQL 表、列、索引、Redis 任务结构、下载授权版本、配置键或环境变量。筛选仍随既有 `LogExportJob.AuditFilters` 保存；旧任务和已生成文件无需迁移。

## 实现落点

1. 在审计组件中提取 `AuditPrimaryFilterFields`、`AuditAdvancedFilterFields` 和共用的选择控件，保留 `AuditLogFilterBar` 的日期、工具栏、计数、搜索和重置职责。字段组增加可选 `disabled`，并传递到 `Combobox`、`LogsFilterInput` 和 `AuditRouteSelect`。
2. `AuditExportPanel` 用可编辑的 `AuditFilters` 草稿替换只读摘要区域，提交时经 `auditExportSnapshot` 重新生成 `AuditExportFilters`。初始快照只用于初始化，不作为提交时不可变的其余条件来源。
3. `AuditLogViewer` 向导出入口补充 `accessOnly/currentTokenRef` 上下文；导出面板据此渲染令牌范围并验证当前令牌可用性。普通管理视图仍使用原有令牌标识输入。
4. `auditFilterSummary` 和导出历史组件保持现有合同。优先复用全部已有英文翻译键；只有确实缺少的新文案才补七种前端语言，不修改受保护的上游认证/HTTP 文件。

## 错误处理

- 时间不完整、倒置或超限，以及当前/历史令牌缺少必要指纹时，禁用“开始导出”并保留现有就地说明。
- 路由选项加载失败只在路由下拉内显示重试，不阻塞其他筛选；导出能力加载失败继续使用面板内重试。
- 创建失败继续显示服务端可读消息；403 继续停止轮询、清理对应缓存并刷新权限，不放宽 self、Root 或风险范围。
- 不新增后端错误字符串；现有 `audit_export.invalid` 等错误合同不变。

## Main Chain Impact / Shared Resource Audit

不修改 AI relay、计费、日志写入、中间件或后台导出执行器，中继 goroutine 新增同步工作为零。30k/100k RPM 下，每个中继请求新增 SQL、Redis、锁和 goroutine 均为零。

浏览器只新增对既有筛选组件的组合；路由选项复用现有审计读池且仅在下拉打开时查询。创建任务仍使用既有 `logexport:*` 任务、配额、冷却和审计导出连接池，不增加每行查询、共享缓存或工作池，也不改变导出资源成本。

## 测试与验收

先补充会失败的前端行为测试，再实现：

1. 管理导出：修改结果、分类、IP、身份、来源、路由、请求 ID、用户名和令牌条件后提交，断言 POST 使用修改后的精确值，包含 `success:false`，不含分页；列表查询不随弹窗编辑重新请求。
2. 清空或选择“全部”后字段被省略；文本 trim；`route/route_missing` 互斥；已有初始条件能正确回显。
3. self 只提交公开白名单；令牌访问历史在当前/历史/全部之间切换时正确映射指纹条件并固定分类；缺少当前令牌时不错误提交受限范围。
4. 无安全导出权限时风险值保留且不能静默删除；权限齐全时可修改风险条件。创建中控件禁用，403、能力失败和路由失败行为不回归。
5. 运行 `bun run test src/features/usage-logs/audit src/features/usage-logs/export`、`bun run typecheck`、涉及文件 lint/format 检查和 `bun run build`；后端运行既有审计导出/筛选合同测试，最后按项目要求执行根模块 `go test ./...`。
6. 在桌面和手机尺寸实际打开弹窗，验证控件回显、编辑、下拉、滚动、创建及历史摘要；通过本地模拟接口核对最终请求，不调用真实付费上游。

本次没有 SQL、Schema、迁移或数据库行为修改，不新增真实 MySQL/PostgreSQL/ClickHouse 矩阵验收；若实施中范围发生变化，必须补回相应数据库验证。

## 实施与验证记录（2026-12-09）

实现已按上述方案落地：

- 新增 `audit-filter-fields.tsx` 共用主要/高级筛选字段；列表工具栏保留原布局、计数和搜索合同，路由选择器支持创建中禁用。
- 导出面板使用独立可编辑草稿，提交时重新执行白名单、文本 trim 和 boolean 转换；新增 `initialTokenScope`，即使当前令牌指纹尚未加载也不会把“当前令牌”误显示为“全部令牌”。访问历史提交时固定分类并按当前选择生成指纹条件。
- 风险筛选只在权限和后端能力同时允许时启用；无权限时保留原值并禁用。未新增 API、后端字符串、语言键、SQL/Redis 结构或配置。

实际验证：

| 验证 | 结果 |
| --- | --- |
| `bun run test src/features/usage-logs/audit src/features/usage-logs/export` | 35 个文件、424 项通过 |
| 前端全量 `bun run test` | 332 个文件、3,845 项通过 |
| `bun run typecheck`、8 个改动文件的 oxlint/oxfmt 检查 | 通过 |
| 全量 `bun run lint` | 0 error；7 个既有 warning，位于本次未修改文件 |
| `bun run build` | 通过 |
| `go test ./controller ./service/auditexport -run 'TestAudit(Export|Activity|Actor)' -count=1` | 两包通过 |
| 生产构建 + 本地模拟接口浏览器验收 | 桌面弹窗宽 1024px；390×844 手机弹窗约 358px，正文可滚动且开始导出按钮可见。实际编辑结果/IP/请求 ID/用户名后，POST 含 `success:false`、`192.0.2.8`、`browser-request`、`alice`，未包含分页；未连接真实上游 |

Go 全量 `go test ./... -count=1` 已执行但未全绿，失败均在本次未修改路径：`model` 的 `TestUserSessionPreviousRefreshHashSchemaUsesNullableVarchar` 在无数据库配置下发生空指针；`service` 的 TestMain 明确要求 `SQL_DSN`；`relay/requestplugin` 的 `hook_runs_out_of_memory` 在全量负载下得到 `timeout` 而非预期 `memory`。其余已输出包包括 `service/auditexport`、`service/auditsecurity` 和 `router` 通过。本次不修改这些无关测试或业务代码。

## 假设

- “需要支持筛选”指截图中的新建导出弹窗可以直接编辑筛选，而不只是继承列表条件。
- 初始值继续继承列表已应用条件；用户未修改时，请求与当前行为完全一致。
- 不增加新的审计筛选字段，不筛选导出历史，不改变无安全导出权限时风险任务的处理原则。
