# 价格巡检：动态价格对比、亏损检测统一与遗留逻辑清理

状态：已完成实施，相关前后端测试、类型检查、lint 与生产构建通过；未执行真实数据库/浏览器/压测限制见 §9。
日期：2026-12-17。

## 1. 目标与范围

解决“动态计费与跨模式对比盲区 + 误导性标红 + 无明确编辑自动标脏”导致的价格误改与亏损漏报问题，同时收口四套分散的比对实现并清理已无消费方的历史遗留代码。

本次交付包含两大块、共六项相互配合的改动：

1. **统一比对与亏损检测核心**：把 `markPriceMonitorDifferences`、`priceMonitorSourceAbovePlatform`、`priceMonitorComparableDimensions`、`priceMonitorDraftViolations` 收敛到同一套标准化报价模型与比对核心，消除四处口径分裂。
2. **补齐静态亏损盲区**：
   - 支持静态按次表达式 `tier(name, fixed(amount))`（含内置与改价弹窗转换产物），与 `per_request` 双向等价对比和亏损检测；
   - 支持跨模式（`per_token` ↔ 多档 `tiered_expr`）与跨阈值阶梯的并集比对、高于平台判定和亏损检测；
   - 平台价为 `0` 且渠道实际成本 `> 0` 时明确报亏损（不再因除零跳过）；
   - **同价但倍率倒挂**（列表价相同，但平台最低分组倍率低于渠道上游倍率或配置成本系数）不再被 `buildPriceMonitorMatrix` 提前过滤，完整进入 `loss_risk`；
   - `configured` 成本系数亏损判定与价格可比性解耦，动态模型同样检查。
3. **补齐动态计费的成本对比与场景试算**：
   - 新增管理侧动态包络与时段分支分析（`pkg/billingexpr`，不触碰 relay 编译缓存与执行路径）：
     - 平台动态（含请求/时间折扣倍率或条件分支）vs 渠道静态：按平台最低折后价/最便宜分支与渠道实际成本对比，直接报出具体亏损分支或倍率（如 `off_peak`、`×0.5`）；
     - 平台静态 vs 渠道动态：按渠道最高加价/峰值分支与平台最低售价对比，直接报出亏损；
     - 双方均为纯时间条件动态表达式（如 DeepSeek 忙/闲时）：提取双方 AST 时间边界点，在同一时刻 `t` 下成对比较，避免拿平台闲时去比渠道忙时的误报；
     - 其余无法静态穷举的动态分支保留 `scenario_only` 与未知覆盖风险，绝不把“未算出亏损”宣称为全场景安全。
   - 场景试算接口 `/api/price_monitor/evaluate` 补充平台最低售价系数、渠道上游倍率与该场景真实亏损标记，放开已报分项价的 `per_token` 场景求值，并持久化内部 `source_expressions` 以避免服务重启后远端表达式丢失。
4. **修复管理页与公开分享页的展示误导**：
   - 动态对比（`scenario_only`）不再把固定阶梯或价格行整格标红，也不显示“与平台相同”；真实检出的动态亏损通过亏损明细徽标（含场景/倍率标签）准确标出；
   - 管理页顶部统计补齐 `needs_review`（需场景复核）计数；
   - 公开分享页补齐 `needs_review` 筛选与 `scenario_only`/`partial` 状态标签，仍保持严格脱敏（不泄露成本系数、上游倍率、亏损明细与原始条件表达式）。
5. **改价弹窗防误改**：
   - 动态模型打开弹窗时，在编辑区上方只读展示当前生效的阶梯价格与请求/时间条件倍率（明确固定 USD 单位及 `< 1` 为折扣），静态参考来源仅标注为参考与试算输入；
   - 保留打开时对旧倍率模型的只读转换预览，但将“转换预览已生成”与“用户明确修改”分离：仅打开弹窗或等待自动转换完成不再标脏，不允许保存；批量模式下编辑模型 A 不得连带提交未编辑的模型 B。
6. **清理已废弃的历史遗留代码**：
   - 移除前端已零消费的 `PriceMonitorRepairFloor` 整套计算、存储与接口字段（`applyPriceMonitorRepairFloors` 等约 260 行后端代码及前端死类型）；
   - 移除已无线上调用方的旧扁平列表链路（`snapshot.Items`、`buildPriceMonitorItems`、`queryPriceMonitorSnapshot` 及 `runPriceMonitorCheck` 中多余的 `buildDifferences` 计算）。

不在本次范围内：

- 不新增自动改价、定时改价或官方价格自动跟随；
- 不修改 relay 主链、中间件、计费表达式执行引擎、token 归一化、分组倍率计算或结算扣费语义；
- 不宣称任意自定义动态表达式（如含 `param`/`header` 交叉组合、`image_count`、任务 `u()`）可静态证明全场景保本；
- 不在巡检改价弹窗内重新引入请求规则编辑或公式编辑器（完整规则编辑仍在“模型定价”页）。

## 2. Existing Logic and Related-Path Findings

以下结论均直接核对当前代码实现：

### 2.1 巡检抓取、快照与遗留链路
- `controller/price_monitor_task.go:256-263` 在每轮巡检中依次执行：
  1. `buildDifferences` + `buildPriceMonitorItems` 生成旧扁平 `snapshot.Items`；全仓库核查确认 `queryPriceMonitorSnapshot`（`controller/price_monitor.go:888`）已无任何路由或业务调用，仅剩单元测试。`GET /api/price_monitor/inconsistencies`（`router/price-monitor-router.go:15`）只返回分享摘要（含 `item_count`），不返回 `Items`。
  2. `buildPriceMonitorMatrix`（`controller/price_monitor.go:982-1052`）只保留 `cell.Different || priceMonitorCellNeedsReview(cell)` 的模型；**同价但倍率倒挂**的模型在此阶段已被直接丢弃，后续 `applyPriceMonitorLossVerdicts` 根本看不到这些模型。
  3. `applyPriceMonitorRepairFloors`（`controller/price_monitor_loss.go:503-582`）为旧版行内倍率改价弹窗计算 `RepairFloor`；全前端核查确认 `web/src/features/system-settings/` 仅在 `types.ts:134,176` 定义了类型，无任何页面读取 `repair_floor`。新版改价弹窗 `price-monitor-price-form.tsx` 已完全改走 `POST /api/price_monitor/preview_price`。
- `controller/price_monitor.go:126` 中 `PriceMonitorPriceCell.Expr` 标注为 `json:"-"`，不写入 `snapshot.json`。进程重启加载快照后，远端动态表达式 `source.Expr` 变为空串，导致 `controller/price_monitor_refresh.go:140-146` 无法重算、`controller/price_monitor_evaluate.go:113` 无法求值。

### 2.2 四套分散的比对与亏损判定
- **矩阵差异** `markPriceMonitorDifferences`（`controller/price_monitor.go:1278-1360`）：支持单档扁平化和 `billingexpr.CompareStandard` 区间并集比较；但任一侧 `Dynamic=true` 时虽设置 `ComparisonStatus="scenario_only"`，仍同时把 `Different` / `ModeDifferent` 设为 `true`。
- **高于平台** `priceMonitorSourceAbovePlatform`（`controller/price_monitor.go:692-761`）：使用 `CompareStandard` 比较表达式，但第 693 行要求 `platform.Mode == source.Mode`，无法比较“平台多档表达式 vs 渠道按量固定价”。
- **巡检亏损** `priceMonitorComparableDimensions` + `applyPriceMonitorLossVerdicts`（`controller/price_monitor_loss.go:132-277`）：
  - 未接入 `CompareStandard`，要求 `platform.Mode == source.Mode`、`len(Tiers)` 相等且每档条件完全一致；
  - 第 138 行跳过了 `*platformPrice <= 0`，平台 0 元免费配错时漏报亏损；
  - 第 258 行在 `!comparable` 时直接 `continue`，连只依赖 `context.Configured > context.SellFactor` 的 `configured` 亏损也一并跳过。
- **改价保存前预览** `priceMonitorDraftViolations`（`controller/price_monitor_pricing.go:132-186`）：已能把 `per_token` 升格到 `StandardAnalysis` 做跨模式跨边界比较，但同样不支持 `fixed()` 表达式与动态包络分析。

### 2.3 表达式分析与改价链路
- `pkg/billingexpr/standard.go:28` 的 `AnalyzeStandard` 仅接受纯 `len` 线性 token 表达式，拒绝：
  1. 静态按次表达式 `tier("request", fixed(0.05))`——而 `model/model_pricing_conversion.go:323-325` 在改价转换旧按次模型时正是生成该格式，`setting/billing_setting/builtin_billing.go:37-38` 也内置该格式，保存后即被判为 `Dynamic=true` 脱离监控；
  2. 请求/时间倍率后缀 `(<base>) * (cond ? m : 1)`（由 `web/src/features/pricing/lib/billing-expr.ts:651` 的 `combineBillingExpr` 生成）；
  3. 条件分支表达式（如 `setting/billing_setting/builtin_billing.go:8-35` 的 DeepSeek 忙/闲时定价）。
- `controller/price_monitor_evaluate.go:89-95, 155-234` 的场景试算仅返回原始列表 USD，未乘 `sellFactor` 与 `upstreamCostFactor`，且对含缓存/媒体 token 的 `per_token` 来源直接返回 `unknown`。
- `web/src/features/system-settings/models/price-monitor-panel.tsx:750-785` 渲染阶梯单元格时只看 `price.mode_different`，未排除 `comparison_status === 'scenario_only'`；`controller/price_monitor_page.go:63` 分享页存在同样问题，并用 `!price.different` 显示“与平台相同”，且缺少 `needs_review` 筛选。
- `web/src/features/system-settings/models/tiered-pricing-editor.tsx:1361-1419` 在 `pricingOnly` 下隐藏请求规则倍率；`price-monitor-price-form.tsx:431-529` 打开弹窗即自动转换旧模型并调用 `markDirty()`，导致未编辑模型进入 `changes`（对应旧测试 `price-monitor-price-form.test.tsx:513-559` 需要同步更新）。
- `web/src/features/pricing/components/dynamic-pricing-breakdown.tsx` 已能完整只读展示阶梯与条件倍率卡片，默认随系统货币换算；新增兼容的固定 USD 选项即可安全复用。

### 2.4 关联逻辑与影响面核查（防误伤清单）

已全量追踪本次拟改动符号的所有调用方与下游依赖，确认以下 7 处耦合点并制定防误伤约束：

1. **共享组件 `DynamicPricingBreakdown` 有 3 处其他线上调用方**：
   - `web/src/features/system-settings/models/model-pricing-panel.tsx:210`（模型定价页）
   - `web/src/features/pricing/components/model-details.tsx:1564`（公开定价详情页）
   - `web/src/features/usage-logs/components/log-detail-body.tsx:1728`（日志详情弹窗）
   - **约束**：仅增加可选属性 `currencyMode?: 'system' | 'usd'`，默认 `'system'` 完全保持原有逻辑与商店读取；实施后回归 `task-price-display.test.tsx` 等全部现有测试。
2. **`ratio_sync.go` 仍在使用 `buildDifferences`**：
   - `controller/ratio_sync.go:375` 仍调用 `buildDifferences` 做上游倍率同步对比。
   - **约束**：绝不删除或修改 `ratio_sync.go` 中的 `buildDifferences`；仅移除 `price_monitor_task.go:256` 对它的多余调用。
3. **`pkg/billingexpr/editor.go` 强依赖 `AnalyzeStandard` 的现有语义**：
   - `pkg/billingexpr/editor.go:100,116` 的 `appendBranches` 假设经 `AnalyzeStandard` 放行的 AST 必然为纯 `len` 二元条件，并做了直接类型断言。
   - **约束**：**不改动 `AnalyzeStandard` 与 `CompareStandard` 的任何行为**；新增 `AnalyzeFixedRequest` 与 `AnalyzeDynamicEnvelope` 独立落于 `pkg/billingexpr/envelope.go`，零影响模型定价编辑器与 `DescribeEditor`。
4. **静态 `fixed()` 归类为 `Mode="per_request"` + `BillingMode="tiered_expr"` 时的下游联动**：
   - `controller/price_monitor_pricing.go:139` 原本判断 `actualBillingMode() == priceMonitorModeRequest`，第 `299` 行对所有 `tiered_expr` 无条件计 `Unknown++`；统一走 `priceMonitorQuote` 后，静态 `fixed()` 按 `per_request` 比对且不存在 token 归一化歧义（不再误加无意义的 token 未知风险），同时保留 `BillingMode="tiered_expr"` 标识真实存储模式。
   - `controller/price_monitor_evaluate.go:74,220` 对静态 `fixed()` 不再因 `UsageSemantics == "claude"` 误判为语义未知（无 token 变量）。
   - `controller/price_monitor.go:537-551`（`channel_official` / `channel_models_dev`）依赖 `priceMonitorPriceCellsEqual`，同步接入统一规范化比较器，使 `ModelPrice` ↔ `fixed()`、按量 ↔ 多档表达式在渠道间对比也保持一致。
5. **就地重算 `recomputePriceMonitorRow`（`controller/price_monitor_refresh.go:167`）的残留状态清理**：
   - 现有 `resetPriceMonitorCellComparison` 仅清空 5 个 bool，未清空 `ComparisonStatus`、`ComparisonReason` 与 `Differences`，跨模式改价重算时可能残留旧 `Differences`。本次一并重置这三个字段；同时 `controller/price_monitor_channel_cost_http.go:94` 改成本系数后也会触发 `refreshPriceMonitorAfterChange` → `recomputePriceMonitorSnapshotInPlace`，移除 `RepairFloor` 后该链路仍正常重算 `loss_risk` 与统计计数。
6. **改价弹窗 `price-monitor-price-form.tsx` 分离转换基线后的内部状态联动**：
   - `runScenario`（第 614、626 行）：未编辑的转换模型不在 `changes` 中，仍通过 `candidate?.pricing ?? draft` 拿到转换后的表达式草稿，试算不受影响；
   - `batchAdjust`（第 913 行）：基于 `allChanges`（已转换的完整草稿）调整，调整后指纹偏离 `convertedBaselines` 即自动进入 `changes`，0% 无效调整不标脏；
   - **关键修复——“保留当前价格”（第 841 行）**：原代码在取消“恢复默认”时执行 `update(active, structuredClone(entry.configured))`；对已自动转换的旧模型，这会把草稿回退成无表达式的旧字段导致编辑器报错并误标脏。必须改为恢复 `structuredClone(convertedBaselines[active] ?? entry.configured)`；
   - `conversionProblems` 阻断保存的既有保护（第 574、1349 行）保持不变。
7. **渠道成本监控与分享页权限契约不受影响**：
   - `controller/channel_cost_monitor*.go`、`controller/price_monitor_channel_cost*.go`、`controller/price_monitor_sub2api.go` 均不修改；
   - `router/price-monitor-router.go` 全部路由及权限（含 `GET /api/price_monitor/inconsistencies`）保持不变，确保 `router/price_monitor_router_test.go` 与 `router/branch_audit_auth_test.go` 全部零回归；
   - 现有 `controller/price_monitor_branch_audit_test.go`、`price_monitor_apply_guard_test.go`、`price_monitor_page_test.go` 等依赖 `RepairFloor` 辅助函数构造测试夹具的用例，仅替换夹具并保留全部既有安全与业务断言（特别是锁定补全倍率计费口径、口令校验、脱敏与成本倍率核对）。

## 3. 核心设计方案

### 3.1 统一表达式分析（`pkg/billingexpr`，纯管理侧）

保持现有 `AnalyzeStandard`、`CompileFromCache`、`RunExpr*` 与 relay 执行语义完全不变；在 `pkg/billingexpr` 新增独立的管理侧分析入口（只解析 AST，**绝不写入 relay 全局编译缓存**，沿用 32 KiB / 4096 节点 / 深度 64 / 128 分支上限）：

1. **静态按次分析 `AnalyzeFixedRequest(source string) (float64, bool)`**：
   - 匹配 `tier(name, fixed(amount))`（允许 `v1:` 前缀，无 `image_count`、无条件分支、无乘数后缀），且 `amount >= 0` 有限。
   - 命中时在 `priceMonitorCell` 中归一化为 `Mode: "per_request", Price: &amount, Dynamic: false`，同时保留 `BillingMode: "tiered_expr"` 反映真实持久化模式。
2. **动态包络与分支分析 `AnalyzeDynamicEnvelope(source string) (*DynamicEnvelope, error)`**：
   支持两类生产常见结构（及其组合，叶子数上限 128）：
   - **结构 A：基准价 × 请求/时间倍率后缀** `(<base>) * (cond1 ? m1 : 1) * (cond2 ? m2 : 1) ...`
     - `<base>` 为合法 `StandardAnalysis` 或 `FixedRequest`；
     - 每个乘子由 `isRequestPriceMultiplier` 校验（条件仅含请求/时间探针 `param/header/hour/minute/weekday/month/day`，真分支为非负有限数 `m_i`，假分支为 `1`）；
     - 平台最低倍率下界 `MinMultiplier = ∏ min(m_i, 1)`，渠道最高倍率上界 `MaxMultiplier = ∏ max(m_i, 1)`；记录命中的倍率列表（如 `×0.5`）。
   - **结构 B：纯探针条件分支树** `cond ? exprA : exprB`
     - `cond` 仅引用探针与常量/比较/逻辑运算（不含 `p/c/cr/...` 价格项），每个叶子为 `StandardAnalysis` 或 `FixedRequest`（可继续挂倍率后缀）；
     - 产出分支集合 `Branches[]`，每支包含：`Name`（来自 `tier()` 标签或顺序号）、`Kind`（`token` / `request`）、`Standard` 或 `FixedPrice`、`MinMultiplier`、`MaxMultiplier`、以及是否 `TimeOnly`（整棵条件树仅含 `hour/minute/weekday/month/day`，不含 `param/header`）。
     - 若整棵树为 `TimeOnly`，额外提取 AST 中出现的有限时间边界采样点（覆盖命中的所有 `weekday`、`hour`、`minute`、`month`、`day` 与其邻域，最多 64 个确定性 UTC `time.Time` 采样点，每个采样点对应一条可复现的标签如 `Mon 09:00 Asia/Shanghai`）。
   - **不可解析 / 超限 / 含 `image_count` 或 `u()`**：返回不可分析，回退为 `dynamic_unknown`（保持原 `scenario_only` + 未知风险）。

### 3.2 统一报价规范化与单核比对（`controller/price_monitor_compare.go`）

引入唯一的报价规范化模型 `priceMonitorQuote` 和比对函数，替代分散在 4 处的重复实现：

| 类别 | 来源形态 | 静态差异 & 高于平台 | 亏损检测（巡检 + 预览共用） |
| --- | --- | --- | --- |
| **静态按量/标准阶梯** | `per_token`（含推导的 `cache_write_1h`）或 `!Dynamic` 的 `tiered_expr` | `CompareStandard` 区间并集逐维度比对；跨模式 (`per_token` ↔ 多档) 同样可比 | 逐区间、逐维度计算 `sell = platform * sellFactor`、`cost = source * upstreamCostFactor`；`platform == 0 && cost > 0` 直接记为亏损 |
| **静态按次** | `ModelPrice` 或 `tier(name, fixed(X))` | 直接比 `Price` | 直接比 `platformPrice * sellFactor < sourcePrice * upstreamCostFactor`（含 `platform == 0`） |
| **动态包络 vs 静态** | 一侧 `DynamicEnvelope`，另一侧静态同单位 | `ComparisonStatus = "scenario_only"`（不报静态价差、不标红价格行） | **必检确定性最坏亏损**：平台动态取各分支 × `MinMultiplier` 的最低售价对比静态渠道成本；渠道动态取各分支 × `MaxMultiplier` 的最高成本对比静态平台售价。命中即写入 `loss_kinds=["measured"]` 与带 `scenario` 标签（如 `off_peak` / `×0.5`）的 `loss_lines`；预览同时计 `Violations`（需 `ForceBelowFloor`）与 `Coverage.Unknown`（需 `AcknowledgeUnknown`） |
| **纯时间动态 vs 纯时间动态** | 双方均为 `TimeOnly` 的 `DynamicEnvelope` | `ComparisonStatus = "scenario_only"` | 合并双方提取的时间采样点，在**同一时刻 `t`** 分别求双方激活分支（及该时刻下的最低售价倍率/最高成本倍率），同单位逐区间比较；避免平台闲时比渠道忙时的误报。命中记入 `loss_lines`（附时刻/分支标签）；未穷举仍保留 `scenario_only` |
| **动态 vs 动态（含 `param`/`header`）或 `dynamic_unknown`** | 任意一侧不可建模或双方含请求参数规则 | `ComparisonStatus = "scenario_only"` | 若表达式文本完全相同且 `sellFactor < upstreamCostFactor`，记同式倒挂亏损；否则不猜测，保留 `scenario_only` + 未知风险 |

附加硬约束：

1. **防 JSON `+Inf` 崩溃**：当 `platformPrice == 0` 且 `cost > 0` 触发亏损时，`LossLines` 记录 `{Cost: cost, Sell: 0}`，`MeasuredFactor` 置 `nil`（不写 `math.Inf(1)`，避免 `common.Marshal` 失败）。
2. **`configured` 亏损与价格可比性解耦**：在 `applyPriceMonitorLossVerdicts` 中，只要渠道上下文有效且 `context.Configured > context.SellFactor`，无论该模型是静态、动态还是不可比，一律写入 `configured` 亏损（并填写 `SellFactor`、`ConfiguredFactor`）。
3. **同价倍率倒挂不再被过滤**：`buildPriceMonitorMatrix` 改为接收渠道亏损上下文（或在过滤矩阵行之前先执行 `applyPriceMonitorLossVerdicts`），只要模型满足 `hasDifference || hasNeedsReview || hasLoss` 即保留进 `MatrixItems`；`comparison="all"` 筛选同样包含 `len(cell.LossKinds) > 0` 的单元格。
4. **单档扁平化与实际模式**：`per_token` 与单档标准表达式继续互通等价；`per_request` 与静态 `fixed()` 互通等价；所有单元格保留 `BillingMode` 以区分真实存储模式。

### 3.3 场景试算增强（`controller/price_monitor_evaluate.go`）

- 对请求中的每个渠道 `source_key`，从当前快照与渠道分组上下文解析该渠道的 `sell_factor`（最低可达分组倍率）与 `upstream_factor`（上游分组倍率，缺失按 `1` 并在响应中标明 `upstream_factor_known: false`）。
- 在 `priceMonitorScenarioSide` 新增可选字段（兼容既有字段）：
  - `effective_amount_usd *float64`：渠道侧为 `amount_usd * upstream_factor`；
  - `platform_effective_usd *float64` / `draft_effective_usd *float64`：对应按该渠道 `sell_factor` 折算后的最低售价；
  - `sell_factor *float64`、`upstream_factor *float64`、`loss bool`（当 `draft_effective_usd < effective_amount_usd` 且存在显著差额时为 `true`）。
- 对于 `per_token` 来源单元格：当场景包含非零的缓存/图片/音频 token 时，若该来源单元格已显式报价对应分项（`cache_read`、`cache_write`、`image_input`、`audio_input`、`audio_output` 等）且语义明确（`openai` 下 `prompt_tokens` 减去已单列分项后非负，或 `claude` 下独立计数），按对应分项单价求值；若任一非零用量维度在来源缺少报价，继续返回 `unknown`，绝不把缺价当免费。
- **远端表达式磁盘持久化**：在 `PriceMonitorSnapshot` 新增内部字段 `SourceExpressions map[string]map[string]string`（仅写入主节点本地 `0600` 权限的 `snapshot.json`，`Load()` 时回填到各 `cell.Expr`）。`PriceMonitorPriceCell.Expr` 继续保持 `json:"-"`，**绝不序列化到管理查询或公开分享响应**。

### 3.4 管理页、统计卡片与公开分享页

- **矩阵单元格渲染**（[price-monitor-panel.tsx](file:///F:/code/new-api-er/web/src/features/system-settings/models/price-monitor-panel.tsx#L676-L800)）：
  - `PriceCellContent` 先判断 `const isScenarioOnly = price.comparison_status === 'scenario_only'`；为真时，所有价格行和阶梯卡片均使用中性样式（`rounded border p-2`、无 `bg-destructive`/`text-destructive`）。
  - `PriceCell` 下方保留 `Scenario comparison required` 徽标，并在存在 `loss_lines` 时展示 `Measured loss` 红色徽标及逐条亏损明细；若 `line.scenario` 非空，在明细名称中展示场景/倍率标签（如 `输入 (off_peak)` 或 `输入 (×0.5)`）。
- **统计卡片**（[price_monitor.go](file:///F:/code/new-api-er/controller/price_monitor.go#L654-L680)、[price-monitor-panel.tsx](file:///F:/code/new-api-er/web/src/features/system-settings/models/price-monitor-panel.tsx#L1464-L1574)）：
  - `PriceMonitorComparisonModelCounts` 新增 `NeedsReview int`（`json:"needs_review"`），顶部概览增加“需要场景对比”卡片，点击可快捷切换到 `needs_review` 筛选。
- **公开分享页**（[price_monitor_page.go](file:///F:/code/new-api-er/controller/price_monitor_page.go)）：
  - 快捷筛选新增 `needs_review`；
  - 单元格按 `comparison_status === 'scenario_only'` 禁用红色差异高亮，展示“需要场景对比”/“部分已对比”状态 pill；
  - “与平台相同”仅在 `comparison_status === 'equal'`（或旧快照无该字段且 `!different`）时展示；
  - `stripPriceMonitorPublicResult` 继续剥离 `loss_lines`、`sell_factor`、`measured_factor`、`configured_factor`、`upstream_factor`、`channel_id`，公开页仅保留脱敏后的 `loss_kinds` 徽标。

### 3.5 改价弹窗防误改（`price-monitor-price-form.tsx`）

1. **改价前展示当前动态规则**：
   - 当打开的模型处于动态表达式模式（存在请求/时间倍率后缀、条件分支或复杂规则）时，在编辑区之前渲染只读“当前生效计费规则”面板；
   - 复用 `DynamicPricingBreakdown`（`web/src/features/pricing/components/dynamic-pricing-breakdown.tsx`），为其新增可选属性 `currencyMode?: 'system' | 'usd'`（默认 `'system'` 保持现有使用方零变化），巡检弹窗显式传 `'usd'`；
   - 清楚列出阶梯单价、请求/时间条件及倍率（明确标注 `< 1` 为折扣），并提示“固定来源价仅作参考与试算，不代表所有请求的实际售价；未修改的请求/时间条件在保存时原样保留”。
   - 无法生成可靠业务卡片的复杂表达式沿用现有限制：保留原配置、阻止在巡检覆盖并引导前往模型定价页。
2. **仅打开弹窗不产生可提交变更**：
   - 保持打开弹窗时自动静默转换旧倍率模型用于可视化预览（不恢复旧计费方式切换），但新增 `convertedBaselines: Record<string, PricingValues>` 记录每个模型转换完成后的基线草稿，自动转换不再调用 `markDirty()`；
   - `changes` 过滤条件改为：仅当某模型满足「`resetModels.has(model)`」或「当前草稿指纹 ≠（若有转换基线则取 `convertedBaselines[model]`，否则取 `model.configured`）」时，才进入待提交 `changes`；
   - 仅打开弹窗等待自动转换完成时，`changes` 为空、保存按钮禁用；批量弹窗只改模型 A 时，模型 B 不会搭车提交；只有用户实际编辑某字段、显式点击恢复默认或执行批量调整才会产生对应模型的变更；
   - 取消“恢复默认”点击“保留当前价格”时，回退至 `convertedBaselines[active] ?? entry.configured`（不再回退成无表达式的旧字段导致编辑器报错或误标脏）。
3. **试算结果与风险确认增强**：
   - 试算结果面板展示对应渠道的折后售价、实际采购成本与“此场景亏损”警示；
   - 风险确认弹窗的每条 violation 若带有动态分支/倍率标签（如 `0:p@×0.5` 或 `0:p@off_peak`），格式化为可读中文/多语言说明（如 `输入价格（×0.5）: $1.50 < $3.00`）。

### 3.6 遗留逻辑清理清单

1. **移除 `PriceMonitorRepairFloor`**：
   - 后端删除：`PriceMonitorRepairFloor`、`PriceMonitorMatrixItem.RepairFloor`、`PriceMonitorPriceCell.optionFields`、`priceMonitorOptionFields`、`priceMonitorFloorAccumulator`、`newPriceMonitorFloorAccumulator`、`buildPriceMonitorRepairFloor`、`observePriceMonitorFloor`、`priceMonitorReferencePrices`、`priceMonitorHighestPrices`、`applyPriceMonitorRepairFloors`、`priceMonitorLockedCompletionRatio`、`priceMonitorFloorLaneField`、`priceMonitorFieldNameForOptionKey`；
   - 保留 `priceMonitorBilledPlatformCell` 中的 `GetCompletionRatio` 补全逻辑（矩阵展示、差异与亏损判定仍依赖平台真实生效输出价）；
   - 前端删除 `types.ts` 中未使用的 `PriceMonitorRepairFloor` 与 `repair_floor`。
2. **移除旧扁平列表 `snapshot.Items`**：
   - 后端删除：`PriceMonitorSource`、`PriceMonitorItem`、`priceMonitorQueryResult`、`queryPriceMonitorSnapshot`、`buildPriceMonitorItems`、`PriceMonitorSnapshot.Items`，并从 `runPriceMonitorCheck` 移除多余的 `buildDifferences` 调用；
   - `GET /api/price_monitor/inconsistencies` 和 `GET /api/price_monitor/status` 保留路由、权限与 JSON 字段 `item_count`（值改为矩阵中存在差异、亏损或需复核的来源单元格总数），确保不破坏既有接口外形与权限测试。
3. **快照版本升级**：`priceMonitorMatrixVersion` 由 `23` 升至 `24`。启动后自动按既有逻辑触发新一轮巡检；读取旧 `snapshot.json` 时 Go `json.Unmarshal` 自动忽略旧 `items`、`repair_floor` 字段，无崩溃风险。

## 4. 数据流与 API 契约

```text
后台巡检 (master node goroutine)
  抓取报价 + 上游倍率
    → 标准化解析 (Static Token / Static Fixed / DynamicEnvelope / Unknown)
    → 统一比对核心 (差异 + 高于平台 + 静态/动态包络/同式/配置亏损)
    → 保留 hasDifference || needsReview || hasLoss 的模型 → 写入不可变快照 (含本地私有 source_expressions)
    → 管理页 / 分享页按 comparison_status + loss_kinds 渲染

改价保存 (管理请求)
  GET /api/option/model_pricing (读取 configured/effective/version)
    → 旧模型后台生成只读转换基线 (不标脏)
    → 动态模型展示只读当前规则卡片 (USD)
    → 可选：POST /api/price_monitor/evaluate (带 sellFactor / upstreamFactor 场景损益)
    → 用户明确编辑 / 恢复默认 / 批量调整
    → POST /api/price_monitor/preview_price (复用统一比对核心：静态/fixed/动态包络 violation + unknown 覆盖)
    → 分别确认 ForceBelowFloor / AcknowledgeUnknown
    → POST /api/price_monitor/apply_price (校验 context_version & 模型版本 → 原子写库 → 就地重算快照)
```

接口权限与路径保持不变：

| 接口 | 权限 | 变化说明 |
| --- | --- | --- |
| `GET /api/price_monitor/status` | `AdminAuth` + `AdminMenuPriceMonitorView` | `comparison_model_counts` 新增 `needs_review`；`item_count` 改由矩阵统计 |
| `GET /api/price_monitor/inconsistencies` | `AdminAuth` + `AdminMenuPriceMonitorView` | 保留路由与响应结构，`item_count` 改由矩阵统计 |
| `GET /api/price_monitor/results` | `AdminAuth` + `AdminMenuPriceMonitorView` | 移除无消费方的 `repair_floor`；`loss_lines[]` 新增可选 `scenario` 字段 |
| `POST /api/price_monitor/public_query` | 访问口令 | 移除 `repair_floor`；新增支持 `comparison="needs_review"`；保持脱敏剥离 `loss_lines`/倍率/表达式 |
| `POST /api/price_monitor/evaluate` | `AdminAuth` + `SystemSettingsEdit("billing.model-pricing")` | `sides[]` 新增可选 `effective_amount_usd`、`sell_factor`、`upstream_factor`、`loss` 字段，旧字段不变 |
| `POST /api/price_monitor/preview_price` | `AdminAuth` + `SystemSettingsEdit("billing.model-pricing")` | 接入统一核心（支持 `fixed()` 与动态包络亏损 violation），请求/响应结构不变 |
| `POST /api/price_monitor/apply_price` | `AdminAuth` + `SystemSettingsEdit("billing.model-pricing")` | 复用统一核心与原有并发/风险防线，请求/响应结构不变 |

## 5. 数据模型、配置与错误处理

- **数据库**：不新增表、列、索引、迁移或 GORM tag 变更；三库（SQLite / MySQL / PostgreSQL）行为零变化。
- **配置项**：不新增系统配置或环境变量；不新增第二份定价存储（唯一事实仍是 options 中的定价配置）。
- **快照文件**：`priceMonitorMatrixVersion` 升至 `24`；移除 `items`、`repair_floor`，新增本地私有 `source_expressions`（权限 `0600`）。不新增 Redis key 或缓存命名空间。
- **错误处理**：
  - 所有管理接口沿用 `common.ApiErrorI18n` 与服务端日志记录，不向前端透出原始 Go error；
  - 动态分析遇到超限/不可识别 AST 时静默回退为 `dynamic_unknown`（`scenario_only` + 未知覆盖），绝不静默当成安全；
  - 平台价为 0 时绝不发生除零或 `Inf`/`NaN` 序列化失败；
  - 前端新增文案按 `i18n-translate` 覆盖 7 种语言（`en/zh/zh-TW/fr/ru/ja/vi`），分享页新增文案同步后端 `en.yaml`、`zh-CN.yaml`、`zh-TW.yaml` 与 `i18n/keys.go`。

## 6. Main Chain Impact

**对主 AI 中继链（relay）零侵入、零改动**：

- 不修改 `relay/`、`middleware/`、结算归一化、预扣/结算逻辑，不新增任何中间件、钩子或同步/异步观测回调；
- 新增的 `AnalyzeFixedRequest` 与 `AnalyzeDynamicEnvelope` 仅由后台巡检任务与管理接口调用，直接解析 AST，**不读写 `pkg/billingexpr` 的 relay 全局编译缓存 `cache`**；
- 对每次 AI 请求新增：同步 DB = 0、Redis = 0、锁 = 0、goroutine = 0。价格依然只在管理员明确保存后经原有原子定价服务生效，在途请求 `BillingSnapshot` 语义不变。

### Shared Resource Audit

| 资源 | 与 relay 是否共享 | 约束与隔离措施 |
| --- | --- | --- |
| options 价格行、定价版本、ConfigManager 快照 | 是 | 沿用现有 `apply_price` 原子写入与读快照，不新增 writer、锁或写频率 |
| `pkg/billingexpr` relay 编译缓存 `cache` | 是 | 本次新增的 `AnalyzeFixedRequest` / `AnalyzeDynamicEnvelope` 与 `CompilePreview` 完全绕开该全局缓存 |
| 巡检内存快照与 `data/price_monitor/snapshot.json` | 否 | 仅后台巡检与管理/分享查询读写；删去 `items` 与 `repair_floor` 后快照体积显著缩小，净增少量去重 `source_expressions` |
| channels 与分组倍率配置 | 是（现有只读） | 巡检与预览复用现有批量加载，不逐单元格查库 |
| DB / Redis 连接池、goroutine 池 | 共享池，无新增占用 | 不新增后台任务、连接池或 Redis 访问；巡检移除 `buildDifferences` + `applyPriceMonitorRepairFloors` 后 CPU 与内存占用净下降 |

### Concurrency Analysis

在 30,000 RPM 与 100,000 RPM 的 relay 流量下，本次改动对单次 AI 请求的新增开销严格为 0。管理侧与后台巡检开销受严格边界控制：

- AST 分析上限：表达式 ≤ 32 KiB、节点 ≤ 4096、深度 ≤ 64、分支/分段 ≤ 128、时间采样点 ≤ 64；
- 巡检按渠道与模型线性扫描，同一表达式分析结果在单轮巡检内按字符串去重复用；
- 管理接口保留既有 100 模型/批、32 场景/次、10 来源/次硬限制；前端规则卡片仅在打开改价弹窗时按当前活跃模型渲染。

## 7. 测试与验收计划

批准后按“先补测试、再改实现”的顺序执行，不调用真实 AI 上游：

1. **表达式分析单测（`pkg/billingexpr`）**：
   - `AnalyzeFixedRequest`：标准 `tier("request", fixed(0.05))`、`v1:` 前缀、0 元、拒绝 `image_count` / 负数 / NaN / 多分支；
   - `AnalyzeDynamicEnvelope`：单/多请求倍率后缀（折扣 `<1` 与加价 `>1`）、DeepSeek 忙闲时 `TimeOnly` 分支、嵌套 `len` + 探针条件、超限节点/分支回退失败、不污染 relay 全局编译缓存。
2. **统一比对与亏损单测（`controller`）**：
   - 静态按次：`ModelPrice` ↔ `tier("request", fixed(X))` 双向等值、价差、`above_platform`、`loss_risk`、`preview_price` 违约；
   - 跨模式与跨阈值：`per_token` ↔ 多档 `tiered_expr`、不同阈值区间并集的 `loss_risk` 与 `above_platform`；
   - 边界防漏：平台价为 `0` 且成本 `>0` 报亏损且 JSON 序列化无 `Inf`；同价但 `sellFactor < upstreamCostFactor` 进入矩阵并报 `loss_risk`；动态模型同样触发 `configured` 亏损；
   - 动态亏损：平台 0.5x 折扣 vs 固定渠道报具体亏损场景；平台固定 vs 渠道峰值加价报亏损；双方均为 DeepSeek 忙闲时同价不误报、一方涨价时在对应时段精准报亏；`param/header` 双方动态保持 `scenario_only`；
   - 重启恢复：`SourceExpressions` 落盘与回填后，重启可执行就地重算与试算，且 `GET /results` 与 `POST /public_query` 绝不输出 `Expr`；
   - 预览与保存：动态草稿折扣后低于渠道成本时同时触发 `Violations`（需 `ForceBelowFloor`）与 `Unknown`（需 `AcknowledgeUnknown`）。
3. **展示、分享页与改价前端测试（Go + Vitest）**：
   - 矩阵：`scenario_only` 阶梯与价格行无红色破坏性样式，动态亏损明细带场景标签；`needs_review` 统计卡片与筛选一致；
   - 分享页：`needs_review` 筛选、`scenario_only` 不标红、仅 `equal` 显示“与平台相同”、脱敏字段继续剥离；
   - 改价弹窗：动态模型打开可见 USD 条件与倍率；旧模型打开自动转换后保存按钮仍禁用；批量只改模型 A 不提交模型 B；编辑、恢复默认、批量调整仍可正常提交并保留原动态后缀；
   - 共享组件回归：`DynamicPricingBreakdown` 现有定价页/日志详情测试全量通过，确保默认 `'system'` 行为不变。
4. **工程检查**：
   - 后端：`go test ./pkg/billingexpr/... ./controller -run 'PriceMonitor|ModelPricing|PricingOption|PricingPublication' -count=1`、`go test ./router/... ./i18n/...`、`go build ./...`；
   - 前端：相关 Vitest 用例、`bun run typecheck`、涉及文件 lint、`bun run build`；
   - 明确记录本地未执行的真实 MySQL/PostgreSQL、真实浏览器手工验收与压测限制。

## 8. 预计修改文件

- **新增**：
  - `pkg/billingexpr/envelope.go`（`AnalyzeFixedRequest`、`AnalyzeDynamicEnvelope`、纯时间采样点提取与求值）
  - `pkg/billingexpr/envelope_test.go`
  - `controller/price_monitor_compare.go`（统一报价规范化、静态/动态包络比对核心）
  - `controller/price_monitor_compare_test.go`
- **修改（后端）**：
  - `controller/price_monitor.go`（接入统一比对核心、增加 `NeedsReview` 计数、移除 `Items`/`queryPriceMonitorSnapshot`/`buildPriceMonitorItems`/`RepairFloor` 字段、快照 `SourceExpressions` 落盘回填、升 `MatrixVersion=24`）
  - `controller/price_monitor_loss.go`（接入统一亏损核心、解耦 `configured` 亏损、支持 0 价与动态场景标签、移除 `RepairFloor` 整套死代码）
  - `controller/price_monitor_task.go`（先判定亏损再过滤矩阵行、移除 `buildDifferences`/`buildPriceMonitorItems`/`applyPriceMonitorRepairFloors`）
  - `controller/price_monitor_refresh.go`（移除 `applyPriceMonitorRepairFloors`、同步重算 `NeedsReview` 与统一亏损）
  - `controller/price_monitor_pricing.go`（`priceMonitorDraftViolations` 复用统一核心）
  - `controller/price_monitor_apply_price.go`（移除无调用的 `priceMonitorFieldNameForOptionKey`）
  - `controller/price_monitor_evaluate.go`（补 `sellFactor`/`upstreamCostFactor`/场景亏损，放开已报价分项的 `per_token` 求值）
  - `controller/price_monitor_http.go`、`controller/price_monitor_page.go`（状态计数、分享页 `needs_review` 与 `scenario_only` 展示修复）
  - `i18n/keys.go`、`i18n/locales/{en,zh-CN,zh-TW}.yaml`
  - 对应 `controller/price_monitor*_test.go`（迁移/清理仅测死代码 `RepairFloor` 和 `queryPriceMonitorSnapshot` 的用例，补足新回归）
- **修改（前端）**：
  - `web/src/features/system-settings/types.ts`（删除 `PriceMonitorRepairFloor`/`repair_floor`，补 `needs_review`、`loss_lines[].scenario`、`evaluate` 损益字段）
  - `web/src/features/system-settings/models/price-monitor-panel.tsx`（修 `scenario_only` 标红、展示动态亏损场景标签、新增 `needs_review` 统计卡片）
  - `web/src/features/system-settings/models/price-monitor-price-form.tsx`（只读展示当前动态规则、分离自动转换预览与用户编辑、展示试算损益与动态违约场景标签）
  - `web/src/features/system-settings/models/price-monitor-pricing-api.ts`（同步试算响应类型）
  - `web/src/features/pricing/components/dynamic-pricing-breakdown.tsx`（新增默认向后兼容的 `currencyMode?: 'system' | 'usd'`）
  - `web/src/i18n/locales/{en,zh,zh-TW,fr,ru,ja,vi}.json`
  - 对应前端测试文件
- **实施后同步更新文档**：
  - 本文状态与实际实现记录；
  - 同步 `docs/design/price-monitor-dynamic-billing-adaptation.md`、`docs/design/price-monitor-expression-first-editing.md`、`docs/design/price-monitor-no-code-rules.md` 中关于 `fixed()`、动态亏损对比及打开即标脏的旧描述。

## 9. 实施与验证记录（2026-12-17）

已按本文方案完成实施，实际落点与偏差说明：

- **表达式分析**（`pkg/billingexpr/envelope.go`）：新增 `AnalyzeFixedRequest` 与 `AnalyzeDynamicEnvelope`（含 `TimeOnly` 边界采样与 `ResolveAt`），不触碰 relay 编译缓存，保留 `AnalyzeStandard` / `CompareStandard` 原有契约零改动。
- **统一比对与亏损**（`controller/price_monitor_compare.go`、`price_monitor.go`、`price_monitor_loss.go`、`price_monitor_task.go`、`price_monitor_refresh.go`、`price_monitor_pricing.go`）：四处比对收口到 `priceMonitorNormalizeQuote` + `evaluatePriceMonitorQuotesLoss`；静态 `fixed()` 归类为 `per_request`（保留 `BillingMode="tiered_expr"`）；跨模式与跨阈值阶梯支持并集比对；0 价亏损报具体 `LossLines` 且 `MeasuredFactor=nil` 防 `+Inf`；同价倍率倒挂在过滤矩阵行前先判亏损；`configured` 亏损与价格可比性解耦；跳过双方均未提及的隐式回退子变量避免重复亏损明细；快照版本升至 `24`，本地私有 `source_expressions` 在 `Save`/`Load` 时落盘回填且不随查询接口输出。
- **遗留清理**：移除前端零消费的 `PriceMonitorRepairFloor` 整套计算与旧扁平列表 `snapshot.Items`/`buildPriceMonitorItems`/`queryPriceMonitorSnapshot`（保留 `/api/price_monitor/inconsistencies` 路由与 `item_count` 字段），删除纯 `RepairFloor` 测试文件 `controller/price_monitor_floor_test.go`。
- **试算与分享页**（`controller/price_monitor_evaluate.go`、`price_monitor_page.go`、后端 `i18n`）：试算补充渠道 `sell_factor`/`upstream_factor`/折后售价/实际成本/场景亏损标记，放开已报价分项的 `per_token` 试算；分享页新增 `needs_review` 筛选与 `scenario_only`/`partial` 状态标签，去掉 `scenario_only` 误标红并修正“与平台一致”判定。
- **前端界面与防误改**（`price-monitor-panel.tsx`、`price-monitor-price-form.tsx`、`dynamic-pricing-breakdown.tsx`、`types.ts`、`locales/*.json`）：矩阵修复 `scenario_only` 标红、展示动态亏损场景标签、顶部增加 `needs_review` 统计卡片；改价弹窗增加只读 USD 动态规则展示，分离 `convertedBaselines` 预览与显式编辑，同步修复“恢复默认 → 保留当前价格”取消时未重置 `editorRevision` 的交互问题；5 条新前端文案通过脚本写入全部 7 种语言并完成 `i18n:sync`。

### 验证与限制

- **已验证**：`pkg/billingexpr`、`i18n`、`router`、`setting/billing_setting`、`controller`（`PriceMonitor|ModelPricing|PricingOption|PricingPublication`）Go 测试与 `go build ./...`；前端 `bun run typecheck`、`oxlint`（触及文件 0 error）、`models/__tests__/` 与 `pricing/__tests__/` 全部 Vitest 测试（含 `DynamicPricingBreakdown` 与全部价格巡检用例）、`bun run build`。
- **未执行限制**：本机未配置 `SQL_DSN`，依赖真实 MySQL/PostgreSQL 的 controller/model 用例按测试框架跳过（本次未改 DB 表结构、迁移或 SQL）；未执行真实浏览器登录态手工点击验收与 30k/100k RPM 压测（主链零增量来自代码隔离分析）。
