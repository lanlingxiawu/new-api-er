# 管理令牌自动化配置用户排除渠道

日期：2026-12-19。状态：**已按确认的网页整表保存方案在本地实现；尚未部署或变更真实权限。**

## 1. 目标与范围

让普通管理员的个人访问令牌（PAT）可以修改一名低角色用户的排除渠道。行为与网页一致：提交最新的完整 `excluded_channel_ids`，数组里增加 ID 就是添加屏蔽，去掉 ID 就是移除屏蔽，空数组清空。

本次只包含：

- 新增管理许可 `admin_access_token.users_channel_exclusions` 和 PAT scope `user:channel_exclusions_write`，默认关闭。
- 新增单用户保存接口，复用网页现有的参数上限、角色限制、关系表、用户投影、缓存发布和审计。
- Root 权限编辑器及 PAT 签发目录展示新权限，补充调用文档和七语言文案。

不包含增量 PATCH、独立读取接口、批量用户修改、渠道创建/编辑、普通 `sk-...` AI API key 管理能力、新表/新列/新系统设置。旧 `user:group_ratios_write`、`user:write` 和 `channels_owned` 不自动获得此能力。

## 2. Existing Logic and Related-Path Findings

| 入口 | 已验证现状与方案关系 |
| --- | --- |
| `router/api-router.go:207-224` | 用户管理组已有 `AdminAuth()` 和 `AdminMenuUsersView`。 |
| `controller/user.go:889-1017` | 网页修改排除字段要求目标角色低于操作者，并要求 `ChannelRead` 与 `AdminMenuChannelsView`。 |
| `controller/admin_token_user.go:23-80` | PAT 使用独立白名单；当前 `PUT /api/user/` 仅允许 `id/group_ratios`，不能提交排除字段。 |
| `service/admin_access_token.go:34-70`、`middleware/access_token_routes.go:284-302` | 管理 PAT 的路由固定绑定一个模块和一个 scope；现有用户 PUT 已绑定专属倍率，因此新能力使用独立路由，不在中间件读取正文判断权限。 |
| `middleware/admin_access_token.go` | 当前账号、Root 管理许可和菜单权限从主库限时读取；菜单是账号前置条件，非菜单动作通常还需 PAT scope。 |
| `service/authz/resources_admin_access_token.go`、`service/access_token_scope.go` | Root 权限目录和 PAT scope 目录由后端生成；新增项不会自动授予已有令牌。 |
| `model/user_channel_exclusion.go` | 最多 256 个正整数 ID、去重排序；`ReplaceUserChannelExclusions` 在事务内锁渠道和用户，剔除已删除渠道，同时维护权威关系。 |
| `controller/user.go:1061-1163`、`model/user_cache.go` | 网页同事务写关系和 `users.excluded_channel_ids`，增加 `profile_version`，提交后发布缓存并保留余额增量；不增加 `auth_version`。 |
| `model/user_channel_exclusion_cleanup.go` | 渠道删除通过现有锁顺序和持久清理队列维护关系、投影及缓存。 |
| `controller/user_channel_exclusion_test.go`、`user_channel_exclusion_integration_test.go` | 已有参数、实际选路、全部排除、缓存和清理 fixture，可用于验证 PAT 保存后的真实效果。 |

现有精确用户查询不返回排除列表，本次不扩大 `user:read` 响应。调用方按网页方式提交目标完整集合，并从写响应确认实际保存值。

## 3. 权限模型

| 层级 | 键 | 含义 |
| --- | --- | --- |
| Root 对管理员的管理许可 | `admin_access_token.users_channel_exclusions` | 允许修改用户排除渠道 |
| PAT scope | `user:channel_exclusions_write` | 保存一名用户的完整排除渠道列表 |

每次调用要求：

```text
启用的普通管理员
∩ admin_access_token.use
∩ admin_access_token.users_channel_exclusions
∩ 用户菜单权限
∩ 渠道菜单权限
∩ 当前账号 ChannelRead
∩ PAT user:channel_exclusions_write
∩ 目标用户角色低于操作者
```

`ChannelRead` 和菜单是当前账号前置权限，使用本次主库实时授权结果检查；不能回退到可能滞后的 Casbin 快照。本接口执行用户策略写入，不开放渠道列表/编辑，因此不额外要求 `channel:read` PAT scope，也不要求 `channels_owned`。

新许可默认 false，不加入角色基线。已有 PAT 不自动增加 scope，需在现有网页流程中显式编辑或重新签发，仍遵守最长 30 天、签发验证、撤销和到期规则。Root PAT、历史无 scope 管理令牌继续拒绝。

授权后的业务调用无需 Cookie 或逐次 `X-Security-Proof`；Root 授权和 PAT 签发仍走现有安全验证。关闭总开关、撤销分项/渠道权限/scope 后，新请求按现有边界拒绝。

## 4. API 契约

新增：

```http
PUT /api/user/:id/channel-exclusions
Authorization: Bearer <普通管理员 PAT>
Content-Type: application/json
```

路径 `:id` 是必须为正整数的目标用户 ID。正文与网页字段一致，且只允许此字段：

```json
{"excluded_channel_ids":[12,35]}
```

- 全量替换：增加 ID 即添加屏蔽，去掉 ID 即移除屏蔽，`[]` 清空。
- 重复 ID 去重排序；缺省、`null`、字符串、浮点数、0、负数、超过 256 项、非法/重复 JSON 键、额外字段和 query 均拒绝。
- 已不存在的渠道 ID 按网页规则剔除并返回，不重新创建关系。
- 请求体沿用管理 PAT 的 2 MiB 上限及排除字段 8192 字节解析上限。
- 不要求先调用用户查询，不需要 `user:read`。

成功响应：

```json
{
  "success": true,
  "message": "",
  "data": {
    "id": 123,
    "excluded_channel_ids": [12,35],
    "removed_excluded_channel_ids": [99]
  }
}
```

`excluded_channel_ids` 是实际保存的完整集合，`removed_excluded_channel_ids` 是因渠道不存在而剔除的 ID，无剔除时返回空数组。响应不包含完整用户或渠道敏感信息。

重复提交同一集合得到相同最终状态；并发保存沿用网页的最后提交覆盖语义，不新增版本号或幂等存储。

失败处理：凭据失效 401；权限或目标角色不足 403；参数错误 HTTP 200 + `success:false`；目标不存在沿用现有目标缺失错误；数据库异常记录内部日志并返回脱敏错误。数据库提交后缓存发布失败返回 `success:false, committed:true`，不能按未保存处理，可按相同完整集合重试或通过网页核对。

## 5. 数据流与存储

1. 现有 PAT 身份、有效期、路由 scope、管理模块和菜单中间件先校验。
2. 新 handler 解析一个用户 ID 和有界 JSON，检查当前账号渠道菜单及 `ChannelRead`。
3. 模型事务复用 `ReplaceUserChannelExclusions` 的渠道→用户锁顺序，复核目标存在且角色低于操作者。
4. 同事务写 `user_channel_exclusions`、`users.excluded_channel_ids` 和 `profile_version`，不改其他用户字段或 `auth_version`。
5. 提交后调用 `PublishUserAuthCache`，保留缓存余额及版本栅栏，再返回实际集合；记录前后排除字段审计。
6. 后续 AI 请求继续通过现有 TokenAuth 和 `UserBase.WriteContext` 使用排除策略，不新增 relay 鉴权分支。

无新增表、列、索引、DDL 或系统配置。复用 `casbin_rule`、`user_access_tokens`、`users`、`channels`、`user_channel_exclusions` 和现有 Redis key。单请求最多一名用户、256 个渠道 ID，无全表扫描或分页。

## 6. 前端、文档与审计

- Root 权限编辑器继续由 catalog 驱动，复用现有 Checkbox、保存及安全验证。
- PAT catalog 仅在当前账号满足新管理许可及用户/渠道前置权限时允许签发新 scope；旧令牌字典可正常回显。
- 新文案覆盖 en、zh、zh-TW、fr、ru、ja、vi，并登记 `web/src/i18n/static-keys.ts`；不改五个 upstream-owned `web/src/lib` 文件，不改网页用户编辑抽屉。
- 更新 `docs/admin-token-robot-api.md` 的授权和 curl 示例。实施后同步本设计、`admin-token-exact-user-management.md`、`admin-token-management-permissions.md`、`user-channel-exclusions.md` 的旧边界。
- 业务审计记录目标用户和前后 `channel_exclusions`；访问审计沿用 token_ref、模块和拒绝原因。不记录 PAT、Cookie、完整请求体或渠道凭据，不伪造逐次 MFA。

按 OWASP ASVS 功能/对象/字段级授权、Authentication 和 Session Management Cheat Sheets 复核逐请求授权、目标角色、最小 scope、有限有效期、即时撤权和审计脱敏。

## 7. Main Chain Impact

新增鉴权、JSON 解析、数据库事务和缓存发布仅发生在管理 API。Relay 仍使用现有排除解析与过滤，不新增每请求 DB/Redis 调用、锁、goroutine 或外部调用；30k/100k+ RPM 的热路径代码增量为 **0**，这不是压测结论。新许可和 scope 默认关闭，可即时撤权。

共享资源复核：`users`/`channels` 仅单用户、最多 256 ID 的短事务，沿用现有锁顺序，不持锁等待 Redis；`user_channel_exclusions` 与投影同事务；`user:{id}` 复用版本化发布且不 DEL hash、不覆盖 Quota；`casbin_rule` 和 PAT 表不进入 AI key 热路径；不新增 worker、文件或 Redis namespace。

## 8. 测试与验收

先写测试再实现，优先扩展现有文件：

- 新许可默认拒绝；总开关、新分项、两个菜单、`ChannelRead`、PAT scope 分别缺失均拒绝且无副作用。
- 仅 Bearer、无 Cookie/proof 时成功；不需要 `user:read`、`channel:read` scope 或 `channels_owned`，且不因此开放其他接口。
- Root/历史/普通用户/过期/撤销/长期 PAT 拒绝；主库即时撤权；目标同级、高角色、已删除、不存在拒绝。
- 0/1/256/257 项、清空、重复 ID、缺省/null/错误类型/0/负数、额外字段/query、重复 JSON 键、多段 JSON、超限正文。
- 已删除渠道剔除、关系与投影一致、其他字段和其他用户不变、`profile_version` 增加而 `auth_version`/余额/会话不变。
- 并发保存、渠道删除竞争、事务回滚、缓存保留 Quota 和版本栅栏、发布失败 `committed:true`；审计无敏感内容。
- 真实路由完成 Root 授权→管理员签发 scope→仅 Bearer 保存→数据/缓存核验。
- 用鉴权 mock 和真实 API token 验证添加屏蔽后命中备用渠道、全部屏蔽无候选且不上游/不计费、移除后恢复；覆盖 JSON 和流式。
- 回归网页更新、专属倍率 PAT、其他限定用户 PAT、渠道 proof；运行相关 Go 测试、`go test ./...`、`go build ./...`，前端 Vitest、typecheck、lint、build 和七语言检查。

事务、锁、回滚、缓存和 HTTP 集成在隔离真实 MySQL、PostgreSQL、Redis 上验证，SQLite 只作补充。无 schema 变化，不虚构迁移结果；按 `docs/production-environment.md` 和 `docs/release-checklist.md` 记录版本、命令、结果和未执行项，不连接生产或真实付费上游。

## 9. 实施文件与已确认简化决策

- 权限/目录：`service/authz/resources_admin_access_token.go`、`service/access_token_scope.go`、`service/admin_access_token.go`。
- 鉴权/路由：`middleware/admin_access_token.go`、`middleware/access_token_routes.go`、`router/api-router.go`。
- 业务：`controller/admin_token_user.go`、`model/user_channel_exclusion.go` 及就近测试；不重写网页通用更新。
- 前端文案/测试及上述文档。

已确认：使用独立 `PUT /api/user/:id/channel-exclusions` 避免与专属倍率 scope 冲突；采用网页同样的完整数组保存来实现添加、移除和清空，不做增量 PATCH、复杂 diff 响应或额外读取接口。
