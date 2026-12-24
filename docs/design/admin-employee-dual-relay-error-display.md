# 管理员、Root 与员工日志同时展示原样提示与替换提示

状态：用户已确认（2026-12-21）并已实现；管理员、root、员工日志列表保留原样提示，日志详情同时显示原样提示和用户视角提示；普通用户日志列表仍显示替换后的 `content`。日期：2026-12-21。

用户明确要求：管理员、root 和员工查看错误日志时，要能看到两个视角的提示——**原样提示**和**替换提示**；列表保留原样提示，点开日志详情后同时显示原样提示与用户视角提示并明确标注。普通用户仍只显示替换后的提示。

本设计替代 `admin-employee-relay-error-display.md` 中“管理员/root/员工命中规则时把 `content` 直接改写为用户提示”的部分。两份文档描述的现状与本次目标相反，按 Rule 7 以代码实现为准并记录本次修正。

## 1. 目标与范围

覆盖以下接口返回的本地错误日志：

- `GET /api/log/`（`AdminAuth()`）：普通管理员走 `FormatAdminLogs`，root 走 `FormatRootLogs`。
- `GET /api/log/employee`（`UserAuth()` + 在职员工与客户归属校验）：走 `formatEmployeeLogs`。

目标行为：

- 管理员、root、员工日志响应保留原样提示在既有 `content` 字段。
- 当错误明确命中 `replace` 或 `edit` 规则时，额外返回 `replaced_content`，值等于普通用户在该规则下会看到的提示（含请求 ID 追加）。
- 普通用户的日志响应行为完全不变：`content` 仍是替换后的提示，不返回 `replaced_content`。
- 日志列表保留 `content`（原样提示）；普通用户接口的 `content` 本身就是替换后文案，因此普通用户列表仍显示替换后文案。日志详情同时显示原样提示和用户视角提示，并明确标注“原样提示”“用户视角提示”。

不在本次范围：

- 普通用户自助日志（`/api/log/self`、`/api/log/token` 等）仍只显示规则替换后的内容。
- 管理员/员工导出内容、上游日志查询详情、系统日志、实时 API 错误响应、重试、自动禁用渠道、计费与结算均不改写。
- 不改变规则匹配、配置结构、权限范围或数据库存储。

## 2. Existing Logic and Related-Path Findings

以下为设计前阅读当前工作区代码核实的事实（设计前现状；最终实现及验证见 §11；工作区已有未提交改动在实现时保留，不还原）：

| 代码位置 | 已核实现状与本次衔接 |
| --- | --- |
| `model/log.go:63-85` | `Log` 结构体目前只有持久化字段 `Content string \`json:"content"\``，无单独保存替换提示的响应字段。新增响应字段需标记为 `gorm:"-"`，避免建列或写库。 |
| `model/log.go:1487-1520` `maskMatchedErrorLogContents` | 当前管理员/root/员工统一走这里：命中 `Replace && RuleIndex >= 0 && !Truncated` 时直接 `log.Content = decision.Message`，再追加 `RequestId`。这是“只显示替换提示”的直接原因。 |
| `model/log.go:180-196` `FormatAdminLogs` / `FormatRootLogs` | 先调用 `maskMatchedErrorLogContents`，再对每条日志执行 `formatForViewer`（按角色裁剪 `other` 并执行 `redactPublicErrors`）。 |
| `model/log.go:1013-1065` `formatEmployeeLogs` | 同样先调用 `maskMatchedErrorLogContents`，再裁剪员工不可见字段并执行 `redactPublicErrors`。 |
| `model/log.go:198-208` `formatForViewer` / `redactPublicErrors` | 当前工作区额外对错误/退款日志 `Content` 应用 `common.PublicErrorText`，并对 `Other` 应用 `PublicErrorFieldsJSON`。本次保留该安全脱敏顺序。 |
| `model/log.go:126-156` `formatUserLogs`、`164-178` `maskProjectedLogForUser` | 普通用户路径先裁剪 `other`，再执行规则改写，最后执行公开错误脱敏。用户只看到 `content` 一份文案。 |
| `model/log.go:1465-1478` `MaskErrorLogContentForUser` | 普通用户自助导出继续使用既有改写逻辑，不受本次特权视图字段影响。 |
| `model/log.go:126-156`、`model/log.go:1462-1463` | 规则匹配所需输入（错误类型/错误码/状态码/实际分组/流式终止输入/用户语言）均在读取时计算。特权视图计算替换提示时可复用现有 `relayErrorLogInput`、`DecideRelayError` 和用户语言缓存逻辑。 |
| `model/log_export_job.go`、`model/log_export_columns.go` | 管理员/员工导出不经过上述列表 formatter；本次不改变导出内容。新增字段 `gorm:"-"` 也不会进入导出列。 |
| `web/src/features/usage-logs/components/columns/common-logs-columns.tsx:824-905` | “详情”列显示 `renderLogContent(other, t) ?? log.content`，点击打开 `DetailsDialog`。实现保持该逻辑：管理员/root/员工列表显示原样 `content`，普通用户接口的 `content` 已是替换后文案，因此普通用户列表仍显示替换提示。 |
| `web/src/features/usage-logs/components/dialogs/log-detail-body.tsx:1986-2004` | 详情“内容”区只读取 `details`（最终来自 `props.log.content`）并显示一个带复制按钮的文本块，没有第二视角入口。 |
| `web/src/features/usage-logs/components/dialogs/details-dialog.tsx:82-204` | 详情弹窗由 `LogDetailsSession` 承载，已有 `useEffect` 在 `props.open` 关闭时重置 tab/对比状态，可作为收起替换提示状态的挂载点。`LogDetailBody` 同时用于本站详情、对比左栏和上游详情（右栏）。 |
| `web/src/features/usage-logs/data/schema.ts:26-50`、`types.ts:26-51` | 前端 `UsageLog` 类型当前只有 `content?: string`，没有替换提示字段。 |
| `web/src/components/ui/collapsible.tsx` | 评估过折叠方案；用户确认改为日志详情内直接同时显示两条提示，因此最终实现未使用折叠组件。 |
| `web/src/features/system-settings/system-tuning/relay-error-display-section.tsx:384` 与七语言 locale | 当前设置说明写“管理员和员工日志只显示相同提示；保留原文、未命中和仅全局兜底仍显示原文”。本次行为改变后该说明已更新为：管理员、root、员工日志列表保留原样提示，详情同时显示原样提示和用户视角提示。 |
| `model/log_error_display_test.go`、`model/log_error_display_stream_match_test.go`、`controller/log_branch_audit_test.go` 等 | 现有断言锁定“特权视图 `content` 等于用户提示”。这些断言需按新契约改为“原样 `content` + 替换提示字段”，同时保留普通用户、keep/未命中/仅兜底/关闭开关和员工字段裁剪的既有契约。 |

已确认的关键事实：

- 本功能只发生在日志查询的展示格式化阶段，不在 relay 主链。
- 特权视图命中 `replace`/`edit` 的判定条件为 `decision.Replace && decision.RuleIndex >= 0 && !decision.Truncated`，与普通用户视图需要保持一致；`keep`、超长截断保护、未命中、仅全局兜底、总开关关闭均不生成替换提示。
- 普通用户看到的内容还会经过 `common.PublicErrorText`；为保持“替换提示等于用户看到的内容”，替换提示字段也应采用相同处理结果。
- 员工当前可看原样错误日志（2026-12-09 之前一直是原文，本次恢复该展示），不新增员工原本没有的原始诊断字段或渠道名称。

交互已由用户确认（2026-12-21）：管理员、root、员工日志列表保留原样提示；普通用户列表仍显示后端 `content` 的替换文案；点开日志详情后**同时显示两条**（原样提示 + 用户视角提示）。详情不折叠替换提示。

## 3. Data Model、API 与数据流

### API 合约

以下接口路径、鉴权、筛选、分页与其它响应结构不变：

- `GET /api/log/`（`AdminAuth()`，root 与普通管理员区分 `other` 投影）
- `GET /api/log/employee`（`UserAuth()` + 员工客户归属校验）

仅在管理员/root/员工错误日志且明确命中替换规则时，`items[].replaced_content` 为新可选字符串字段；`content` 保持原样提示。普通用户接口不返回该字段。

示例（特权视图命中 replace）：

```json
{
  "content": "token quota is not enough (request id: rid-1)",
  "replaced_content": "服务暂时不可用，请稍后重试 (request id: rid-1)",
  "request_id": "rid-1"
}
```

普通用户同一条日志：

```json
{
  "content": "服务暂时不可用，请稍后重试 (request id: rid-1)",
  "request_id": "rid-1"
}
```

### 数据模型与配置

- `model.Log` 增加仅响应字段：

  ```go
  ReplacedContent string `json:"replaced_content,omitempty" gorm:"-"`
  ```

- 不新增数据库列、索引、迁移、SQL 查询条件或 Redis key。
- 不新增或修改配置项；沿用 `relay_error_display_setting`。
- 仅响应字段不落库，历史日志按当前规则实时计算，规则修改后历史日志的替换提示跟随变化，原样提示始终来自 `logs.content`。

### 数据流

```text
管理员/root: GET /api/log/
员工:        GET /api/log/employee
  → 现有时间范围、权限、归属、排序、分页查询
  → 现有格式器入口（FormatAdminLogs / FormatRootLogs / formatEmployeeLogs）
  → 计算规则匹配输入（与普通用户同一函数）
  → 仅明确 replace/edit 命中时写入临时 ReplacedContent
  → 保留 Content 为库存原样提示
  → 现有角色 other 投影与公开错误脱敏（Content、Other 按现有规则处理）
  → 返回 items[]：原样 content + 可选 replaced_content

普通用户: GET /api/log/self / token 等
  → 不计算特权字段，继续按现有流程把 content 改写为用户提示

前端日志列表
  → 显示 content：管理员/root/员工为原样提示；普通用户为后端替换后的提示
  → 点击“详情”打开 DetailsDialog
  → “内容”区同时显示原样提示和（存在时的）用户视角提示，并标明后者为用户视角
```

## 4. 关键业务逻辑与边界

### 后端

- 将 `maskMatchedErrorLogContents` 改为只填充替换提示（例如 `attachMatchedErrorReplacements`），不再改写 `log.Content`。
- 判定条件保持 `operation_setting.RelayErrorDisplayEnabled()` 开启、错误日志、`explicitRelayErrorReplacement(decision)` 为真。
- 语言回退、按页用户语言去重、流式终止输入、分组快照、旧日志回退逻辑继续复用 `relayErrorLogInput` / `storedStreamTerminalInput` / `storedRelayErrorGroup`，不复制规则匹配器。
- 替换提示内容 = 既有用户可见规则文案 + 请求 ID（`decision.Message` + `common.MessageWithRequestId`），并应用与普通用户视图相同的 `common.PublicErrorText`，保证前端显示的文字和普通用户一致。
- 原样提示继续经过现有 `redactPublicErrors`（`common.PublicErrorText` 与 `PublicErrorFieldsJSON`）：网络/传输错误不因管理层级重新暴露内网地址；规则匹配仍在脱敏前按原文进行（沿用现有测试约束）。
- 边界：
  - `keep`（含 `stream_error_truncated` 与超长截断保护）、未命中、仅全局兜底、总开关关闭：`replaced_content` 为空并被 `omitempty` 省略，只显示原样提示。
  - `edit`：替换提示为局部修改结果 + 请求 ID，与普通用户一致。
  - 流式失败错误日志：用已保存的终止帧输入/分组，与普通用户一致；原样提示保持在 `content`。
  - 流式失败消费日志：沿用现有用户/管理员 `stream_status` 处理，不因本字段改变。
  - 非错误日志、空日志、损坏 `other`：不 panic、不生成替换字段；原样 log 编码与角色裁剪行为不变。
  - 管理员在“仅自己”视图走普通用户接口：只拿到替换后的 `content`，不返回 `replaced_content`。
  - 管理员/员工导出仍为原样提示（管理员导出原有附加 `stream_error` 逻辑不变）。
  - 上游日志详情响应不受影响，也不把本字段从上游透传到用户侧。

### 前端

- `UsageLog` 类型和 `usageLogSchema` 增加可选 `replaced_content?: string`，不把它加入列表预览逻辑。
- `LogDetailBody` 的“内容”区：
  - 保留原有 `details` 原样提示块与复制按钮，文案/排版沿用现有 `bg-muted/30` 边框块。
  - 当 `props.log.replaced_content` 非空时，在同一“内容”区同时再渲染一个替换提示块，并明确标注为“用户视角提示”（英文源键建议 `User-facing message`，中文“用户视角提示”）；原样块标注“原样提示”（英文 `Original message`，中文“原样提示”）。字段不存在时不显示第二个块、不增加多余标题，保持现有日志详情外观。
  - 替换提示块沿用原内容块样式，使用独立 `CopyButton` 复制替换提示；原内容复制按钮继续复制原样提示。两块均直接可见，不折叠、不隐藏。
  - 对比模式下左栏本站日志遵循同样规则；右栏上游日志没有该字段时不渲染用户视角块。
- 列表“详情”列预览保持 `renderLogContent(other, t) ?? log.content`，不使用 `replaced_content`：管理员/root/员工看到原样提示，普通用户看到后端替换后的 `content`。
- 员工日志页与管理员日志页共用 `LogDetailBody`，无需分叉两套组件；字段由后端权限投影决定，前端不自行匹配规则。

## 5. 错误处理与既有子系统交互

- 规则配置损坏、无效旧规则、匹配输入损坏继续沿用现有降级和日志查询结果，不因新增字段导致接口失败。
- 用户语言读取失败沿用现有空语言回退；按页缓存语义不变。
- 不触碰 relay goroutine、实时错误响应、重试、自动禁用、计费、结算、任务、日志异步写入队列。
- 不改变 `admin_info` / `root_info` 字段权限：管理员、root、员工各自原有 `other` 投影保持不变；普通用户仍看不到 `admin_info`。
- 设置页说明与七语言文案按 `i18n-translate` 技能更新；前端新增折叠文案同步七语言，不改变无关翻译。

## 6. Main Chain Impact

本次只修改日志查询接口（`/api/log/`、`/api/log/employee`）的响应格式化和前端日志详情展示，不修改 `relay/` 或 relay middleware。

- relay goroutine 新增同步工作：0。
- 新增异步任务、goroutine、DB 写入、Redis 调用：0。
- 仅在管理员/root/员工日志查询时对原有日志行做一次既有规则判定，并把结果放入临时响应字段。
- 规则变更只影响后续查询展示，不影响当时已经返回给客户端的实时响应。

## 7. Shared Resource Audit

| 资源 | 主链是否使用 | 本次访问与影响 |
| --- | --- | --- |
| `logs` 表 / 日志库连接池 | 是，既有异步写入与查询 | 沿用现有列表查询，不新增 SELECT/WHERE/ORDER BY、索引或写库；新增字段 `gorm:"-"` 不落库。 |
| `relay_error_display_setting` 快照 | 是，实时错误出口 | 日志查询只读同一不可变快照，不新增锁、编译或写入。 |
| 用户语言缓存/用户表 | 用户语言读取已有使用 | 沿用现有按页用户去重读取，不在 relay 中调用。 |
| Redis、worker、文件句柄、连接池 | 主链已有使用 | 不新增访问、命名空间、worker 或连接。 |
| `content` / `other` 响应数据 | 日志展示使用 | 新增仅响应字段 `replaced_content`；原样 `content` 继续按现有公开脱敏与角色投影处理。 |

## 8. Concurrency Analysis

- 功能位于非 relay 的管理员/员工日志查询路径；30k/100k RPM 主链新增 DB 调用、Redis 调用、锁、goroutine 均为 0。
- 每次列表请求新增的只是内存规则判定与 JSON 字段序列化，与改造前管理员/员工视图已有的规则判定量相同（原实现已经逐受管错误行匹配规则）。
- 响应体每命中一条错误日志最多多一个短字符串 `replaced_content`，长度受现有规则文案/长度保护限制，不增加数据库读取或索引压力。

## 9. 测试与验收计划

先写/更新测试用例，再实现：

### 后端

1. 管理员、root、员工视图命中 `replace` 与 `edit`：`content` 保持原文，`replaced_content` 等于普通用户视图内容（请求 ID 只追加一次）。
2. 普通用户视图：`content` 仍为替换提示，`replaced_content` 不出现；自助导出不变。
3. `keep`（含超长截断和 `stream_error_truncated`）、未命中、仅全局兜底、总开关关闭：`replaced_content` 省略，`content` 为原样提示。
4. 语言回退、按用户页面去重、分组快照、流式终止输入、旧日志回退、损坏 metadata 与空日志不 panic。
5. 原样网络错误仍按 `redactPublicErrors` 脱敏，且规则匹配先按原文执行；`replaced_content` 与普通用户结果一致。
6. 员工隐藏字段、管理员/root `other` 差异不变；管理员导出与员工导出不出现 `replaced_content`。
7. 真实 `GetAllLogs` / `GetEmployeeCustomerLogs`（沿用项目真实 DB 环境；无环境时才用 SQLite fallback 并记录）返回字段验证。
8. `model.Log` JSON 往返：`gorm:"-"` 字段不落库；`omitempty` 对无替换提示不输出空字段。

### 前端

1. `LogDetailBody`：无 `replaced_content` 时只显示原样提示；有字段时同时显示原样提示与标注为用户视角的替换提示；两个复制按钮分别复制对应文案。
2. 日志列表预览显示 `content`（管理员/root/员工为原样提示，普通用户为后端替换后文案），不显示 `replaced_content`。
3. 可访问性：两个提示块的标签语义清晰，复制控件有可访问名称；七语言文案齐全、无 BOM。
4. 执行相关 Vitest、`bun run typecheck`（按当前仓库可用命令核对）、涉及文件 lint 与生产构建。

## 10. 预计修改文件

- `model/log.go`：新增临时响应字段；`maskMatchedErrorLogContents` 改为只计算替换提示；保留 `FormatAdminLogs`、`FormatRootLogs`、`formatEmployeeLogs` 的角色投影与公开脱敏。
- `model/log_error_display_test.go`、`controller/log_branch_audit_test.go` 等相关测试：更新特权视图契约断言并补充新字段边界。
- `web/src/features/usage-logs/data/schema.ts`、`types.ts`：增加可选 `replaced_content`。
- `web/src/features/usage-logs/components/dialogs/log-detail-body.tsx`：详情内同时展示原样提示与标注用户视角的替换提示。
- `web/src/features/usage-logs/components/columns/common-logs-columns.tsx`：列表“详情”预览保持显示 `content`，不显示 `replaced_content`。
- `web/src/features/system-settings/system-tuning/relay-error-display-section.tsx` 与七语言 locale：已更新设置说明；新增“原样提示”/“用户视角提示”两个提示标题文案。
- 已同步更新 `docs/design/admin-employee-relay-error-display.md` 与 `docs/design/relay-error-message-masking.md` 中关于“管理员/员工只显示替换提示”的旧描述。

## 11. 实现与验证结果

实现：

- `model/log.go`：新增 `Log.ReplacedContent`（`json:"replaced_content,omitempty" gorm:"-"`）；`attachMatchedErrorReplacements` 复用普通用户的匹配输入/语言缓存/流式输入，显式 `replace`/`edit` 命中时填充用户视角提示并应用 `common.PublicErrorText`，不改写 `Content`；`FormatAdminLogs`、`FormatRootLogs`、`formatEmployeeLogs` 仅在原有角色投影前调用该函数。
- `web/src/features/usage-logs/data/schema.ts`、`types.ts`：增加可选 `replaced_content` 类型。
- `web/src/features/usage-logs/components/dialogs/log-detail-body.tsx`：`LogMessageBlock` 复用原有内容块与复制样式；无 `replaced_content` 时保持单块；存在时同时渲染“原样提示”和“用户视角提示”两块并各自提供复制按钮。
- `web/src/features/usage-logs/components/columns/common-logs-columns.tsx`：列表“详情”列预览保持 `renderLogContent(other, t) ?? log.content`，不使用 `replaced_content`；管理员/root/员工列表显示原样提示，普通用户列表显示 `content` 中的替换文案。
- `web/src/features/system-settings/system-tuning/relay-error-display-section.tsx` 与七语言 locale：更新设置说明，新增两个标题键；旧说明键保留为未引用历史键，未手工改 JSON 文件。
- 更新 `model/log_error_display_test.go`、`controller/log_branch_audit_test.go`、`relay-error-groups.test.tsx`、`detail-preview.test.tsx`，新增 `dual-error-content.test.tsx`。

已执行验证：

| 检查 | 命令 | 结果 |
| --- | --- | --- |
| 后端定向 | `go test ./model -run 'TestPrivileged\|TestLogViews' -count=1` | 通过 |
| 后端定向 | `go test ./controller -run '^TestBranchAuditLogViews_' -count=1` | 通过（覆盖管理员、root、员工、普通用户） |
| 后端 controller | `go test ./controller -count=1` | 通过（237s） |
| 后端 build | `go build ./...` | 通过 |
| 后端全量 | `go test ./model ./controller -count=1` | `controller` 通过；`model` 仅在无 `SQL_DSN` 时既有 `TestUserSessionPreviousRefreshHashSchemaUsesNullableVarchar` 失败，非本次改动路径；未执行真实 MySQL/PostgreSQL 实例矩阵 |
| 前端定向 | `bunx vitest run src/features/usage-logs/components/__tests__/dual-error-content.test.tsx src/features/usage-logs/components/__tests__/detail-preview.test.tsx` | 70 项通过 |
| 前端设置 | `bunx vitest run src/features/system-settings/system-tuning/__tests__/relay-error-groups.test.tsx src/features/usage-logs/components/__tests__/export-dialog.test.tsx` | 28 项通过（`export-dialog` 在首次全量并发运行时曾出现与本次无关的瞬时失败，单独重跑与后续全量均通过） |
| 前端全量 | `bun run test` | 344 个测试文件、3956 项测试全部通过（修正旧文案断言并重跑） |
| 前端类型 | `bun run typecheck` | 通过 |
| 前端 lint | `bun run lint` | 通过（无错误/警告输出）；涉及文件 `oxfmt --check` 通过 |
| 前端构建 | `bun run build` | 通过 |
| i18n | 通过 `add-missing-keys.mjs` 写入后执行 `bun run i18n:sync`；检查七语言新键与无 BOM | 通过 |

未执行真实 MySQL/PostgreSQL 实库矩阵（当前环境未设置 `SQL_DSN`），不就该部分声称实库验收通过。
