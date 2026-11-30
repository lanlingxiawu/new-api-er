# 管理员导出按配置选择分组

状态：已实现，2026-11-30，待部署。

## 目标与范围

在管理员「新建导出」中，所有当前可选分组都能按名称搜索。即使所选用户或时间范围里没有匹配日志，管理员仍可选中该组查看预估。对于已改名或删除的历史分组，允许手动输入当时的准确名称。

## Existing Logic and Related-Path Findings

- 管理员日志列表已有对应交互。见 `web/src/features/usage-logs/components/common-logs-filter-bar.tsx` 的 `groupOptions` 和 `groupFilter`。列表用 `getGroups()` 读取配置、排除自动路由选项 `auto`，并允许输入自定义值。
- `router/api-router.go` 的 `groupAdminRoute` 对 `GET /api/group/` 使用 `AdminAuth()`。`controller.GetGroups` 的控制台请求读取 `ratio_setting.GetGroupRatioCopy()` 的键，成功响应的 `data` 为分组名称数组。
- 修复前，`NewExportSheet` 传入分组字段与时间范围。`GetLogExportFilterOptions` 将其交给 `model.LogExportFilterOptions`，每次从日志读取 500 行，再去重、匹配关键字并生成日志游标。有下一页时当前页仍可为空，前端合并多页后也可能没有新增名称。
- 预估和创建任务已经分别提交 `filter.group`。实际查询在 `model/log_export_scan.go` 按日志记录的分组精确比较。员工候选另受模板、客户归属和类型约束。
- `new-export-sheet.test.tsx` 模拟了整个候选控件，无法发现本次问题。`export-channel-filter.test.tsx` 展示了通过真实表单验证候选、预估与提交的测试方式。

## 数据流与接口

管理员三个名称字段共用 `GET /api/log/export/options` 和既有管理员导出权限。分组在接口内直接读取与 `GetGroups` 相同的配置快照，排除空名称及 `auto`，排序后一次返回。页面在本地搜索，更改时间和用户名不会重查分组。

管理员展开模型或令牌下拉时，`LogExportNameOptions` 从主库读取不同的 `abilities.model` 或 `tokens.name`。查询按名称排序，每页 50 项，多取一项判断是否有下一页。游标是上一页末项名称，搜索使用不区分大小写的字面子串。令牌排除软删除记录，选定用户后按其用户名解析归属，切换或清除用户同时清除令牌。API 仅返回名称和下一页游标。三个字段支持手输历史名称。管理员按数字 ID 查用户时，页面直接展示服务端匹配结果。

选择或手动输入分组后，沿用表单的 `group` 状态、预估防抖、清空、预填和提交逻辑。`GET /api/log/export/estimate` 和 `POST /api/log/export/jobs` 继续使用现有管理员导出权限和分组名参数。员工表单继续调用有客户范围限制的候选接口。

## 异常与存储

候选请求失败时显示错误和重试入口。表单阻止提交负数、非安全整数及倒置的输出 token 范围。预估分别展示零匹配、暂不可用和截断计数。异常及重试条件仍在导出时逐行判断。

主库查询复用连接池并继承 3 秒超时。令牌和渠道能力表也供 relay 使用，本次只在管理接口读取，不持有行锁，不向 relay 添加查询或修改缓存。无迁移、配置项或后台任务。EXPLAIN 在小型验收库上显示，未指定用户时 PostgreSQL 可以选择顺序扫描后排序，MySQL 可以使用索引后临时排序。子串搜索的扫描量可能大于返回条数；本轮未测生产规模时延。

## 验收

通过真实表单组件验证无历史日志的已配置分组可搜可选、输入与切换日期不会请求日志分组选项、历史名称可手输、清空可移除筛选、配置读取失败后可重试，以及预估和任务均收到相同的准确组名。复用员工导出测试检查原范围约束。

## 修复前的同表单筛选审查

| 项目 | 代码核查结果及修正方向 |
|---|---|
| 模型 | 与分组共用每批 500 条日志的抽样逻辑，表单也无法直接提交候选之外的值。建议用已配置的渠道模型作为候选并允许历史名称。现有 `EnabledListModels` 路由另有 `ChannelRead` 权限，接入时需核对管理员导出授权。 |
| 令牌 | 使用相同抽样逻辑，候选请求没有传所选用户名。其他用户的令牌名也可能出现，选择后按用户名和令牌名同时导出可能为零行。建议保留手输，已选用户时从该用户的令牌名称中搜索；`controller.SearchTokens` 只查当前登录者，不能用它代查目标用户。 |
| 用户 | 后端从用户表按用户名、显示名或数字 ID 搜索，前端还按用户名和显示标签过滤一次。标签和返回值均不含 ID，按数字搜到的用户可能被隐藏。建议采用服务端匹配结果。 |
| 渠道 | 后端直接从渠道表按名称或 ID 检索，每页最多 50 个，支持已删除渠道的数字 ID。前端采用服务端结果。 |
| 时间和类型 | 时间戳与类型传入预估和创建任务，统一用于日志查询。类型来自固定列表。 |
| 计费、额度、输出 token、耗时 | 有效的整数和布尔条件参与预估和实际过滤，显式 0 与 false 得以保留。另有输入校验缺口：表单直接接受 Number，预估的 queryInt 忽略小数，创建任务的整数 DTO 则无法解析；输出上下限倒置也要到创建任务才报错。应在表单拦截并提示。 |
| 异常和最低重试次数 | 在导出 worker 逐行判定。预估只计算 SQL 条件并设置 upper_bound。若 capped 同时为真，该截断计数不足以作为最终上限：明细提示优先显示“最多”，汇总优先显示“约”。应优先提示计数已截断。 |
| 全部筛选共用的预估反馈 | 后端用 available 区分零匹配和估算不可用。表单只在 estRows 大于零时显示，零匹配和估算失败均留白，应分别显示。 |

核查入口为 `controller/log_export_options.go`、`model/log_export_options.go`、`controller/log_export.go`、`model/log_export_scan.go` 和 `new-export-sheet.tsx`。个人导出使用自己的模型、令牌和分组 API，并允许历史名称。员工导出在授权客户范围内对模型、令牌和分组抽样，同样可能漏候选；如调整，应保留模板和客户归属限制。

员工候选继续使用带模板、时间和客户范围的原接口；允许直接输入已知名称，导出仍验证模板与客户归属。个人导出沿用原实现。

验收使用 MySQL 5.7.44、PostgreSQL 18.7 的独立临时数据库和 SQLite 内存库。执行 `TestAdminExportCatalogOptions` 验证无日志候选、令牌归属和第 50/51 个名称的分页边界；两种服务端数据库另执行 `TestExportChannelOptions` 和 `TestExportUserOptionsSearchIdentity`。前端执行 `bun run test src/features/usage-logs/export src/features/usage-logs/components/__tests__/group-filter.test.tsx`、`bun run typecheck` 和 `bun run lint`。
