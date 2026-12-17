# 额度数据导出汇总

状态：已实现，未提交、未部署。验证记录见文末。

## 1. 目标与范围

为现有额度数据导出增加与使用日志一致的汇总能力：

- 输出模式支持 `detail`（明细）、`summary`（汇总）、`both`（明细 + 汇总），缺省仍为 `detail`。
- 汇总维度支持多选：`date`（按日）、`token_name`（key 名称）、`channel_name`（渠道名称）、`model_name`（模型），至少选择一项。
- 管理员在额度数据新建导出窗口直接选择模式和维度；员工继续由已启用的额度模板决定模式和维度，不能在创建任务时临时覆盖。
- 纯汇总生成 XLSX；明细 + 汇总在一次扫描中生成明细 CSV.GZ 和汇总 XLSX，多分片下载沿用现有 ZIP。
- 汇总指标使用 `quota_data` 已实际保存的请求次数、消耗 Token、缓存读取 Token、缓存创建 Token 和美元额度。该表没有输入/输出 Token 拆分，不提供这两个指标。
- 普通用户自助入口不开放额度导出；使用日志、审计日志、计费和中继行为不变。

### 本期采用的需求解释

1. “参考使用日志”包括三种输出模式、维度多选、任务时区切日、分组上限、XLSX 汇总分片及现有下载生命周期，不把使用日志的输入/输出 Token 指标机械套到额度表。
2. 功能同时覆盖管理员和现有员工额度模板。员工是否能汇总、使用哪些维度仍由管理员模板控制；旧额度明细模板无需修改。
3. key 和渠道以稳定 ID 作为分组键，同时输出名称和 ID。不同 ID 即使重名也保持不同组，已删除或缺失名称不会把多个对象合并成同一个空名称组。
4. 名称是导出任务执行时成功解析到的名称，不是历史名称快照；同一任务使用任务级缓存，避免同一对象反复查询。

## 2. Existing Logic and Related-Path Findings

以下均已沿当前代码核对，而不是仅按文档推断。

| 位置 | 已核对的当前行为 | 本次接入方式 |
| --- | --- | --- |
| `model/usedata.go:13` | `quota_data` 是小时预聚合行，聚合键包含用户、模型、小时、分组、令牌 ID、渠道 ID、节点；指标为 `count/quota/token_used/cache_*`。没有 `token_name`、输入 Token、输出 Token | 对已有小时行再次按所选维度流式求和；key 名称由 `token_id` 批量解析，不伪造 Token 拆分 |
| `model/log_export_quota.go:168` | quota reader 以 `(created_at,id)` 正序键集分批读取，复用扫描器的超时缩窗、限速、CPU 闸门、取消和权限复核；当前只返回渲染后的明细行 | 批次同时保留结构化 quota 行供累加器使用；明细渲染和汇总累加共用一次读取 |
| `model/log_export_quota.go:139` | 渠道名称按批收集新 ID，使用 `GetChannelNamesByIdsWithContext` 和任务缓存；只有查询成功才写正负缓存 | 汇总选择 `channel_name` 时也启用同一解析；key 名称采用同样的成功后缓存规则 |
| `model/usedata_flow.go:94` | 流向统计已按 `token_id IN (...)` 批量读取 `tokens.id/name`，不读取 key 密文；软删除令牌默认不解析 | 新增导出专用批量解析，只选 `id/name`；使用 `Unscoped` 保留仍可查到的软删除名称，物理删除或未命中时名称留空、ID 保留 |
| `model/log_export_summary.go:17` | 使用日志只做按天粒度；Go map 流式累加，不用 SQL GROUP BY；组合数受 `summary_max_groups` 限制；指标累加使用 int64 和溢出检查 | quota 使用独立累加器和指标集合，复用分组上限、时区、排序和溢出约束；不在数据库执行长 GROUP BY |
| `model/log_export_workbook.go:41`、`docs/design/usage-log-summary-workbook.md` | 使用日志纯汇总生成 XLSX；每个所选维度有独立页，最后有组合明细页；both 的汇总分片为 XLSX，下载按分片格式识别 | quota 工作簿沿用同样的页结构和分片合同，替换为额度表实际指标；key/渠道相关页同时展示名称和 ID |
| `model/log_export_job.go:220` | 只有 usage 纯汇总会把任务格式改为 XLSX；`LogExportJob` 已有 `Mode/SummaryDims`，Redis 任务无需新字段 | `outputFormat` 扩展到 quota 纯汇总；旧任务空 mode 仍按 detail |
| `model/log_export_quota.go:281`、`model/log_export_management.go:169` | 执行和 `Permissions` 当前都明确拒绝 `NeedsSummary()` 的 quota 任务 | 改为接受经过校验的 detail/summary/both；权限、员工客户范围、Root 字段和下载授权继续复核 |
| `controller/quota_export.go:35` | 管理员创建请求只允许 `filters/options`，固定 CSV.GZ/detail；筛选和选项使用严格白名单 | 顶层增加可选 `mode/summary_dims`，格式由模式派生，旧请求不变 |
| `model/employee_export.go:212` | 员工模板 Definition 已持久化 `mode/summary_dims`，但 quota 当前只允许 CSV.GZ/detail 且维度为空 | 放开 quota 的三种模式和四个维度；版本、快照、启停、撤权和旧模板兼容逻辑不变 |
| `controller/employee_export.go:362` | 员工创建请求不含模式或维度，任务直接复制模板快照 | 保持该合同；不能通过请求体绕过模板 |
| `web/.../new-export-sheet.tsx:887` | 使用日志以 RadioGroup 选择三种模式，以按钮多选维度；both 提交维度并保留明细列 | 额度管理员窗口复用相同控件、样式和校验文案 |
| `web/.../employee-template-manager.tsx` | 同一编辑器管理 usage/quota；quota 当前隐藏输出模式和汇总维度 | quota 编辑器开放模式和四个维度；员工表单只读预览模板模式、维度和格式 |
| `web/.../export-task-list.tsx:672` | 任务列表已识别 `kind=summary`、XLSX、整段汇总和 ZIP 下载 | 不新增下载 UI；额度任务直接复用 |

相关旧文档中“quota 固定 CSV.GZ/detail、拒绝汇总”的描述由本功能明确更新；代码仍优先于旧文档。

## 3. 汇总合同

### 3.1 维度与名称

固定顺序为：

```text
date, token_name, channel_name, model_name
```

- `date`：将小时行的 `created_at` 放入任务 `options.timezone`，格式为 `YYYY-MM-DD`；跨时区和夏令时按该时区实际日期边界处理。
- `token_name`：分组键使用 `token_id`，批量读取 `tokens.id/name`。输出 key 名称和 key ID；`token_id=0`、物理删除或未命中时名称为空。
- `channel_name`：分组键使用 `channel_id`，复用渠道名称查询。输出渠道名称和渠道 ID；`channel_id=0` 或缺失时名称为空。
- `model_name`：直接使用小时行的 `model_name`。
- 不同 ID 的重名对象不合并。名称查询失败使任务失败并清理未完成文件，不把查询失败伪装成空名称；失败不写负缓存，扫描器缩窗重试可重新查询。
- 不按名称过滤历史数据，也不从 `quota_data` 采样候选。本功能只改变汇总输出，不改变刚完成的元数据候选链路。

### 3.2 指标与数值

每个维度页和组合明细页使用以下固定指标：

| 指标 | 计算 |
| --- | --- |
| 请求次数 | `sum(count)`，不是扫描到的行数 |
| 消耗额度（美元） | 先以 int64 累加原始 `quota`，再按任务启动时的 `QuotaPerUnit` 换算为美元；不对每个小时行分别四舍五入后求和 |
| 消耗 Token | `sum(token_used)` |
| 缓存读取 Token | `sum(cache_read_tokens)` |
| 缓存创建 Token | `sum(cache_creation_tokens)` |

所有累加都检查 int64 溢出。`QuotaPerUnit=0` 仍在读取前失败。汇总只读历史值，不重算价格、不修改钱包或日志。

员工模板未选择 `quota` 列时，沿用使用日志员工汇总的可见性规则，工作簿省略美元额度列；其他固定指标保留。模板 `columns` 仍按现有规则必填并用于明细及额度可见性，避免本期引入另一套指标配置。

### 3.3 工作簿与空结果

- 页签使用“按日汇总 / 按Key ID汇总 / 按渠道汇总 / 按模型汇总”，最后为“明细”。同时选择日期和模型时增加“按日模型汇总”页。
- key/渠道页及组合明细同时包含名称和 ID，保证重名、改名和删除后仍可核对。结果只属于一个用户时，各页在日期后显示用户 ID 和用户名；多用户结果不显示可能误导的单用户身份。
- 表头使用宋体 11 号、加粗、冻结和 autoFilter；日期写为 Excel 日期，计数使用千分位整数，美元写为六位小数数值。列宽、合计和任务语言沿用使用日志工作簿约定。
- 空结果仍生成含所选页和零合计的 XLSX；纯汇总任务的 `row_count` 为组合行数，both 的任务 `row_count` 保持明细行数，汇总分片自身记录组合行数。
- 分组数达到 `GetLogSummaryMaxGroups()` 后仍允许已有组累加，新组超限则以现有 `too_many_groups` 失败；同时遵守 XLSX 行数上限。

### 3.4 员工字段权限矩阵

员工导出和汇总都以模板 `columns` 为字段权限边界，`allowed_filters` 只决定筛选条件，不授予任何输出字段或名称读取权限。

| 汇总维度/信息 | 模板至少需要的字段 | 实际输出规则 |
| --- | --- | --- |
| 按日 `date` | `hour` 或 `created_at` | 输出日期；两个字段都未开放时不能选择该维度 |
| 按 key `token_name` | `token_id` 或 `token_name` | 只输出已开放字段；仅开放 ID 时不查询名称，仅开放名称时不显示 ID |
| 按渠道 `channel_name` | `channel_id` 或 `channel_name` | 只输出已开放字段；仅开放 ID 时不查询名称，仅开放名称时不显示 ID |
| 按模型 `model_name` | `model_name` | 未开放模型字段时不能选择该维度 |
| 单用户身份 | `user_id`、`username` 分别控制 | 单用户结果也只显示模板开放的身份字段，不因汇总自动补充 |
| 美元额度 | `quota` | 未开放时省略该指标 |

- `token_id/token_name` 是管理员可配置的额度模板字段，默认不选；`node_name` 仍不对员工开放。员工请求中的 `token_id` 筛选仍禁止，字段开放不等于开放筛选。
- 模板保存时校验维度所需字段；任务执行和下载权限再次校验快照，避免旧任务绕过。删除字段时编辑器同步移除失效维度，未开放字段的维度不可选。
- 名称解析器同时检查员工字段权限：未开放名称字段时，即使存在对应汇总维度，也不会查询 `tokens` 或 `channels` 名称。
- 员工纯汇总也显示模板字段预览，避免只看到维度而不知道实际输出字段。

## 4. API 合同

### 4.1 管理员创建与目录

沿用 `POST /api/data/quota/export/jobs` 的 `AdminAuth + QuotaExportScope`，不新增路由：

```json
{
  "filters": {
    "start_timestamp": 1765209600,
    "end_timestamp": 1765295999,
    "model_name": "gpt-5"
  },
  "options": {"header": true, "csv_bom": true, "timezone": "Asia/Shanghai"},
  "mode": "both",
  "summary_dims": ["date", "token_name", "channel_name", "model_name"]
}
```

- 顶层白名单增加 `mode/summary_dims`，其他字段仍拒绝。
- `mode` 缺省或 `detail` 时保持旧行为，不接受非空 `summary_dims`。
- `summary/both` 必须至少包含一个合法且不重复的维度；未知维度、重复维度、空字符串和其他模式返回现有参数错误。
- 客户端不提交 `format`：detail 为 CSV.GZ，summary 为 XLSX，both 为明细 CSV.GZ + 汇总 XLSX。
- 现有筛选、Root 的 `token_id/node_name` 规则、时间范围、冷却、并发槽和权限复核不变。
- `GET /api/data/quota/export/jobs` 的响应增加 `summary_dimensions`，供管理员表单使用服务端维度目录；任务响应继续使用已有 `mode/summary_dims/parts`。

### 4.2 员工模板与创建

- `GET /api/admin/employee-export/columns?data_source=quota` 增加 `summary_dimensions`，供模板编辑器使用。
- 模板 POST/PUT 的 Definition 继续使用已有 `mode/summary_dims`，不新增数据库列。
- quota 模板允许：
  - `detail + csv_gz + summary_dims=[]`；
  - `summary + xlsx + 至少一个合法维度`；
  - `both + csv_gz + 至少一个合法维度`，实际另附 XLSX 汇总分片。
- 员工 `POST /api/user/employee/export/jobs` 请求合同不变，模式和维度只从模板快照复制；传入额外字段仍拒绝。
- 员工 capabilities、候选、预估和下载 URL 合同不变；quota 仍不做预估。
- 管理员 version 4 和员工 version 5 下载授权继续按数据源、scope 和客户范围隔离，不新增授权版本。

### 4.3 审计

现有 `log_export.job_create` 审计增加 `mode` 和 `summary_dims`，模板保存审计已有数据源和版本。不得记录 key 密文、令牌凭据或文件内容；key ID/名称只作为普通导出业务数据处理。

## 5. 数据模型与完整生命周期

不新增表、列、索引、配置项或 Redis key。复用：

- Redis `LogExportJob.Mode/SummaryDims`；
- `employee_export_templates.definition` 中已有字段；
- `LogExportPart.kind/format`；
- 现有任务 TTL、取消、删除、下载、Range 和清理。

生命周期：

1. 管理员选择模式/维度，或管理员保存并启用带模式/维度的员工模板。
2. 创建时严格校验并快照模式、维度、时区、筛选和员工客户范围。
3. worker 使用现有 quota reader 正序键集扫描；每批保留结构化行，并按需批量解析新 key/渠道 ID 的名称。
4. detail 直接写 CSV.GZ；summary 累加 map；both 对同一批先写明细再累加，不二次扫描。
5. 扫描结束再次复核权限，成功关闭明细后生成并登记 XLSX 汇总分片；任一步骤失败都不进入 ready，并删除未完成产物。
6. 列表按现有分片元数据展示；下载、ZIP、Range、撤权和过期清理复用现有路径。

## 6. 关键实现位置

- `model/log_export_quota_summary.go`：新增 quota 维度校验、结构化分组键、int64 累加器、排序和分组上限。
- `model/log_export_quota_workbook.go`：新增额度工作簿写入及汇总分片登记；复用现有文件命名、Excelize、样式和下载元数据，不改变使用日志工作簿输出。
- `model/log_export_quota.go`、`model/log_export_source.go`：批次携带结构化 quota 行；按需解析 key 名称；detail/summary/both 共用扫描和权限复核。
- `model/log_export_job.go`：quota 纯汇总格式派生。
- `model/log_export_management.go`：允许合法 quota 汇总任务，保留现有角色、员工和 Root 约束。
- `model/employee_export.go`：quota 模板模式、格式和维度校验。
- `controller/quota_export.go`、`controller/log_export.go`、`controller/employee_export.go`：严格请求解析、维度目录和审计字段。
- 前端更新 `quota-export.ts`、`quota-export-sheet.tsx`、`index.tsx`、`employee-api.ts`、`employee-template-manager.tsx`、`employee-customer-export.tsx` 和任务类型；管理员额度窗口与使用日志统一使用右侧 Sheet，用户名、模型、分组和渠道统一使用 `ExportFilterSelect`，输出模式统一使用 RadioGroup，维度按钮、预览、格式标签和下载组件保持复用。

## 7. 错误处理

- 非法模式、空维度、未知/重复维度、非法模板格式：创建或保存时返回现有本地化参数错误。
- 组合数或 XLSX 行数超限：使用现有 `too_many_groups` 任务错误和前端文案，不交付部分汇总。
- key/渠道名称数据库错误：记录服务端错误并失败任务；未命中只留空名称并保留 ID。
- 累加溢出、`QuotaPerUnit=0`、磁盘不足、取消、超时、写入或关闭失败：走现有任务失败和清理路径，不向客户端暴露 Go/SQL 错误。
- 模板停用、员工撤权、客户转移或角色下降：沿用开始、批次和结束复核，旧下载链接继续失效。

## 8. Main Chain Impact

不修改 `relay/`，不新增中继中间件、计费 hook 或同步调用。relay goroutine 上新增的 DB、Redis、锁和 goroutine 数量均为 0；100k RPM 下每条 AI 请求的增量成本为 0。本功能不需要 relay feature flag。

### Shared Resource Audit

| 资源 | relay 是否访问 | 隔离与预算 |
| --- | --- | --- |
| `quota_data` | 异步管线写入，不在 relay goroutine | 只在导出 worker 中按既有时间范围和键集只读；无 GROUP BY、事务或行锁 |
| `tokens` | relay 读取令牌配置和缓存 | 仅在选择了 key 名称维度时按新 ID 批量读 `id/name`；不读 key 密文、不写表、不改令牌缓存 |
| `channels` | relay 读取渠道配置和缓存 | 复用现有导出名称查询；不写表、不改渠道缓存 |
| Redis `logexport:*` | 否 | 复用任务、槽位、冷却和下载命名空间；只增加已有 JSON 字段内容 |
| 内存 | 与 relay 同进程 | 仅导出 worker 持有分组 map 和名称缓存；分组数受现有硬上限，失败立即释放 |
| DB 连接池 / worker / 文件 | relay 共用 DB 池 | 沿用导出并发、批超时和现有 worker；不新建池，不按 key 或渠道启动 goroutine |

### Concurrency Analysis

每个 quota 批次仍是一次有界 `quota_data` 查询。选择 key 或渠道名称时，只有批次出现尚未缓存的对应 ID 才各增加一次主键 `IN` 查询；同一任务同一 ID 成功后至多查询一次。汇总每行只做固定字段 map 累加，组合数受 `summary_max_groups` 限制。上述成本只发生在后台导出任务，不随 relay RPM 增长。

## 9. 索引与数据库兼容性

不新增索引。主扫描继续使用 `idx_qdt_created_at` 和 `(created_at,id)` 键集；key/渠道名称查询使用各自主键。没有跨库 JOIN、数据库特定 GROUP_CONCAT、JSON 操作或 DDL。

实施后在真实 MySQL 和 PostgreSQL 主库分别验证扫描、名称解析、时区切日和工作簿内容；SQLite 仅作补充。由于没有迁移，不需要旧库升级或二次启动 DDL 检查，但仍需确认第二次启动无新增 DDL。

## 10. 测试与验收

先写测试并确认其在旧实现上失败，再实现：

1. **请求与模板**：缺省 detail、三种模式、四个维度、空/未知/重复维度、非法格式、旧模板读取、跨数据源模板、员工请求覆盖模式被拒绝。
2. **聚合正确性**：按日、key、渠道、模型及多维组合；`count` 求和而非行数；缓存指标；原始 quota 先求和再换算；时区、跨日、空结果、显式 0、负值既有记录和 int64 溢出。
3. **名称与身份**：正常、重名、改名、空名称、软删除、物理删除、不存在和 0；不同 ID 不合并；跨批缓存；查询失败不写负缓存且重试可恢复。
4. **任务与下载**：summary 的 XLSX、both 只扫描一次且包含 CSV.GZ + XLSX、空文件、分组上限、取消/超时/撤权、ZIP、Range、version 4/5 授权隔离和旧 detail 任务兼容。
5. **前端**：管理员模式/维度/提交、维度目录、空维度禁止提交、员工模板保存和版本快照、员工只读预览、格式徽章、汇总错误提示、原 detail 表单回归。
6. **数据库**：真实 MySQL/PostgreSQL 主库执行端到端下载并读取 XLSX 单元格；核对扫描行数、明细行数和汇总组合数；无 DDL。
7. **验收链路**：管理员分别完成纯汇总和明细+汇总下载；员工使用管理员配置的汇总模板导出名下客户；核对客户隔离、名称/ID、指标和美元换算；停用模板后旧链接失效；使用日志汇总与额度明细各回归一次。

## 11. 实现与验证记录

2026-12-11 按已确认设计实现，未提交、未部署。

- `model/log_export_quota_summary.go` 实现四个维度、严格校验、稳定 ID 分组、int64 指标累加和分组上限；`model/log_export_quota_workbook.go` 实现维度页、组合明细、合计、空结果和 XLSX 分片。
- `model/log_export_quota.go` 在同一批次保留结构化行，明细与汇总共用一次扫描；key 名称只读 `tokens.id/name`，渠道复用现有名称缓存，查询失败不写负缓存。
- 管理员创建接受 `mode/summary_dims` 并派生格式；员工模板按数据源校验模式和格式，创建请求仍不能覆盖模板。任务权限、审计、列表、ZIP/Range 和 version 4/5 下载授权沿用现有链路。
- 前端管理员窗口、员工模板编辑器和员工只读预览均已接入；维度目录由后端下发。没有新增数据库表、列、索引、配置或 relay 代码。
- 按用户提供的 WPS 示例复核后，页签改为描述性名称，增加单用户身份列、按日模型汇总、宋体 11 号表头和 autoFilter；额度管理员窗口由 Dialog 统一为 Sheet，筛选控件与使用日志一致。
- 员工字段权限复核后，模板新增可选 `token_id/token_name`，维度、用户身份、名称读取和实际输出全部按 `columns` 控制；`allowed_filters` 不再被误认为输出权限，节点字段和 token ID 筛选仍禁止。
- 测试先行：累加器、工作簿、请求和模板用例在旧实现上因缺少实现而编译失败；前端模式、模板和请求用例在旧组件上失败。修复后通过。
- 隔离 MySQL **8.0.46**、PostgreSQL **18.7**、Redis **7.4.11** 下，两种主库均实际执行纯汇总和明细+汇总并读取 XLSX；最终版式另检查页签、用户列、单元格字体/样式及 worksheet XML 中的 autoFilter。相关额度/员工导出测试通过，model/controller 完整包通过。
- 导出相关前端 **12 个文件、81 项测试**通过；全量 Vitest **332 个文件、3,857 项测试**通过。typecheck、全量 lint、生产构建、i18n 一致性、`go build ./...`、`go vet ./...` 和 `git diff --check` 通过；lint 保留 7 条范围外既有 warning。测试容器已清理。
- 字段权限确认新增 `TestQuotaExportEmployeeChannelIDOnlyEndToEnd`：模板只开放 `username/channel_id/quota` 并允许渠道 ID 筛选，MySQL 和 PostgreSQL 均实际生成员工汇总 XLSX，核对渠道 ID、请求数和美元额度，确认无渠道名称。模板字段校验、名称读取开关及前端字段联动测试同步通过。
