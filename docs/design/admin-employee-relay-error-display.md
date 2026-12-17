# 管理员与员工日志展示命中的用户错误提示

状态：用户已确认“仅明确命中规则才改写”，已实现并完成本地验证；未部署。日期：2026-12-09。

## 1. 目标与范围

管理员（含 root）和员工查看错误日志列表、日志详情时，如果该错误明确命中现有错误提示规则，现有 `content` 直接展示普通用户会看到的对应内容：

- `replace`：展示规则文案，并沿用普通用户日志的请求 ID 追加方式。
- `edit`：展示同一匹配输入经局部修改后的内容。
- `keep`：普通用户看到原文，管理员和员工也继续看到原文。
- 未命中任何规则：继续显示原文；即使普通用户因“未命中规则的上游错误”配置看到全局兜底，管理员和员工也不因此改写。这符合本次“命中错误规则才显示对应提示”的限定。

不新增响应字段、数据库字段或配置项，不在前端另写规则匹配器。只改变日志查询响应中已有 `content` 的展示值；数据库存储原文不变。

本次不包括管理员/员工导出、上游日志详情、系统日志、实时 API 错误响应、重试、自动禁用渠道或计费。上述路径保持现状。

## 2. Existing Logic and Related-Path Findings

以下结论来自本轮对实现和相关测试的阅读：

| 代码位置 | 已核实现状与本次衔接 |
| --- | --- |
| `setting/operation_setting/relay_error_display_setting.go`：`RelayErrorInput`、`RelayErrorDecision`、`DecideRelayError` | 同一匹配器已覆盖来源、状态码、错误码、关键词、请求分组、规则顺序以及 `keep/replace/edit`。规则自己要求的替换是 `Replace && RuleIndex >= 0 && !Truncated`。`Truncated` 是 keep 或未命中上的长度保护，即使 keep 的 `RuleIndex >= 0` 也不改写管理员/员工 `content`。 |
| `model/log.go`：`maskErrorLogForUser` | 普通用户错误日志从 `other` 构造匹配输入；流式失败优先使用 `admin_info` 保存的终止帧错误码、文案和截断标记，再补上实际请求分组与日志所属用户语言。现有 `MaskRelayErrorLogInputForUser` 同时负责内容、状态码及用户可见 `other` 的改写。 |
| `model/log.go`：`formatUserLogs`、`MaskErrorLogContentForUser` | 普通用户列表和自助导出在读取时按当前规则改写，因此历史日志也跟随当前规则。管理员/员工本次也采用读取时计算，不写回数据库。 |
| `model/log.go`：`FormatAdminLogs`、`FormatRootLogs`；`controller/log.go`：`GetAllLogs` | `/api/log/` 查询后只按角色裁剪 `other`，目前不改 `content`。前端列表和 `DetailsDialog` 都消费这份响应，所以后端改已有 `content` 即可同时覆盖列表和详情。 |
| `model/log.go`：`formatEmployeeLogs`、`GetEmployeeCustomerLogsWithContext`；`controller/log.go`：`GetEmployeeCustomerLogs` | `/api/log/employee` 当前隐藏渠道名、root/audit 信息和平台成本，但保留错误原文及其余 `admin_info`。本次只增加命中规则时的 `content` 展示改写，不扩大或缩小员工数据权限。 |
| `web/src/features/usage-logs/components/dialogs/log-detail-body.tsx` | “内容”优先使用结构化日志文案，普通中转错误最终显示 `props.log.content`；复制按钮复制同一字符串。无需新增详情字段或前端匹配逻辑。 |
| `web/src/features/system-settings/system-tuning/relay-error-display-section.tsx` 及七语言 locale | 说明写明：只有替换或编辑规则命中时，管理员和员工日志才显示相同提示；保留原文、未命中和仅全局兜底仍显示原文。请求 ID 说明只承诺据此找到对应日志。 |
| `model/log_export_job.go`、`model/log_export_columns.go` | 自助导出已有用户改写；管理员导出和员工导出不经过本次两个列表 formatter。为遵守本次范围，这些导出继续保留原有内容语义。 |

相关现有测试已阅读：`model/log_error_display_test.go`、`model/log_error_display_stream_match_test.go`、`model/log_branch_audit_test.go`、`model/log_branch_audit_regression_test.go`、`model/log_format_test.go`、`controller/log_branch_audit_test.go`。其中“管理员/员工在无规则、仅全局兜底时仍看原文”的现有断言与本次限定一致，应继续通过，不能为通过新用例而削弱。

## 3. 数据流与关键业务逻辑

```text
管理员 / root：GET /api/log/
员工：         GET /api/log/employee
  → 现有时间范围、权限和归属查询
  → 从原始日志读取 error_type/error_code/status_code、实际分组和流式终止输入
  → 复用 operation_setting.DecideRelayError
  → 仅 decision.Replace && decision.RuleIndex >= 0 && !decision.Truncated 时改写响应中的 content
  → 按原有 admin/root/employee 规则裁剪 other
  → 现有日志列表与详情直接展示、复制 content
```

实现上先在 `model/log.go` 提取普通用户日志已经在用的“构造错误匹配输入”逻辑，使用户视图与管理员/员工视图共用来源分类、流式输入和分组语义，避免复制一套逐渐不一致的判定。

管理员/root/employee 使用一个仅负责展示内容的内部入口：调用同一个实时匹配器，只有明确命中且需要替换时才修改 `content`。不调用普通用户入口中会改写 `other.error_type/error_code/status_code` 的部分，因此管理员和员工仍能看到原始状态码、错误码、重试链及其他排障元数据。

边界行为：

- 总开关关闭、非错误日志、空日志、`keep`（包括超长正文或 `stream_error_truncated` 触发的截断保护）、未命中、仅全局兜底：原 `content` 不变。普通用户视图仍按长度保护给出截断文案。
- 规则限定分组时，使用现有 `relay_error_group` 快照及旧日志回退规则；Auto 未解析或损坏快照仍按未知组处理。
- 流式失败使用已保存的终止帧输入；旧流式行沿用普通用户当前回退逻辑。规则状态码改写不会覆盖管理员/员工的原始 `other.status_code`。
- 请求 ID 由现有规则结果统一保留一次，不重复追加，也不新增“原始内容”或“用户提示”字段。
- 内置兜底只可能作为已命中 `edit` 规则的空结果回退而出现；此时语言取日志所属用户的语言，与对应普通用户日志一致。每页按用户 ID 缓存语言，避免同一用户重复查询；功能关闭或无候选错误时不读取语言。
- `other` 缺失或损坏时沿用普通用户现有的本地错误/未知组降级，不让日志查询失败。

## 4. API、数据模型与配置

### API 合约

以下接口的路径、鉴权、请求参数、分页和响应结构均不变：

- `GET /api/log/`：现有 `AdminAuth()`；admin 与 root 的 `other` 可见性仍分别处理。
- `GET /api/log/employee`：现有 `UserAuth()`、在职员工与客户归属校验不变。

仅 `items[].content` 在上述命中条件下改变。没有新增字段，也没有新增或修改路由。

### 数据模型与配置

不新增表、列、索引、迁移、SQL 查询条件、Redis key、环境变量或设置键。继续读取现有日志 `content/other/group/request_id` 和 `relay_error_display_setting` 快照；数据库中的原文不变。

## 5. 错误处理与既有子系统交互

- 规则编译、无效旧配置跳过、关键词/正则长度上限和 panic 回退继续由现有错误提示模块负责，不新增另一套校验。
- 日志 metadata 无法解析时按现有匹配输入降级，不向管理员/员工返回内部 Go 错误，也不阻断整个日志页面。
- 用户语言缓存读取失败沿用现有空语言回退，不影响日志查询成功。
- 实时中转响应、重试、自动禁用、异步写日志、结算和计费代码均不修改。
- 这只是指定视角的展示调整，不是新的信息访问边界；员工原有 `admin_info` 权限和原始诊断字段保持现状。

## 6. Main Chain Impact

本次代码只接入管理员/员工日志查询的读取格式化阶段，不修改 `relay/`、relay middleware 或实时错误出口。

- relay goroutine 同步新增工作：0。
- 新增异步任务、goroutine、DB 写入：0。
- 日志查询页新增工作仅为候选错误行的内存规则匹配；语言读取复用现有用户缓存，并按页内用户去重。
- 规则调整仍只影响后续读取展示，不改历史存储，也不影响当时已经发给客户端的响应。

## 7. Shared Resource Audit

| 资源 | 主链是否使用 | 本次访问与影响 |
| --- | --- | --- |
| `relay_error_display_setting` 不可变快照 | 是，实时错误出口 | 管理员/员工日志读取时只读同一快照；不新增锁、编译或配置写入。 |
| 日志库 `logs` | 是，既有异步日志写入 | 沿用现有列表 SELECT，不新增 WHERE/ORDER BY、查询次数、索引或写回；只处理已读出的行。 |
| 主库用户缓存 / 用户资料 | 用户语言读取已有使用 | 仅命中处理需要语言时读取，页内按用户缓存；缓存 miss 的既有回退不变，不在 relay 中调用。 |
| `admin_info`、root/audit 元数据 | 日志写入与排障使用 | 读取既有流式匹配输入后仍按原角色规则投影；不删除管理员排障字段，不向普通用户新增暴露。 |
| Redis 命名空间、连接池、worker、文件句柄 | 主链已有使用 | 不新增命名空间、连接、worker 或句柄。 |

本功能位于非 relay 管理/员工查询路径，无 100k RPM 主链新增 DB/Redis 调用或 goroutine 成本。

## 8. 测试与验收

先在现有 `model/log_error_display_test.go` 或相邻日志视图测试中补充回归用例，再实现：

1. admin、root、employee 命中 `replace` 后，`content` 与普通用户结果一致，请求 ID 只出现一次。
2. `edit`、限定分组、流式终止输入均复用同一规则结果；原始 `other.error_type/error_code/status_code` 和角色专属元数据不被用户侧投影覆盖。
3. `keep`（含超长正文和 `stream_error_truncated`）、未命中、仅全局兜底、总开关关闭时原文不变；现有管理员/员工原文合同测试继续通过。
4. 非错误日志、空/损坏 `other`、旧流式日志不 panic 且不错误改写；大整数等未修改 JSON 值保持原样。
5. 员工原有渠道名、root/audit、平台成本裁剪不变；管理员与 root 的权限差异不变。
6. 通过真实 `GetAllLogs` / `GetEmployeeCustomerLogs` 查询验证列表响应，再由现有详情组件直接消费同一 `content`；无需伪造前端规则结果。
7. 更新设置说明及七语言翻译，运行相关 Go 测试、`go test ./model ./controller`、前端相关 Vitest、类型检查、涉及文件 lint 和生产构建。

无 schema 或 SQL 变化，不需要迁移矩阵。若实际项目 MySQL/PostgreSQL 环境可用，按项目测试约定运行上述日志查询用例；不可用时明确记录，不能以 SQLite 结果冒充实库验证。

## 9. 实现与本地验证结果

实现位于 `model/log.go`：`relayErrorLogInput` 共用普通用户日志的分类、流式输入、分组和语言输入；`maskMatchedErrorLogContents` 只接受 `Replace && RuleIndex >= 0 && !Truncated`，仅修改 `content`。`Truncated` 表示 keep 或未命中上的长度保护，不改写管理员/员工原文。`FormatAdminLogs`、`FormatRootLogs` 和 `formatEmployeeLogs` 在原有角色投影前调用它。普通用户的 `other` 改写逻辑没有接入管理员/员工视图。

2026-12-09 本地记录：

- 新测试先失败于三种视角仍显示原文；实现后 `go test ./model -run '^TestPrivilegedLogViews_' -count=1` 通过。
- 超长 `keep` 与 `stream_error_truncated` 的长度保护不再改写管理员/员工原文；同页超长 `replace` 和截断流式 `replace` 仍显示用户文案。`TestPrivilegedLogViews_TruncatedKeepStaysOriginal` 通过。
- `go test ./controller -run '^TestBranchAuditLogViews_(RuleMatchShowsUserContentToAdminAndEmployee|AdminRawOwnerMasked)$' -count=1` 通过，实际覆盖管理员、员工、普通用户查询同一错误行，以及仅全局兜底时管理员仍看原文。
- 相关 model/controller/operation_setting 定向回归通过；`go build ./...` 通过。
- `go test ./model ./controller` 全量运行在未设置 `SQL_DSN` 的环境中仍有既有失败：`TestUserSessionPreviousRefreshHashSchemaUsesNullableVarchar` 与 `TestAdminAssignCustomerToEmployee_EmployeeNotFound`。本次新增及相关测试均通过；未执行真实 MySQL/PostgreSQL 实例矩阵。
- 前端 `bun run test`：332 个文件、3848 项测试通过；`bun run typecheck` 通过；`bun run lint` 为 0 错误、7 条既有警告；`bun run build` 通过。
- 新设置说明通过项目脚本写入 en、zh、zh-TW、fr、ja、ru、vi，`bun run i18n:sync` 完成，目标键齐全且文件无 BOM。通用缺失键扫描仅报告既有 `lib/zod-error-messages.ts` 的 `…`，与本次文案无关。
