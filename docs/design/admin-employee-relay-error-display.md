# 管理员、Root 与员工日志展示原样提示与用户视角提示

状态：2026-12-21 用户确认并修正，取代 2026-12-09 的“特权视图直接改写 `content`”版本；完整设计、数据流与测试计划见 [admin-employee-dual-relay-error-display.md](admin-employee-dual-relay-error-display.md)。

## 1. 当前目标与范围

- `GET /api/log/` 的管理员（含 root）和 `GET /api/log/employee` 的员工查看错误日志时，`content` 保留原样提示；明确命中 `replace` 或 `edit` 规则时，额外返回 `replaced_content` 作为用户视角提示。
- 日志列表保留原样 `content`；普通用户接口的 `content` 为替换后文案；日志详情同时显示两条，并明确标注“原样提示”和“用户视角提示”。
- 普通用户日志路径不变：`content` 仍是替换后的提示，不返回 `replaced_content`。
- `keep`（含超长截断保护与 `stream_error_truncated`）、未命中、仅全局兜底、总开关关闭时，不生成 `replaced_content`。

## 2. 实现位置

- `model/log.go`：`Log.ReplacedContent` 使用 `json:"replaced_content,omitempty" gorm:"-"`，不落库；`attachMatchedErrorReplacements` 复用普通用户的匹配输入与规则判定，只填充替换提示，不改写 `Content`。`FormatAdminLogs`、`FormatRootLogs`、`formatEmployeeLogs` 继续执行原有角色投影和公开错误脱敏。
- `web/src/features/usage-logs/components/dialogs/log-detail-body.tsx`：原样提示与用户视角提示两个文本块分别带复制按钮；无 `replaced_content` 时保持原有单块展示。
- `web/src/features/usage-logs/data/schema.ts`、`types.ts`：增加可选 `replaced_content` 类型。
- 设置页说明与七语言 locale 已同步更新，说明管理员/root/员工在日志详情同时查看原样提示与用户视角提示。

## 3. 不在本次范围

管理员/员工导出、上游日志详情、系统日志、实时 API 错误响应、重试、自动禁用渠道、计费与结算、数据库 schema、配置键与权限边界均保持现状。
