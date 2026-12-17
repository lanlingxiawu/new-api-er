# 额度数据导出：渠道名称与员工模板导出

状态：已实现，验证记录见文末。

## 1. 目标与范围

1. 管理员导出的额度数据在保留 `渠道 ID` 的同时增加 `渠道名称`，把 `quota_data.channel_id` 解析为当前渠道名称。
2. 员工在现有“导出客户数据”入口中可以改选“额度数据”，选择管理员已启用的额度模板，导出当前仍归属自己的客户数据，并复用现有任务历史、取消、删除和下载。
3. 员工模板复用现有 `employee_export_templates` 表、管理接口、启停、版本、任务快照和撤权机制。模板按 `usage` / `quota` 区分数据源，不能把使用日志列直接套到额度表。
4. 不修改 `quota_data` 的写入、聚合和计费，不开放普通用户自助额度导出，不新增员工导出总开关。

本文初始实现期额度模板只支持 `csv_gz + detail`。2026-12-11 已增加 `summary/both` 和 XLSX 汇总，支持按日、key 名称、渠道名称和模型，见 [额度数据导出汇总](quota-data-export-summary.md)。日志类型、异常排查和单请求诊断仍不适用于额度表。

## 2. Existing Logic and Related-Path Findings

| 位置 | 已核对的当前行为 | 本次接入方式 |
| --- | --- | --- |
| `model/usedata.go` `QuotaData` | 主库 `quota_data` 按用户、模型、小时、分组、令牌、渠道和节点预聚合；度量是 `count/quota/token_used/cache_*`。没有单请求输入/输出 Token、耗时、请求 ID 等字段 | 员工查询增加服务端客户 ID 范围；不为使用日志字段伪造空值 |
| `model/log_export_quota.go` | 固定管理员列；`channel_id` 只写数字；`quota` 按任务启动时的 `QuotaPerUnit` 写成美元；Root 才有 `token_id/node_name`；目前明确拒绝 `EmployeeScope` | 默认管理员列在 `channel_id` 后增加 `channel_name`；员工任务按模板快照选列，并继续禁止 Root 字段和汇总模式 |
| `controller/quota_export.go` | `/api/data/quota/export/jobs` 要求管理员控制台会话；请求只接受固定筛选和文件选项，不接受模板或列清单 | 管理员合同保持不变；员工不通过此管理员路由进入 |
| `model/employee_export.go` | `EmployeeExportTemplate.Definition` 以 TEXT JSON 保存列、格式、模式、选项和允许筛选；旧数据没有数据源字段。员工权限是现有总开关 + 启用账号 + 在职员工 | 在 Definition 中增加可选 `data_source`，缺省按 `usage`；按数据源校验模板和列，不新增表或数据库列 |
| `controller/employee_export.go` | 创建和预估共用严格请求白名单；客户由 `ResolveEmployeeExportCustomers` 实时解析；任务保存模板版本和客户 ID 快照 | 创建请求增加可选 `data_source`；quota 走同一客户解析、任务创建、冷却和并发槽，但不调用日志预估 |
| `model/log_export_scanner.go` | 已有正序时间窗、`(created_at,id)` 游标、批超时、限速、CPU 闸门、取消和员工每秒复核 | quota 继续复用，不复制扫描循环；员工 quota 每批查询必须带客户范围 |
| `model/log_export_management.go` | quota 当前只允许 `quota_admin`，且拒绝员工任务；下载授权 version 4 只绑定管理员 quota，version 2 只匹配 usage | 增加员工 quota 权限分支和独立下载授权版本，禁止 usage/audit/admin 授权串用 |
| `controller/log_export.go` | 员工下载 URL 签发和实际兑换都会调用 `ValidateEmployeeExportJob`，复核总开关、账号、员工、模板和客户归属 | 员工 quota 使用同一复核；模板查询同时校验任务数据源 |
| `model/log_export_scan.go`、`model/channel.go` | 使用日志有任务级渠道名缓存；`GetChannelNamesByIdsWithContext` 可批量读取 `channels.id/name` | quota 按批收集尚未解析的 ID，任务内缓存正负结果，不按行查询，不扫描 logs 表 |
| `web/src/features/usage-logs/export/components/employee-template-manager.tsx` | 当前只有使用日志列、明细/汇总和排查筛选；自定义模板统一启停和版本保存 | 同一管理器增加数据源切换；quota 编辑器复用列选择、文件选项、启停和保存区 |
| `web/src/features/usage-logs/export/components/employee-customer-export.tsx` | 当前固定使用日志，包含日志类型、模板、客户、时间、筛选和预估；历史复用员工任务接口 | 增加使用日志/额度数据切换；quota 隐藏日志类型、汇总和预估，历史显示数据源 |

已核对 `docs/design/quota-data-export.md`、`employee-customer-log-export.md` 和 `usage-log-export-anomaly-and-templates.md`。代码优先级高于旧文档：旧额度文档中“员工导出保持原合同”和“无模板”由本次需求明确调整。

## 3. 渠道名称映射

### 3.1 输出合同

管理员默认列顺序调整为：

```text
..., use_group, channel_id, channel_name, count, quota, ...
```

对应中文表头为 `分组、渠道 ID、渠道名称、请求次数、消耗额度（美元）`。保留 ID 是为了在重名、改名和删除场景下仍能核对原始行；新增名称列而不是用名称覆盖 ID。

员工额度模板的可选列也包含 `channel_id` 和 `channel_name`，但默认不选。只有管理员在额度模板中显式加入并启用后，员工文件才包含渠道信息；现有员工使用日志模板的渠道边界不变。后续汇总功能同样允许模板显式开放 `token_id/token_name`，默认不选；`node_name` 始终不对员工开放，token ID 筛选仍禁止。

### 3.2 解析规则

- 仅当任务列包含 `channel_name` 时解析。
- 每批收集非零且未缓存的渠道 ID，使用带批查询 context 的 `GetChannelNamesByIdsWithContext` 一次读取；任务级 map 缓存名称和未命中结果。只有查询成功后才写入名称或负缓存；查询失败不保留占位，扫描器缩窗重试时必须重新查询。
- `channel_id=0` 的名称为空。渠道不存在或名称为空时名称列留空，ID 列仍保留原值，不把其他渠道的名称猜进来。
- 当前 `Channel` 模型是硬删除；已删除或不存在的渠道名称留空，ID 仍保留。名称查询发生数据库错误时记录错误并让任务失败，不能把“查询失败”静默伪装成“没有名称”。
- 渠道改名只影响新读取到的名称；任务缓存避免同一任务内反复查询，因此同一任务通常使用第一次解析到的名称。

## 4. 模板与数据模型

### 4.1 复用方式

`EmployeeExportTemplate` 增加不落库的响应字段：

```go
DataSource string `json:"data_source" gorm:"-"`
```

它随现有 `Definition` JSON 一起序列化，不新增数据库列。读取时空值归一为 `usage`，所以已有自定义模板、内置客户对账单、已有任务和旧前端仍按使用日志处理。模板名称仍在整个员工模板集合内唯一，避免旧客户端无法区分数据源时出现重名歧义。

模板查询、详情、保存和员工使用均校验数据源：

- `usage` 沿用现有 `logExportColumnMap`、格式、模式和筛选校验。
- `quota` 只接受 quota 列注册表中的非 Root 列，固定 `format=csv_gz`、`mode=detail`、`summary_dims=[]`。
- 用 usage 模板 ID 创建 quota 任务，或反向混用，都拒绝；不能仅靠前端的模板下拉隔离。
- 管理员修改模板仍递增版本；创建任务时继续快照列、名称、版本、文件选项和客户集合。之后编辑只影响新任务。
- 停用或删除自定义模板后，新任务、运行中任务和旧下载链接按现有规则失效。

不新增 quota 内置模板。管理员需要新建并启用至少一个 quota 自定义模板后，员工才能提交额度导出；现有内置“客户对账单”只属于 usage。

### 4.2 员工 quota 列目录

可选：`id`、`user_id`、`username`、`model_name`、`hour`、`created_at`、`use_group`、`channel_id`、`channel_name`、`count`、`quota`、`token_used`、`cache_read_tokens`、`cache_creation_tokens`。

新建额度模板的默认列：

```text
username, user_id, hour, model_name, use_group, count, quota,
token_used, cache_read_tokens, cache_creation_tokens
```

`quota` 在额度文件中仍表示按任务启动时站点设置换算的美元，表头保持 `消耗额度（美元）`，不与使用日志模板里的原始整数额度混用。

允许筛选只有 `model_name`、`use_group`、`channel_id`。客户范围由客户选择器决定，员工请求不能额外传 `user_id/username/token_id/node_name` 来改写范围。

### 4.3 数据库与索引

没有表结构迁移。员工任务查询形状为：

```text
created_at >= windowStart AND created_at <= windowEnd
AND user_id IN (服务端复核后的 CustomerIDs)
AND (created_at > cursorAt OR (created_at = cursorAt AND id > cursorId))
AND 模板允许的等值筛选
ORDER BY created_at, id
LIMIT batchSize
```

不开启事务，不使用行锁。实施时在真实 MySQL、PostgreSQL 上检查 `user_id IN + created_at + keyset` 的 `EXPLAIN`；已有 `user_id` 和 `created_at` 索引先复用，不预先新增索引。

## 5. API 合同

### 5.1 管理员模板接口

沿用 `/api/admin/employee-export` 的 `AdminAuth + AdminMenuEmployeesView`：

| 接口 | 增量 |
| --- | --- |
| `GET /columns?data_source=usage|quota` | 缺省 usage；quota 返回上述列目录、默认列和列数上限 |
| `GET /templates?data_source=...&keyword=&cursor=&limit=` | 缺省 usage，只返回对应数据源的自定义模板和内置模板 |
| `GET /templates/:id?data_source=...` | 返回对应数据源详情，跨源按不可用处理 |
| `POST /templates` | 请求增加可选 `data_source`，缺省 usage |
| `PUT /templates/:id` | 完整更新并校验原模板与请求数据源一致，保留版本冲突语义 |
| `DELETE /templates/:id?data_source=...` | 删除前校验数据源；审计增加数据源 |

### 5.2 员工接口

沿用 `/api/user/employee/export`、`UserAuth` 和 `EmployeeExportGuard`，不新增路由：

| 接口 | 增量 |
| --- | --- |
| `GET /capabilities?data_source=usage|quota` | 缺省 usage；按源返回 `enabled/templates/columns/max_range_sec/max_customers`。quota 不返回不适用的异常词表和日志专用配置 |
| `GET /options?data_source=quota` | 只允许模板开放的筛选；`model_name` 按客户可用分组从 `abilities` 元数据分页搜索，`use_group` 从分组配置读取，`channel_id` 不提供候选。客户、时间和模板校验沿用现有员工规则，不读取 `quota_data` 历史行 |
| `POST /jobs` | 顶层增加可选 `data_source`，缺省 usage；quota 请求仍只接受 `template_id/timezone/customer_ids/all_customers/start_timestamp/end_timestamp/filters`，`type` 不接受 |
| `POST /estimate` | 仅 usage；quota 前端不发起预估，服务端收到 quota 预估返回参数错误 |
| `GET /jobs`、`GET /jobs/:job_id` | 同一员工历史可返回自己的 usage 和 quota 任务，响应已有 `data_source` 用于区分 |
| `DELETE /jobs/:job_id` | 员工只能取消/删除自己的员工任务 |
| `GET /jobs/:job_id/download-url` | 员工 quota 签发绑定 `data_source=quota + scope=employee` 的新授权版本；实际兑换再次复核 |

quota 创建体示例：

```json
{
  "data_source": "quota",
  "template_id": "123",
  "timezone": "Asia/Shanghai",
  "customer_ids": [42],
  "all_customers": false,
  "start_timestamp": 1765209600,
  "end_timestamp": 1765295999,
  "filters": {"model_name": "gpt-5", "use_group": "vip", "channel_id": 7}
}
```

员工任务固定 `DataSource=quota`、`CreatorRole=普通用户`、`Mode=detail`、`Format=csv_gz`，`EmployeeScope.CustomerIDs` 只来自服务端归属查询。`QuotaFilters` 只保存模板允许的等值条件，起止时间仍写入现有 `Filters` 供进度和文件名使用。

管理员 `quota_admin` 可管理全部 quota 任务；员工 scope 只能操作自己的员工 quota 任务。version 2/3 授权不能下载 quota，version 4 仍只用于管理员，员工 quota 使用新的独立版本且必须匹配非空的 `EmployeeScope`。

## 6. 数据流与完整生命周期

管理员选择额度数据源并保存启用模板 → 员工 capabilities 读取到模板 → 员工选择额度数据、模板、客户和时间 → 服务端复核总开关、在职状态、模板数据源/启停、列、筛选和客户归属 → 写入带模板及客户快照的 Redis pending 任务 → 既有 worker 获取并发槽并执行 quota reader → 按时间窗和客户范围分批读取 → 按需批量解析渠道名 → CSV.GZ 分片 → ready → 员工在历史中申请下载 URL → 签发和兑换均复核当前权限 → TTL 清理任务和文件。

筛选候选不属于上述历史读取链路：员工打开模型或分组筛选时，服务端仍复核模板和客户归属，但只读取 `users.group`、可用分组配置及 `abilities` 元数据；模型按名称键集分页，分组按配置筛选。渠道 ID 由员工直接输入。候选接口不查询 `quota_data`，也不以历史行是否存在决定某个已配置条件是否可选。

运行中按既有员工复核间隔检查总开关、账号、员工状态、模板和客户归属。撤权后任务以 `access_changed` 失败并删除未完成文件；已完成文件不能继续签发或兑换下载。空结果仍生成只有表头的文件。当前小时尚未从 `CacheQuotaData` 落库的行仍不出现在文件中。

## 7. 界面与国际化

- 管理员导出中心的“员工导出模板”在使用日志和额度数据页都可打开，并以当前页作为初始数据源。管理器内可切换数据源；列表、搜索、新增、编辑、删除和启停复用现有结构与样式。
- quota 编辑器不显示输出模式、汇总维度、日志排查筛选和 XLSX 选项；列选择器、时区、表头、BOM、保存中状态和版本冲突处理复用现有组件。
- 员工导出抽屉增加“使用日志 / 额度数据”切换。quota 表单保留模板、客户、时间、模板开放的筛选和只读列预览；隐藏日志类型、排查筛选和预估。
- 员工的 `channel_id` 使用纯数字输入框，不调用候选接口、不显示渠道名称；合法值按 JSON number 提交，空值省略，非负安全整数以外的输入禁止提交。管理员额度表单使用现有 `ExportFilterSelect(field=channel, showId)`，可按渠道名称或 ID 搜索，保留已删除渠道 ID 和 `channel_id=0`。
- 没有启用的 quota 模板时显示“管理员尚未配置额度导出模板”，禁止提交，不伪造默认文件。创建失败保留当前表单并沿用 `handleServerError`。
- 员工历史以数据源徽章区分使用日志和额度数据，下载、取消、删除和失败提示沿用现有交互。
- 新增前端文案同步 en、zh、zh-TW、fr、ru、ja、vi；后端用户可见错误同步现有 en、zh-CN、zh-TW。

## 8. 错误处理

- 未知数据源、跨源模板、未知/重复/Root 列、非 detail/csv_gz、未开放筛选、非法客户或时间范围：使用现有员工参数或 403 错误，不返回底层 Go/SQL 错误。
- 总开关或员工权限关闭：capabilities 返回不可用，其余员工接口返回 403；运行中和下载复核同时失效。
- 无客户、客户过多、模板重名和版本冲突：沿用现有专用 i18n 错误。
- `QuotaPerUnit=0`、批查询超时、磁盘不足、取消和分片超限：沿用现有 quota/export 失败路径。
- 渠道不存在只留空名称；渠道名称数据库查询失败记录服务端错误并失败任务，不交付缺少名称却显示成功的文件。

## 9. Main Chain Impact

不修改 `relay/`，不新增中继中间件、计费 hook 或同步调用。relay goroutine 上新增的 DB、Redis、锁和 goroutine 数量均为 0；100k RPM 下每条 AI 请求的增量成本仍为 0。

### Shared Resource Audit

| 资源 | relay 是否访问 | 隔离与预算 |
| --- | --- | --- |
| `quota_data` | 异步日志管线写入，不在 relay goroutine | 导出只读、无行锁、短批查询；员工增加客户谓词，不读内存缓存 |
| `channels` | relay 读取渠道配置和缓存 | 只在导出 worker 中按新渠道 ID 批量读 `id/name`，不写表、不改渠道缓存 |
| `employee_export_templates` | 否 | 复用独立小表；只改 Definition JSON，无新表/列/索引 |
| `users/employee_profiles` | users 被 relay 读取 | 仅员工 API 和现有节流复核做有界只读查询，不加锁、不改 relay 缓存 |
| Redis `logexport:*` | 否 | 复用任务、槽位、冷却和下载命名空间；新增授权版本不改变 key 结构 |
| DB/Redis 连接池 | 是 | 复用现有导出并发和超时，不新建连接池 |
| worker/goroutine/文件 | 导出子系统使用 | 不为客户或渠道启动额外 goroutine，逐批写文件，不全量载入内存 |

### Concurrency Analysis

每个 quota 批次执行一次有界主库查询；只有本批出现尚未缓存的非零渠道 ID 且选择了名称列时，增加一次 `channels` 批量查询。员工权限复核沿用现有约每秒一次、每次最多 3–4 条有界查询。候选值接口只在员工操作时执行：一次有界客户分组查询，模型再按 `abilities.model` 键集分页，分组直接读配置副本；不扫描 `quota_data`。上述成本不随 relay RPM 增长，仍受全局导出并发、行速率、CPU 闸门和任务超时约束。

## 10. 测试与验收

先写回归测试，再实现：

1. **渠道名称**：默认管理员列表顺序和中文表头；正常、改名、已删除、不存在、0 和重复 ID；跨批缓存；保留 ID；名称查询错误不交付成功文件；CSV 公式防护仍由 writer 生效。
2. **模板兼容**：旧 Definition 缺省 usage；usage 内置和自定义模板列不变；quota 默认列、可选渠道列、跨源查找、未知列、Root 列、重复列、非法格式/模式/筛选均拒绝；启停、删除、重名和版本冲突保持原语义。
3. **员工数据范围**：两个名下客户和外部客户构造 quota 行，实际下载只含选中客户；`all_customers`、客户转移、空客户、客户上限、模板筛选及 `channel_id=0` 边界；员工不能提交用户/Root 范围字段。候选测试不创建 quota 行，仅配置 abilities/分组，验证已配置条件仍可选且其他分组模型不泄露。
4. **任务与下载**：模板快照、美元换算快照、空文件、键集不重不漏；停用模板/员工/账号和关闭总开关后运行中停止；签发、兑换和 Range 续传均复核；usage/audit/admin grant 与员工 quota grant 不可串用。
5. **数据库**：在真实 MySQL、PostgreSQL 上执行员工 quota 端到端和查询计划检查，按测试行清理；SQLite 只作补充。本次无 DDL，不需要旧库迁移或二次启动 DDL 验证。
6. **前端**：模板管理器双数据源、quota 编辑器字段和实际保存请求；员工切换、无模板、筛选、无预估、创建、历史徽章、下载及撤权错误；现有 usage 表单回归不变。
7. **验收链路**：管理员新建并启用额度模板 → 员工选择名下客户并导出 → 下载 CSV.GZ → 核对客户隔离、模板列、渠道 ID/名称和美元额度 → 停用模板后旧链接失效；管理员原额度导出和员工使用日志导出各回归一次。

实施后更新本文及 `quota-data-export.md`、`employee-customer-log-export.md` 的实际合同和验证记录。

## 11. 本次采用的需求解释

- “共用使用日志的导出模板”解释为复用同一套员工模板存储、管理接口、编辑器、启停和任务快照；由于两张表的字段语义不同，模板记录用 `data_source` 区分，不把 usage 列机械映射到 quota。
- 渠道映射采用“保留渠道 ID + 新增渠道名称”，避免重名或删除后无法核对。
- 员工渠道信息由管理员在 quota 模板中显式选择，默认不包含；节点不开放。令牌 ID/名称在后续汇总功能中改为同样由模板显式开放，默认不包含，且不允许员工按 token ID 筛选。
- 员工权限复用现有员工导出总开关，不增加独立开关；员工只能导出名下客户，不包含员工自己的额度数据。

## 12. 实现记录

2026-12-09 按本文实现，未部署。

- `model/log_export_quota.go`：管理员默认列新增 `channel_name`；reader 以任务级 map 和 `GetChannelNamesByIdsWithContext` 批量解析；员工任务以 `EmployeeScope.CustomerIDs` 下推 `user_id IN`，并在开始、批次边界和结束时复核权限。审计修复后，名称与负缓存只在查询成功后写入，超时重试不会复用失败占位。
- `model/employee_export.go`：模板 Definition 增加 `data_source`，旧数据缺省 usage；quota 使用独立列目录、默认列和筛选白名单，固定 CSV.GZ/detail。模板更新不能改变数据源。
- `controller/employee_export.go`：管理模板、列目录、capabilities 和创建请求支持数据源；quota 不发送日志类型、不支持预估。现有路由和员工总开关不变。
- `model/log_export_options.go`、`controller/log_export_options.go`：quota 候选不读取历史表。先按授权客户的 `users.group` 计算可用分组，`model_name` 从 `abilities` 按名称键集分页搜索，`use_group` 从分组配置筛选；员工 `channel_id` 候选请求拒绝，前端使用纯 ID 输入。
- `model/log_export_management.go`：员工 quota 下载授权使用 version 5，绑定 `data_source=quota + scope=employee + EmployeeScope`；version 2/3/4 的原有语义不变。员工撤权在任务错误中归为 `access_changed`。
- 前端复用 `EmployeeTemplateManager`、`EmployeeCustomerExport`、`ExportFilterSelect` 和员工历史列表。usage 的 capabilities 查询键及默认请求保持原样；quota 使用独立查询键和 `data_source=quota`。
- 没有新增数据库表、列、索引、配置项或 relay 代码。`Channel` 当前为硬删除模型，因此名称解析不到时留空，不声称可从日志恢复已删除名称。

验证记录：

- 测试先行：渠道列回归在原实现上失败；模板数据源和员工 quota 用例在实现前因缺少字段/函数而编译失败；前端额度模板和员工创建用例在原组件上失败。实现后均通过。
- SQLite 补充执行 `TestEmployeeQuotaExportCreateDownloadAndRevoke`，实际创建后台任务、签发 version 5 下载地址、解压 CSV，核对客户隔离、渠道名称和 1 美元换算；模板停用后新下载和已签发链接均返回 403。
- 隔离 MySQL **8.0.46**、PostgreSQL **18.7**、Redis **7.4.11** 分别运行 `TestEmployeeQuota*`、`TestQuotaExport*`、`TestEmployeeExport*`，模型和控制器均通过。测试使用独立数据库和 Redis DB 15，按行清理，容器已删除。
- 两种主库的员工执行计划均使用 `idx_qdt_created_at`：MySQL 为 `range`，PostgreSQL 为 `Index Scan`；未新增索引。`go build ./...` 和 `go vet ./...` 通过。
- 首次无数据库环境的全量测试保留了既有缺 DB 失败和高负载插件初始化超时，未记为通过。最终以 MySQL 主库、PostgreSQL 日志库、Redis 执行 `go test -p=1 ./...`，全部包通过；`-p=1` 用于避免多个测试包在同一隔离库上并发 AutoMigrate。测试容器已清理。
- 前端相关测试覆盖模板保存、员工 quota 创建、无日志类型/预估、候选数据源、历史标识、原 usage 表单及管理员 quota 表单。全量 Vitest **332 个文件、3,848 项测试通过**；`bun run typecheck`、改动文件 oxlint/oxfmt、全量 lint 和生产构建通过；全量 lint 保留 7 条本次范围外的既有 warning。
- i18n 通过 `add-missing-keys.mjs` 和 `bun run i18n:sync` 写入七种前端语言，临时脚本已删除。通用扫描仅报告 `lib/zod-error-messages.ts` 的既有省略号字面量，不属于本次新增文案。
- 2026-12-09 审计修复采用测试先行：员工渠道数字输入/清空、管理员名称/ID/0 筛选、渠道名称查询失败重试和 0 候选在原实现上均复现失败；修复后通过。员工渠道输入不再请求 `field=channel_id` 候选。
- 修复后在隔离 MySQL **8.0.46**、PostgreSQL **18.7**、Redis **7.4.11** 上运行 `TestQuotaExport*`、`TestEmployeeQuota*`、`TestEmployeeExport*` 和 `TestExportChannelOptions`，model/controller 均通过；model/controller 完整包回归也通过。controller 首次与前端全量测试并行时达到 Go 默认 10 分钟超时，单独以 `-timeout 20m` 重跑在 319.812 秒通过；无数据库环境的整包命令仍保留既有缺库 panic，不计为通过。测试容器已清理。
- 修复后导出相关前端 **12 个文件、77 项测试**通过；全量 Vitest **332 个文件、3,853 项测试**通过。`bun run typecheck`、改动文件及全量 lint、改动文件格式检查、生产构建、`go build ./...` 和 `go vet ./...` 通过；全量 lint 仍只有上述范围外的 7 条既有 warning。
- 候选元数据改造新增 `TestEmployeeQuotaExportOptionsUseMetadataWithinCustomerScope`：不创建任何 `quota_data` 行，只配置 abilities 和分组，旧实现返回空候选并失败，新实现返回客户可用模型/分组且排除其他分组模型。MySQL 主库 + PostgreSQL 日志库的相关导出测试、PostgreSQL 主库候选测试、前端 77 项导出测试、`go build ./...` 和 `go vet ./...` 均通过。
