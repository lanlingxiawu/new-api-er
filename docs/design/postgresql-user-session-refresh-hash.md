# DEF-11 PostgreSQL 用户会话 RefreshHash 修复与压力验收设计

状态：已实施并完成本机分层验收（2026-12-20；DEF-11 已关闭，容量/环境受阻与既有共享缺陷单列）
日期：2026-12-19（2026-12-20 更新实测结果）

## 1. 目标与范围

修复 DEF-11：PostgreSQL 下用户会话刷新竞争、刷新撤销失败，避免候选与官方 `upstream/main` 的认证行为差异。用户已明确：其余与官方 main 一致的问题本轮允许放行，但 DEF-11 必须修复，且最后必须执行压力测试。

范围仅包括：

- `model/user_session.go` 的读取归一化及 fork 专属回归测试。
- MySQL、PostgreSQL、SQLite 的会话刷新、竞争、撤销与迁移回归。
- 修复后候选二进制的混合负载压力测试、账务和资源收敛核验。
- 更新 `docs/design/release-validation-kimi-20261218-r2.md` 的 DEF-11 与压力测试结论。

不改变 RefreshHash 的 `CHAR(64)` schema、HMAC 生成、刷新宽限期、重放撤销、缓存版本或 API 合同，不修改其他 DEF 项。

## 2. Existing Logic and Related-Path Findings

### 2.1 已验证的根因

- `model/user_session.go:49` 将 `RefreshHash` 定义为 `char(64)`；`PreviousRefreshHash` 为 `varchar(64)`。
- PostgreSQL `CHAR(n)` 读取时会在短值后补空格。当前 `AfterFind`（`model/user_session.go:66-69`）只执行 `strings.TrimSpace(session.PreviousRefreshHash)`，没有清理 `session.RefreshHash`。
- `RotateUserSessionRefresh`（`model/user_session.go:474-565`）从数据库读取会话后用 `hmac.Equal` 比较当前摘要。短测试值在 PostgreSQL 中被补到 64 字节，导致当前摘要不匹配并返回 `ErrUserSessionRefreshInvalid`。
- `RevokeUserSessionByRefreshHash`（`model/user_session.go:623` 起）使用相同的当前摘要比较，因此正确摘要也无法撤销。
- 官方 main 的 PostgreSQL 同两项测试通过，候选 PostgreSQL 持续失败；候选 MySQL model 全量通过。这是分支独有的读取归一化缺陷，不是数据库迁移或官方协议差异。
- 现有 `model/user_session_refresh_hash_migration_test.go` 已覆盖真实 64 字节 HMAC、fresh/char/varchar、二次 AutoMigrate 无 DDL，但短值补空格路径仍需要独立回归锁定。上游 `model/user_session_test.go` 保持字节不变，新测试放入 fork 专属文件。

### 2.2 相关生命周期与调用方

- 刷新：数据库读取 → 当前/上一摘要比较 → CAS 更新 → 缓存发布 → 重放检测。
- 撤销：数据库行锁读取 → 当前/上一摘要比较 → deny fence → 状态更新 → 缓存墓碑。
- 缓存读取不保存明文 refresh secret；本修复只改变 GORM 读取后的内存字符串，不写数据库、不改变缓存 schema。
- `AfterFind` 会覆盖所有 GORM 会话读取路径，因此无需在刷新、撤销、列表、缓存回源分别打补丁。
- PostgreSQL 对 `CHAR(n)` 的比较语义与 MySQL/SQLite 不同；`RefreshHash` 和 `PreviousRefreshHash` 都必须在读取后归一化，避免后续重放判断再次出现同类问题。

## 3. 修复方案

在 `UserSession.AfterFind` 中同时执行：

```go
session.RefreshHash = strings.TrimSpace(session.RefreshHash)
session.PreviousRefreshHash = strings.TrimSpace(session.PreviousRefreshHash)
```

选择该最小修复而非修改 schema 的原因：

- 保留现有 `CHAR(64)` 与历史 VARCHAR 兼容策略，避免新迁移和二次启动 DDL。
- 数据库中的原始值不变，仅消除驱动读取表示差异。
- HMAC 十六进制摘要没有语义空格，TrimSpace 不会改变有效凭据内容。
- 与官方 main 的认证行为重新一致，修复面小于各调用方分别处理。

## 4. 数据流、API 与数据模型

### 数据流

PostgreSQL 读取会话 → `AfterFind` 去除两个 hash 字段的驱动补空格 → 当前/上一摘要 HMAC 比较 → 原有 CAS、撤销和缓存流程。

### API 合同

无新增或变更 endpoint、请求/响应结构、权限 scope、配置项或环境变量。

### 数据模型与迁移

无表、列、索引、Scanner/Valuer 或 GORM tag 变更；不新增迁移。必须验证 fresh、CHAR、VARCHAR 三种历史结构和二次启动 0 DDL。

### 错误处理

保持 `ErrUserSessionRefreshInvalid`、`ErrUserSessionRefreshRace`、`ErrUserSessionRefreshReuse`、`ErrUserSessionInactive` 的既有语义。未知摘要不得撤销会话，宽限期重放与超期重放不得混淆。

## 5. 测试设计（先于实现）

新增 `model/user_session_refresh_hash_padding_test.go`，不修改上游测试：

1. 使用短于 64 字节的摘要创建会话，验证数据库读取后 `RefreshHash` 与输入完全一致。
2. 使用正确当前摘要刷新成功，旧摘要进入宽限期，下一摘要正确。
3. 使用正确的新摘要撤销成功；未知摘要不得撤销。
4. 验证已有上游 `TestRotateUserSessionRefreshRaceAndReuse` 与 `TestRevokeUserSessionByRefreshHashRequiresSecret` 在 PostgreSQL 恢复通过。
5. 运行现有 `TestUserSessionRefreshHashPreservationConfiguredDatabases`，覆盖 fresh/char/varchar 和二次 AutoMigrate 无 DDL。
6. 三库验证：真实 MySQL 8、PostgreSQL 18 跑 model 会话定向及 model 全包；SQLite 跑独立迁移与活进程 fresh/升级/二启 schema 比较。
7. 根 `go test -p=1 -count=1 ./...` 复跑，保留既有 `TestDistribute_NoAvailableChannel` 的 404/503 结果，不新增失败或超时。
8. 修复前新测试应在 PostgreSQL 失败，修复后必须通过；保存前后退出码，不用删除断言制造绿灯。

## 6. Main Chain Impact 与共享资源审计

- 修改位于 dashboard 会话模型读取钩子，不向 AI relay goroutine 注入同步 DB、Redis、网络或文件调用。
- 不新增 Redis key、DB 表、内存队列、连接池、worker 或 goroutine；复用既有 `user_sessions` 读取和缓存路径。
- 无中继热路径配置开关需求；行为仅修正数据库驱动表示归一化。
- 压测只使用独立 `kimi-reval-r2-*` 数据库、Redis、mock、容器/进程，不连接生产或共享开发库。

## 7. 全场景高压验证计划

目标不是单纯跑出高 RPS，而是证明候选在并发、协议差异、上游退化、局部依赖故障和进程生命周期下仍保持响应合同、计费、会话与资源回收正确。每层失败先归因并保留，不用后续高吞吐抵消功能失败。

### 7.1 隔离环境、校准与固定门槛

使用修复后重新构建的候选二进制、独立 MySQL 8 + PostgreSQL 18 + Redis 8、近零延迟鉴权 mock、独立压测进程。官方 main 使用同版本 mock 和等价配置做关键场景对照。

- 先直压 mock 校准，网关目标吞吐不得超过校准值的 1/3；压测端和 mock 均不足时记环境受阻，不把降低目标后的结果写成通过。
- 预热至少 200 个真实业务请求，确认鉴权、定价、上游响应、落库和七账本后再计时。
- 基线：30,000 RPM（500 RPS）持续 10 分钟；目标：100,000 RPM（约 1,667 RPS）持续 5 分钟。官方 main 运行 30,000 RPM 同场景基线用于行为与吞吐对照。
- 非注入错误率 `<0.1%`；近零延迟场景 p99 `<2s`；慢上游场景单独记录，不与近零延迟样本混合计算门槛。
- 每场景必须有 request_id、上游次数、客户端状态/事件、usage、钱包/令牌/渠道/日志/成本证据；聚合 RPS 不能替代场景断言。
- 压测后异步队列在 120 秒内收敛；请求体临时文件和 drain in-flight 为 0；无遗留预扣、重复日志、跨用户/令牌串账或新增负额度（用户已批准与 main 一致的 DEF-03 单独计量）。
- RSS/句柄在预热后不得持续单调增长，最终分别不超过基线 +25%/+10%；DB 连接峰值低于应用池上限 80%，不得出现 Error 1040、连接耗尽或 goroutine 无界增长。

### 7.2 阶段 A：高压前的单场景正确性矩阵

先以单条和小并发（1x/8x）逐项验证，再允许进入全量混跑：

1. **协议与计费**：OpenAI Chat/Responses/Responses WS、Claude、Gemini、跨协议转换、固定价/按 token/免费分组；独立公式复算输入、输出、缓存、推理和工具费。
2. **会话与权限**：同一用户 64 路刷新竞争只接受一个下一代摘要；旧摘要宽限期、超期重放、撤销、未知摘要、删除用户和只读角色均符合合同，不出现死锁或误撤销。
3. **上游正常与异常**：正常、零/缺失/大缓存 usage、429/500/503、空体、坏 JSON、截断、RST、Challenge、安全拦截、协议内 error。
4. **重试与分组**：`status_code_mapping` 500→503、RetryTimes=1 切渠道、多密钥失败恢复、A→B 倍率补扣、余额不足完整回滚、`group_retry_guard`。
5. **流式生命周期**：慢 TTFB PING、客户端上传 abort、流式断连、2.5s 晚到尾帧、>5s 截断、500ms 短窗、64 帧/2MiB 上限、stream usage 开/关双态。
6. **请求体与压缩**：小体内存直通、超阈值 JSON、多轮大 Base64、gzip/br/zstd 合法与超限 413、缓存预算耗尽 503、重试重放 SHA256 一致。
7. **资金与配置**：订阅/钱包优先级、在途改价快照、两阶段局部失败、超时 refund/input/charge、违规扣费、低余额锁存；DEF-03 作为已批准与 main 一致的独立对照，不混入其他账务期望。
8. **后台与可观测性**：财务墓碑防回插、错误日志续传、渠道删除排除清理 CAS/profile_version、perf_metrics 热数据/DB 对账、导出和清理终态。

### 7.3 阶段 B：全维度并发混跑

30,000 RPM 下按以下比例同时执行，100,000 RPM 保持相同语义并提高 worker 数；每项使用独立场景 ID 和账本窗口：

| 占比 | 场景 |
| ---: | --- |
| 35% | 短小 Chat JSON，多用户/令牌、不同 User-Agent、显式零值 |
| 20% | Chat SSE，完整消费、缓存/推理 usage、长连接复用 |
| 5% | Responses JSON/SSE 与 Responses WS 多轮 |
| 5% | Claude JSON/SSE、缓存 5m/1h、thinking/beta |
| 5% | Gemini JSON/SSE、安全/结构化/grounding 参数 |
| 5% | Claude↔OpenAI Responses、Gemini→OpenAI 等跨协议 |
| 5% | 大 JSON、多轮大 Base64、389k cached tokens、gzip/br/zstd |
| 5% | 慢 TTFB PING、500 帧长流、2.5s/>5s 尾帧和断连 |
| 2% | 重试切渠道/切倍率、多密钥、group guard |
| 2% | 我方超时 refund/input/charge、非流转流 |
| 2% | 客户端上传/流式 abort、64 帧/2MiB 截断 |
| 2% | 空体/坏 JSON/RST/Challenge/协议 error/非法参数 |
| 2% | 压缩合法与超限、体缓存预算压力 |
| 2% | 会话刷新/撤销/重放、PAT/API Key 隔离与离线对账 |
| 1% | 后台导出、清理、财务墓碑、perf_metrics 高频查询 |

混跑期间穿插在途改价、配置热更新、只读/普通/Root 多视角日志查询和第二 token 越权检查。每个场景独立断言上游次数、响应事件、usage 和七账本，不只检查总 RPS。

### 7.4 阶段 C：依赖故障与恢复

在持续负载下分别注入并恢复：

- Redis 超时/不可用：限流按既有策略降级内存，主链不阻塞；恢复后无重复扣费。
- 主库/日志库瞬断、只读、提交回包丢失：验证明确失败与未知结果边界、恢复队列幂等，不盲重扣。
- 两阶段资金失败：令牌成功/资金失败全回滚；资金已提交/令牌失败标 partial，绝不误退已提交资金。
- 上游慢头、停流、EOF/RST、429/5xx 和 Challenge：重试预算、渠道切换、错误脱敏及零交付退款符合各自合同。
- 体缓存预算耗尽、排空槽位满额：快速 503/跳过，不阻塞同池短请求，恢复后预算归零。
- 后台批刷积压、导出超时缩窗、清理中断续传：迟到数据可补偿，墓碑防回插，重复执行幂等。

### 7.5 阶段 D：带负载关停与重启

在 30,000 RPM 混合流量下分别发送 SIGTERM/SIGINT：停止接流量 → 在途请求排空 → 批量结算/日志刷盘 → 原库原缓存重启。核验无遗留预扣、无重复扣款/退款、无孤儿日志；重启后新请求成功，perf_metrics 已落库数据可查询，当前 bucket 丢失仍按 DEF-12 单独记录，不隐瞒。

### 7.6 结果判定与证据

- 每阶段输出场景级通过/失败、实际 RPS、p50/p95/p99、TTFB、状态码、上游次数、错误分类、DB 连接、RSS/句柄/goroutine、队列和临时文件时序。
- 官方 main 同现缺陷单列，候选不得新增差异；DEF-03/05/06/12/14/15 按用户批准的 main 一致边界记录，不能从原始证据中删除。
- 任何未解释的金额差异、会话绕过、跨 token 泄露、临时文件/连接/goroutine 泄漏或新增协议失败均阻断放行。
- 结果只代表本机短时容量，不外推为生产 30k/100k RPM 认证；生产规格持续压测仍单独保留。
- 删除全部 `kimi-reval-r2-*` 容器、网络、卷、临时缓存与测试进程，验证 0 残留后更新 R2 报告。

## 8. 验收交付

- 最小源码修复与 fork 回归测试。
- 三库、全量 Go、前端及独立模块受影响门禁结果。
- 新候选二进制 SHA256 与官方 main 对照结果。
- 压力测试原始报告、资源时序、七账本和清理证据。
- 更新 R2 报告：DEF-11 修复结果、压力测试结论及剩余与 main 一致的放行边界。

## 9. 实施与验收结果（2026-12-20）

### 9.1 DEF-11 修复与回归

- 实现：`model/user_session.go` 的 `AfterFind` 同时对 `RefreshHash` 与 `PreviousRefreshHash` 执行 `strings.TrimSpace`；未改 schema、HMAC、宽限期、重放撤销、缓存或 API 合同。
- 回归：新增 fork 专属 `model/user_session_refresh_hash_padding_test.go`（含修复前失败/修复后通过记录）；真实 PostgreSQL 定向 3 项通过（`regression/def11-postgres-after-fix.json`），PostgreSQL/MySQL 全量 model 通过（`def11-postgres-model-full.json`、`def11-mysql-model-full.json`），SQLite 活进程会话/迁移矩阵通过（`def11-sqlite-live-matrix.json`、`def11-session-migration-matrix.json`）；官方 main PostgreSQL 相同两项通过（`regression/official-postgres-session.json`）；根 `go test ./...` 仅剩既有 `TestDistribute_NoAvailableChannel` 与 `TestUpdateUserChannelExclusionsPersistsCompleteList` 失败（`regression/def11-root-go-test-all.log`）。
- 新候选二进制：Windows SHA256 `e2077538028c4369a03c67a2a92bc23233876ef185f2f71e4909165b1b7faffb`；Linux SHA256 `bff1b38acd52c6ac1c0d7a836ece7c042c9a7f0a8114a4c35762310412ed0936`；见 `candidate-build-manifest.json`。

### 9.2 分层验收摘要

- **Phase A/B 单场景与混合正确性**：`phase-ab-results.json` 38/39（仅已知 DEF-05 `B-response-failed-zero-disabled` 失败），`phase-ab-remaining-results.json` 24/24；会话活矩阵 12/15（3 项为已知 DEF-15：旧 access 仍有效、删除用户登录仍 200、只读管理员管理端点仍 200）；令牌对账 7/7、后台可观测 6/6、重试守卫通过、渠道日限额 3/3、体缓存预算 503 与归零通过、Phase C 协议/账本矩阵 13/13。
- **短混跑**：100 RPS×30s，3,000/3,000 成功，近零延迟 p50 4.1ms/p95 11.5ms/p99 414.7ms，五账本 15,918,295 一致；实际 92.4 RPS 未达 98% 吞吐判据，记录为未通过而不是掩盖。
- **候选 30,000 RPM 基线**：500 RPS×600s，240,525 请求/240,493 成功，32 个非注入 500 全在 `multikey_failover`；实际 397.5 RPS，p50 2,602.9ms/p95 4,528.8ms/p99 8,063.3ms；收敛 15.55s，五账本 984,369,551 与 222,321 条日志/成本完全一致；吞吐、p99、goroutine 回收 +25% 及 sidecar 1 项未通过。主机 8 物理核在 750KB/700KB 大请求体场景（约占 3% 权重）被 CPU 占满（网关 CPU 约 700%+），属容量受阻。
- **官方 main 30,000 RPM 对照**：首次默认性能监控开启产生 129,578 个 503（43.95%）；关闭后第二次 204,457 请求/200,910 成功/3,547 失败（1.91%，含 `late25` 3,132 与 `multikey_failover` 415），实际 337.3 RPS，p50 3,298.4ms/p95 5,538.5ms/p99 8,072.5ms；120s 时日志尚未收敛（最终窗口 169,570 条/738,017,046 对钱包 837,255,593），官方 main 不提供 pipeline 诊断端点；性能/错误率/延迟/账本均失败，作为上游容量对照保留。
- **候选 100,000 RPM 目标（1,667 RPS×300s，3,000 workers）**：`target_candidate-result.json` 203,612 请求/127,265 成功/76,347 失败（非注入失败 70,067/184,914 = 37.89%，含大量 Windows 客户端 dial conn refused、超时和 500）；实际 643.1 RPS，近零延迟 p50 3,910.7ms/p95 9,460.5ms/p99 16,365.2ms，收敛 15.73s，五账本 527,518,739/117,031 条仍一致，但 MySQL 连接上限错误增量 223、资源/场景确定性/sidecar 判据失败。按设计记录为本机容量/驱动受阻且未通过，不降低目标、不写成通过。
- **Phase C 依赖故障与恢复**：`phase-c-fault-results.json` 10 项 9 通过（Redis 不可用降级恢复、MySQL 停止/只读/连接终止与恢复队列、PG 停止/只读日志回放、上游超时/空体/Challenge/重试/截断、体缓存预算耗尽、导出范围/超时）。失败项为 Redis 进程 pause（TCP 可连不响应）导致候选 dashboard/relay 12–13s 超时；官方 main 同条件请求也 >15s 超时（`phase-c-redis-pause-main-comparison.json`），记既有共享超时缺陷。两阶段故障注入 6/6（令牌预扣后资金失败完整回滚、资金提交后令牌失败 `partial` 且不退已提交资金），清理中断续传 4/4（200 条旧错误日志中断后 lease 过期 failed→resume 成功，type=2 账本不变）。
- **Phase D 带负载优雅关停**：`phase-d-graceful-results.json` 2/2 通过。Windows CTRL_BREAK（Go SIGINT）在 500 RPS 混合流下预热 2,003 笔全部 200（实际 499.4 RPS），在途 89 笔全部完成，停止接流量期间无 5xx，重启后 1,501 笔全部 200，五账本 5,377 笔/657,824 一致，收敛 17.0s；Linux 同源二进制容器真实 SIGTERM 预热 1,824 笔全部 200（454.8 RPS），在途 109 笔全部完成，退出码 0，重启后 1,486 笔全部 200，五账本 4,106 笔/502,609 一致，收敛 19.47s；临时/恢复文件 0，`perf_metrics` 已落库 151 行重启后可查，当前 bucket 丢失继续按 DEF-12 单列。

### 9.3 结论与放行边界

- DEF-11 修复关闭；本机分层正确性、故障恢复与关停账务除 Redis pause 共享超时及既有 DEF-05/15 等失败外均有实测证据。
- 本机 30,000 RPM 与 100,000 RPM 压力门槛未通过（候选 500 RPS 实际 397.5，目标受阻；主因 8 物理核容量/大请求体场景，非放宽判据），不将本机结果外推为生产认证。
- 其余与官方 main 一致的问题（DEF-03/05/06/12/14/15、Realtime/E9、前端门禁等）保持原 R2 报告结论；生产 schema/TLS/CDN/node-pool/外部支付/OAuth/Passkey 仍未执行。
- 已清理全部 `kimi-reval-r2-*` 容器/网络/卷/临时缓存/测试进程并验证 0 残留（`cleanup-result.json`、`owned-processes-after-cleanup.json`、`final-cleanup-verification.json`），随后更新 R2 报告。
