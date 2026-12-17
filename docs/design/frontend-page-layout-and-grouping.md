# 前端页面梳理、布局重整与相似功能归类方案

状态：**已实施并完成本地工程验证（未部署）**

日期：2026-11-27

---

## 1. 目标与范围

全面盘点当前 `web/` 前端页面、侧边栏导航、系统设置分组、个人菜单与页内切换布局，解决以下四类问题：

1. **重复/孤立页面与失效入口合并清理**：消除无入口的重复页面、重复配置定义以及在页面中展示但实际不生效的僵尸开关。
2. **主侧边栏按功能类型重新分组与排序**：拆分当前 15 项无序平铺的 `Admin` 菜单，把同领域入口放到一起；把员工专属工作台从个人账号设置中拆出，保持个人区清晰连续。
3. **系统设置 57 个分区按业务域重整**：解散当前塞满 14 项异构配置的 `Runtime Parameters (system-tuning)` 杂物组，把分散在多处的同类设置（限流、重试与超时、认证与会话、日志与导出、计费与台账、基础设施与运维）归入同一分组并理顺组内顺序。
4. **页内布局与切换组件统一**：补齐全站遗留的线形 Tabs、按钮伪装切换器、超长表单与即时运维操作混排，以及管理员权限编辑器与设置菜单分组/命名的不一致。

**明确边界**：
- **零主链影响**：不改动 AI 转发中继链、计费表达式、数据库表结构、配置存储键名或 API 协议。
- **权限与 URL 100% 兼容**：保留所有现有 `/system-settings/<group>/<section>` URL、现有 Casbin 资源 ID（`admin_menu.*`、`system_settings.*`）与 `settingsaccess` 作用域键白名单；仅重整前端侧边栏分组展示、入口归属与兼容跳转，不扩大也不丢失任何管理员权限。
- **不触碰上游受保护认证文件**：严格遵守 Rule 6，保持 `auth-session.ts`、`auth-session-sync.ts`、`http-client.ts`、`api.ts`、`server-error-message.ts` 与主线一致。

---

## 2. Existing Logic and Related-Path Findings（代码核实基线）

本方案基于对 `web/src/routes/`（全部公共与认证路由）、`web/src/features/`（40 个功能目录）、`web/src/hooks/use-sidebar-data.ts`、`use-sidebar-view.ts`、`use-sidebar-config.ts`、`web/src/components/layout/config/system-settings.config.ts`、`web/src/features/system-settings/*/section-registry.tsx`、`web/src/features/system-settings/access.ts`、`service/authz/resources_admin_menu.go`、`service/authz/resources_system_settings.go`、`service/settingsaccess/scopes.go`、`router/api-router.go` 及相关测试的逐项代码核实。

### 2.1 已核实的重复、孤立与失效项

| 编号 | 代码位置与核实现状 | 问题本质 | 拟定处置 |
|---|---|---|---|
| **M1** | `web/src/routes/_authenticated/marketplace/index.tsx`、`web/src/features/marketplace/model-marketplace.tsx` | **孤立重复页面**。全仓无任何菜单/链接引用；仅 92 行，把 `getUserModels()` 返回的模型名平铺为网格，无价格、厂商、筛选与详情；现有顶部导航 **模型广场 (`/pricing`)** 及详情页 (`/pricing/$modelId`) 已完整覆盖该能力。 | `/marketplace` 改为兼容重定向至 `/pricing`；移除重复组件 `features/marketplace/model-marketplace.tsx`。 |
| **M2** | `web/src/routes/_authenticated/customers/index.tsx`、`web/src/features/customers/index.tsx`、`web/src/features/employees/index.tsx`、`router/api-router.go:303-327` | **半孤立旧管理页 + 权限口径不一致**。主侧边栏 `use-sidebar-data.ts` 已无 `/customers` 入口；`/employees` 已内嵌员工名下客户列表、新增/改派/解绑客户（`/api/admin/employee/:id/customers` 等）；`/customers` 仅保留全局客户表与历史员工划转额度日志（注：员工侧转额度 `transferQuotaToCustomer` 在 `customers/api.ts:122` 已被注释停用），且 `/customers` 路由只判断 `role >= ADMIN`，未接入 Casbin `requireAdminMenu`。注意：`customers/api.ts` 和 `customers/types.ts` 被 `/customer-console` 和 `usage-logs/audit` 复用，**不能删除**。 | **待用户二选一确认（见第 9 节）**：<br>• **方案 A（推荐）**：将管理员客户总览与历史额度日志收口为 `/employees`（员工与客户管理）内的页签（复用 `admin_menu.employees` 权限），`/customers` 重定向至 `/employees`；保留 `customers/api.ts` 与 `types.ts` 供员工端复用。<br>• **方案 B**：下线独立 `/customers` 页面直接重定向 `/employees`，不迁入已停用的历史划转日志表。 |
| **M3** | `web/src/features/system-settings/maintenance/sidebar-modules-section.tsx`、`maintenance/config.ts`、`hooks/use-sidebar-config.ts:186-198` | **9 个僵尸开关 + 两份重复配置定义**。`use-sidebar-config.ts:191-198` 已让所有走 Casbin 菜单权限的管理员入口（`channels`、`models`、`users`、`redemption_codes`、`subscriptions`、`employees`、`business_overview`、`system-settings`）绕过 `SidebarModulesAdmin`，仅 `veridropDetection` (`/channels/detection`) 仍受全局开关控制；但设置页 `Sidebar modules → Admin area` 仍展示 10 个管理员开关（含已不在侧边栏的 `Customer Management`），其中 **9 个关掉完全无效**。同时 `use-sidebar-config.ts` 重复拷贝了一份 `DEFAULT_SIDEBAR_MODULES` 与解析逻辑。 | 1. 合并 `use-sidebar-config.ts` 与 `maintenance/config.ts` 的默认配置和解析函数为单一来源。<br>2. 在 `Sidebar modules` 设置页移除 9 个已失效的管理员菜单开关（仅保留真实生效的 `Chat`、`Console`、`Personal` 与全局功能开关 `Authenticity Detection`，并在页面注明管理员菜单由“用户 → 管理员权限”统一控制）。<br>3. 保持旧 JSON 字段序列化向后兼容，不破坏历史配置读取。 |
| **M4** | `web/src/features/profile/components/sidebar-modules-card.tsx`、`sidebar-modules-section.tsx` | **用户侧与管理侧侧边栏配置项命名/范围不一致**。用户侧 `SidebarModulesCard` 硬编码另一套文案（如 `Wallet Management` / `Personal Settings`），且缺少员工专属的 `My Commission` / `My Customers` 开关（管理端配置里有）。 | 对齐模块标题与侧边栏实际名称；对 `is_employee` 用户补充展示员工工作台开关，并复用统一配置定义。 |

### 2.2 主侧边栏排列与分组问题

核实自 `web/src/hooks/use-sidebar-data.ts`、`use-sidebar-view.ts`、`components/profile-dropdown.tsx`：

1. **`Admin` 组 15 项无序平铺**：
   - 当前顺序：`Channels → Models → Users → Redemption Codes → Subscriptions → Authenticity Detection → Price monitor → Node Pool → Employee Management → Business Overview → Request Logs → System Info → Plugins → Request processing → System Settings`。
   - 相似功能被强行拆散：`Channels` 与 `Authenticity Detection` 隔了 4 项；`Models` 与 `Price monitor` 隔了 5 项；`Node Pool` 夹在中间；`Request Logs` / `System Info` / `Plugins` / `Request processing` / `System Settings` 挤在末尾。
2. **员工工作台插队在 `Personal` 中间**：
   - `Personal` 当前为：`Wallet → Profile → [My Commission → My Customers] → Security & Access`，把个人账号的 `Profile` 和 `Security & Access` 割裂开。
3. **顶栏头像菜单与侧边栏顺序不一致**：
   - `ProfileDropdown` 为 `Profile → Security & Access → Wallet → System Settings`，而侧边栏 `Personal` 为 `Wallet → Profile → Security & Access`。

### 2.3 系统设置 9 组 / 57 分区错位与杂物抽屉问题

核实自 `web/src/components/layout/config/system-settings.config.ts`、`web/src/features/system-settings/access.ts`、`*/section-registry.tsx`、`service/authz/resources_system_settings.go`：

1. **`Runtime Parameters (system-tuning)` 塞入 14 项跨领域配置**：
   - 认证类：`login-session-policy`（应归 **Authentication**）
   - 安全限流类：`gateway-rate-limit`（应归 **Security & Limits**，与模型限流紧邻）
   - 中继请求策略类：`relay-timeout`、`group-retry-times`、`relay-error-display`（应归 **Request Policies**，与 `Sessions and retries`、`Channel health`、`Request checks` 放一起）
   - 日志类：`log-export`、`log-query`、`relay-log-pipeline`（应与 `operations/logs`、`operations/request-log` 同归 **Logs & Data**）
   - 计费/台账类：`export-settings`（账单导出，应归 **Billing & Payment**）；`ledger-detail`、`settlement-guard`、`ledger-pipeline`、`fallback-backfill`（经营台账与结算流水线）
   - 基础设施类：`database-pool`（应归 **Operations & Infrastructure**，与 `Performance` 紧邻）
2. **组内顺序反置 / 默认页不居首**：
   - `auth`：`login-protection` 排在默认页 `basic-auth` 之前；`oauth` 与 `custom-oauth` 被 `passkey` 和 `bot-protection` 拆开。
   - `operations`：`node-control` 排在默认页 `behavior` 之前。
   - `request-policies`：`filtering`（仅 1 个开关）排在默认页 `routing` 之前。
   - `access.ts` 中 `SYSTEM_SETTINGS_GROUPS` 把 `request-policies` 放最后，与 `system-settings.config.ts` 第 5 位顺序不一致。
3. **跨组错位与命名歧义**：
   - `operations/behavior`（默认折叠侧栏、演示站、自用模式）与站点展示相关，放在 `Site & Branding` 下更直观。
   - `content/drawing`（Midjourney 转发与回调）属于模型/能力配置，不应混在 `Console Content`（看板/公告/API地址/FAQ/Uptime/聊天预设）中。
   - `security/rate-limit` 标题仅写 `Rate Limiting`，与 `Gateway Rate Limiting` 同组展示时易混淆，应明确区分（如 `Model Rate Limiting` vs `Gateway Rate Limiting`）。
   - `operations/logs` 的用户导出开关/时间范围与 `system-tuning/log-export` 的后台导出配置分居两组（甚至不得不在 `log-export-section.tsx:565` 写引导文指向另一组）；归入同一「日志与数据」分组后相邻可达。
   - 后端权限目录 `service/authz/resources_system_settings.go` 中仍显示旧分组名 `Models & Routing`、旧标签 `Monitoring & Alerts` / `SMTP Email`，且 3 个已退役 scope（`models.routing-reliability`、`models.channel-affinity`、`security.sensitive-words`）仍与活跃项混排（注：退役 scope 的后端兼容校验需保留，但前端权限编辑器可标记归档/折叠或同步最新分组标签）。

### 2.4 页内布局与交互一致性残留项

1. **`Plugins` (`/task-plugins`) 仍使用旧线形 Tabs**：`web/src/features/task-plugins/index.tsx:164` 是全仓 `web/src/features/` 中**唯一**残留的 `TabsList variant='line'`，其余页面已按既有规范统一为默认圆角分段 Tabs。
2. **`Usage Logs` 任务日志页内切换器风格不一致**：`web/src/features/usage-logs/index.tsx:252` 使用 `Button variant='secondary'/'ghost'` 切换 `Drawing Logs` / `Task Logs`，而 `Dashboard` (`/dashboard/$section`) 和 `Models` (`/models/$section`) 同级路由切换均使用标准分段 `Tabs`。
3. **`Log Maintenance` (`operations/logs`) 表单与即时危险操作混排过长**：`log-settings-section.tsx` 单页纵向堆叠 5 块可保存配置 + 4 块立即执行的清理/日志下载工具（`HistoryLogCleanup` ×2、`DataCleanupControl`、`ServerLogFiles`），而保存按钮固定在页头。参照 `Performance` 页已验证的分组面板模式，拆为「日志记录与保留（配置表单）」与「历史清理与服务器日志（即时运维）」两个页内圆角分段 Tabs，仅在配置面板显示保存按钮，并把 `logs` 加入 `interactiveReadOnlySections`（只读查看者可浏览面板与切换标签，写操作仍受 `canEdit` 严格拦截）。

---

## 3. 目标信息架构与排列方案

### 3.1 主侧边栏分组与顺序（`use-sidebar-data.ts`）

将当前 4 组（含 15 项巨型 `Admin` 组）整理为语义清晰的分组；所有管理员分组保持 `adminOnly` 门禁与逐项 `canViewAdminMenu` / `requiredRole` 过滤，**无可见子项的分组自动隐藏**。

| 分组 | 分组可见条件 | 条目（按顺序） | 对应路由 | 说明 |
|---|---|---|---|---|
| **Chat（对话）** | `SidebarModules` | 1. Playground（操场）<br>2. Chat（聊天） | `/playground`<br>`chat-presets` | 保持原有顶层上下分区结构 |
| **General（常规）** | `SidebarModules` | 1. Overview（概览）<br>2. Dashboard（数据看板）<br>3. API Keys（API 密钥）<br>4. Usage Logs（使用日志）<br>5. Audit Logs（审计日志）<br>6. Task Logs（任务日志） | `/dashboard/overview`<br>`/dashboard/models`<br>`/keys`<br>`/usage-logs/common`<br>`/usage-logs/audit`<br>`/usage-logs/task` | 核心入口在前，保持 `Audit Logs` 紧随 `Usage Logs` |
| **Personal（个人中心）** | `SidebarModules` | 1. Wallet（钱包，2字）<br>2. Profile（个人资料，4字）<br>3. Security & Access（安全与访问，5字） | `/wallet`<br>`/profile`<br>`/security` | 组内按字数由短到长排列（2→4→5） |
| **Employee Workspace（员工工作台）** | 仅 `isEmployee` | 1. My Customers（我的客户）<br>2. My Commission（我的提成） | `/customer-console`<br>`/commission` | 独立员工工作台，位于 `Personal` 之后、管理区之前 |
| **Operations & Business（运营管理）** *(Admin)* | `role >= ADMIN` + 菜单权限 | 1. Channels（渠道，2字）<br>2. Models（模型，2字）<br>3. Users（用户，2字）<br>4. Subscriptions（订阅，2字）<br>5. Redemption Codes（兑换码，3字）<br>6. Authenticity Detection（真伪检测，4字）<br>7. Price monitor（价格巡检，4字）<br>8. Employee Management（员工管理，4字）<br>9. Business Overview（业务概览，4字） | `/channels`<br>`/models/metadata`<br>`/users`<br>`/subscriptions`<br>`/redemption-codes`<br>`/channels/detection`<br>`/price-monitor`<br>`/employees`<br>`/commission-overview` | 合并原「渠道与模型」「用户与商业」为单一业务运营分组，按核心在前 + 字数由短到长排列（2→2→2→2→3→4→4→4→4）；9 项全部由 `admin_menu.*` 精准控权 |
| **Platform & Settings（平台与运维）** *(Admin)* | `role >= ADMIN` + 菜单权限 | 1. Plugins（插件，2字，超管）<br>2. Request processing（请求处理，4字，超管）<br>3. Node Pool（号池节点，4字，超管）<br>4. Request Logs（请求日志，4字）<br>5. System Info（系统信息，4字）<br>6. System Settings（系统设置，4字） | `/task-plugins`<br>`/request-processing`<br>`/node-pool`<br>`/request-logs`<br>`/system-info`<br>`/system-settings/...` | 高敏/基础设施/底层配置归于一组（2→4→4→4→4→4），`请求处理` 紧随 `插件`，`系统设置` 压底；无底层权限的普通管理员自动隐藏整组 |

> **关键实现说明**：
> - `NavGroup` 增加 `adminOnly?: boolean`（替代 `use-sidebar-view.ts:80` 中硬编码的 `group.id === 'admin'`），并在过滤后 `.filter((g) => g.items.length > 0)`，确保只被授予部分菜单的管理员不会看到空分组。
> - 命令面板 (`CommandMenu`) 直接消费 `useSidebarView().navGroups`，分组后 `⌘K` 搜索也会自然按新分组展示，且不泄露无权限页面。

### 3.2 系统设置 9 组 / 57 分区重整方案（`system-settings.config.ts`）

**核心技术机制（零破坏兼容）**：
`useSidebarView()` 通过子项 `url`（`/system-settings/<backend-group>/<section>`）解析 Casbin 权限 scope (`scopeFromSystemSettingsUrl`)，各页面仍通过原有路由参数加载对应后端 `scope`。因此重整侧边栏分组与排序**不需要改动任何 URL、API scope 或数据库中的 Casbin 权限策略**！

重整后 9 个主题分组覆盖全部 **57/57** 现有分区（每组 4–9 项，结构均衡）：

| # | 侧边栏分组（中 / 英） | 图标 | 包含分区（按顺序） | 原 URL（100% 不变） |
|---|---|---|---|---|
| **1** | **站点与界面**<br>`Site & Branding` | `Settings` | 1. System Information（系统信息）<br>2. System Behavior（系统行为）<br>3. Header navigation（顶部导航）<br>4. Sidebar modules（侧边栏模块）<br>5. System Notice（系统通知） | `site/system-info`<br>`operations/behavior`<br>`site/header-navigation`<br>`site/sidebar-modules`<br>`site/notice` |
| **2** | **控制台内容**<br>`Console Content` | `Layout` | 1. Data Dashboard（数据看板）<br>2. Announcements（公告列表）<br>3. API Addresses（API 地址）<br>4. FAQ（常见问题）<br>5. Uptime Kuma（服务监控）<br>6. Chat Presets（聊天预设） | `content/dashboard`<br>`content/announcements`<br>`content/api-info`<br>`content/faq`<br>`content/uptime-kuma`<br>`content/chat` |
| **3** | **认证与登录**<br>`Authentication` | `Shield` | 1. Basic Authentication（基础认证）<br>2. Passkey Authentication（通行密钥）<br>3. OAuth Integrations（内置 OAuth）<br>4. Custom OAuth（自定义 OAuth）<br>5. Bot Protection（人机验证）<br>6. Login failure protection（登录失败保护）<br>7. Login Session Policy（登录会话策略） | `auth/basic-auth`<br>`auth/passkey`<br>`auth/oauth`<br>`auth/custom-oauth`<br>`auth/bot-protection`<br>`auth/login-protection`<br>`system-tuning/login-session-policy` |
| **4** | **安全与限流**<br>`Security & Limits` | `ShieldAlert` | 1. Model Rate Limiting（模型请求限流）<br>2. Gateway Rate Limiting（网关频率限制）<br>3. Token Limits（令牌上限）<br>4. SSRF Protection（SSRF 防护） | `security/rate-limit`<br>`system-tuning/gateway-rate-limit`<br>`security/token-limits`<br>`security/ssrf` |
| **5** | **模型配置**<br>`Models` | `Box` | 1. Global Model Configuration（全局模型配置）<br>2. Claude<br>3. Gemini<br>4. Grok<br>5. Drawing（绘图设置）<br>6. Model Deployment（模型部署） | `models/global`<br>`models/claude`<br>`models/gemini`<br>`models/grok`<br>`content/drawing`<br>`models/model-deployment` |
| **6** | **请求与路由策略**<br>`Request Policies` | `Route` | 1. Sessions and retries（会话与全局重试）<br>2. Per-group retry attempts（分组重试策略）<br>3. AI Request Timeout（AI 请求超时）<br>4. Channel health（渠道健康与每日限额）<br>5. Request checks（流式协议校验）<br>6. Error messages shown to users（用户错误展示） | `request-policies/routing`<br>`system-tuning/group-retry-times`<br>`system-tuning/relay-timeout`<br>`request-policies/health`<br>`request-policies/filtering`<br>`system-tuning/relay-error-display` |
| **7** | **计费与支付**<br>`Billing & Payment` *(带待定价角标)* | `CreditCard` | 1. Quota Settings（额度设置）<br>2. Currency & Display（货币与显示）<br>3. Model Pricing（模型定价，带角标）<br>4. Group Pricing（分组定价）<br>5. Payment Gateway（支付网关）<br>6. Check-in Rewards（签到奖励）<br>7. Billing Export Settings（账单导出设置） | `billing/quota`<br>`billing/currency`<br>`billing/model-pricing`<br>`billing/group-pricing`<br>`billing/payment`<br>`billing/checkin`<br>`system-tuning/export-settings` |
| **8** | **日志与数据流水线**<br>`Logs & Data Pipelines` | `Database` / `FileText` | 1. Log Maintenance（日志维护）<br>2. Request Log（请求日志设置）<br>3. Usage Log Export Settings（使用日志导出设置）<br>4. Usage Log Query Acceleration（日志查询加速）<br>5. Relay Log Pipeline（中继日志流水线）<br>6. Ledger Detail Settings（台账明细设置）<br>7. Settlement Guard（结算熔断保护）<br>8. Ledger Pipeline（台账流水线）<br>9. Fallback Backfill（兜底回填） | `operations/logs`<br>`operations/request-log`<br>`system-tuning/log-export`<br>`system-tuning/log-query`<br>`system-tuning/relay-log-pipeline`<br>`system-tuning/ledger-detail`<br>`system-tuning/settlement-guard`<br>`system-tuning/ledger-pipeline`<br>`system-tuning/fallback-backfill` |
| **9** | **运维与基础服务**<br>`Operations & Infrastructure` | `Wrench` | 1. Email & Notifications（邮件与通知）<br>2. Model performance metrics（模型性能指标）<br>3. Performance（性能与缓存治理）<br>4. Database Connection Pool（数据库连接池）<br>5. Worker Proxy（Worker 代理）<br>6. Node Control Service（号池控制服务）<br>7. System maintenance（版本与维护） | `operations/email`<br>`operations/alerts`<br>`operations/performance`<br>`system-tuning/database-pool`<br>`operations/worker`<br>`operations/node-control`<br>`operations/update-checker` |

同步调整：
- **`access.ts` 顺序对齐**：`firstVisibleSettingsSection()` 的遍历顺序与侧边栏新顺序一致（同时保留 `SYSTEM_SETTINGS_GROUPS` 和 `SYSTEM_SETTINGS_SECTIONS` 的后端 group/section 校验契约，确保 `access.test.ts` 与所有单 scope 管理员跳转逻辑完全一致）。
- **权限目录标签对齐**（`service/authz/resources_system_settings.go`，仅调整展示 `Group` / `GroupLabelKey` / `LabelKey` / `Sort`，**不改任何 `Resource` 键名**）：让「用户管理 → 管理员权限 → 系统设置」里的分组与系统设置侧边栏完全一致，并把 3 个仅做历史兼容的旧 scope（`models.routing-reliability`、`models.channel-affinity`、`security.sensitive-words`）归到末尾或单独标注兼容组，避免与活跃分区混淆。
- **跨组提示文案修正**：`log-export-section.tsx:565` 中指向 `Operations → Log Maintenance` 的引导文案同步更新为 `Logs & Data Pipelines → Log Maintenance`。

### 3.3 页内布局整理项

1. **`/task-plugins` (`web/src/features/task-plugins/index.tsx`)**：将 `TabsList variant='line'` 及多余外层 `border-b` 替换为全站统一的默认圆角分段 `TabsList`。
2. **`/usage-logs/task` 与 `/usage-logs/drawing` (`web/src/features/usage-logs/index.tsx`)**：将两颗 `Button` 切换器替换为与 `Dashboard` / `Models` 一致的圆角分段 `Tabs`（通过路由跳转保留原 URL 与搜索参数）。
3. **`/system-settings/operations/logs` (`web/src/features/system-settings/maintenance/log-settings-section.tsx`)**：
   - 将当前 9 块竖向长页分为两个页内圆角分段 Tabs：
     - **记录与保留 (`Recording & Retention`)**：消费日志开关、审计保留期、用户日志搜索/导出范围、错误日志清理批次参数（Root）、系统任务保留期。仅在此页签渲染页头保存按钮。
     - **清理与日志文件 (`Cleanup & Log Files`)**：历史日志清理、审计日志清理、错误日志清理、服务器日志文件下载（全为即时操作，不与顶部“保存”混淆）。
   - 将 `logs` 加入 `operations/index.tsx` 的 `interactiveReadOnlySections`，表单输入包裹在独立 `<fieldset disabled={!canEdit || isSubmitting}>` 内，各清理动作显式校验 `canEdit`，确保只读管理员可切换页签浏览但不允许触发清理或修改。
   - 未保存修改切换页签时保留草稿（`keepMounted` 或保持表单状态不卸载）。

---

## 4. 数据流与交互生命周期

### 4.1 侧边栏与命令搜索解析流

```
useAuthStore (user, role, is_employee, permissions, sidebar_modules)
  + useStatus (SidebarModulesAdmin)
  + useModelPricingIssueBadge + useAuditPendingBadge
        │
        ▼
useSidebarData() ──► 统一逻辑分组（含 adminOnly 标记）
        │
        ▼
useSidebarConfig() ──► 复用 maintenance/config.ts 单一解析源（非 Casbin 入口按 admin × user 开关过滤）
        │
        ▼
useSidebarView() ──► 路由匹配 SYSTEM_SETTINGS_VIEW ?
  ├─ 是：按新 9 组渲染，每子项由 scopeFromSystemSettingsUrl(url) 校验 canViewSystemSettingsScope，空组隐藏
  └─ 否：按 role >= ADMIN 过滤 adminOnly 分组，按 adminMenuFromUrl / requiredRole 过滤逐项，空组隐藏
        │
        ├──► AppSidebar（桌面/移动端侧边栏）
        └──► CommandMenu（⌘K 搜索同步反映最新分组与权限）
```

### 4.2 兼容路由重定向流

- `/marketplace` → `beforeLoad` `throw redirect({ to: '/pricing', replace: true })`
- `/customers` → `beforeLoad` 经管理员菜单权限校验后 `throw redirect({ to: '/employees', search: { tab: 'customers' }, replace: true })`（若采用方案 A）或重定向至 `/employees`（方案 B）
- 所有既有系统设置旧跳转（`models/channel-affinity`、`models/routing-reliability`、`security/sensitive-words`、`operations/monitoring`）保持不变。

---

## 5. API 契约、权限与数据模型

- **API 端点**：不新增、不删除、不修改任何现有 HTTP 端点或请求/响应体。
- **鉴权与权限**：
  - 所有 `/system-settings/*` 保持原有 `scope` 参数与 `RequirePermission(SystemSettingsView/Edit)` 鉴权。
  - 若方案 A 将管理员客户列表整合进 `/employees` 页签，后端 `/api/admin/customer*` 路由建议同步补齐 `middleware.RequirePermission(authz.AdminMenuEmployeesView)`（与 `employeeAdminRoute` 对齐，关闭当前普通无菜单权限管理员直访 `/api/admin/customer` 的缺口；遵守 OWASP 最小权限原则）。
- **数据模型与配置**：无新增表、无列变更、无迁移、无新增 `setting/` 配置项；`SidebarModulesAdmin` 仍使用原配置键与 JSON 格式，读取旧 JSON 时自动兼容未知/旧键。

---

## 6. 错误处理、国际化与边界情况

- **国际化（7 语言同步）**：新增分组标题（如 `Employee Workspace`、`Operations & Business`、`Platform & Settings`、`Logs & Data Pipelines`、`Operations & Infrastructure`、`Model Rate Limiting`、`Recording & Retention`、`Cleanup & Log Files` 等）严格按 `i18n-translate` 技能同步补齐 `web/src/i18n/locales/{en,zh,zh-TW,fr,ja,ru,vi}.json`（UTF-8 无 BOM）；权限目录的分组标题由前端按 `group_label_key` 翻译。
- **单 scope 管理员边缘场景**：仅拥有单一系统设置 scope（如仅 `system-tuning.relay-timeout` 或 `operations.behavior`）的管理员，点击“系统设置”入口能直接进入其首个可见分区，侧边栏只展开其有权限的新分组，且访问其他分组仍返回 `/403`。
- **徽章（Badge）传播**：
  - `Model Pricing` 的待定价数量角标继续同时显示在主侧栏 `System Settings`、系统设置侧栏 `Billing & Payment` 组以及 `Model Pricing` 子项上（满足 `sidebar-config.test.tsx`）。
  - `Audit Logs` 待处理告警角标保持不变。
- **移动端与折叠态**：`NavGroup` 的折叠下拉菜单和移动端抽屉均基于 `navGroups` 渲染；拆分组后分组标题紧凑清晰，不会导致移动端溢出。

---

## 7. Main Chain Impact（主链影响与共享资源审计）

- **Main Chain Impact**：本方案仅涉及管理控制台前端页面导航、布局组织、权限编辑器分组展示及管理端 `/api/admin/customer` 鉴权对齐，**零修改** `relay/`、`middleware/` 转发路径、预扣费/结算、流式处理或上游请求。中继热路径新增同步操作为 0，新增异步操作为 0。
- **Shared Resource Audit**：不新增或修改任何 Redis key、数据库表/索引、内存缓存、连接池、goroutine 池或文件句柄。
- **Concurrency Analysis**：30,000 / 100,000 RPM 下中继每请求新增 DB/Redis/锁/goroutine 开销均为 0。

---

## 8. 测试与验证计划

按 Rule 15.2 / 15.7 先补充/更新回归测试再实施：
1. **前端单元测试（Vitest）**：
   - `web/src/features/system-settings/__tests__/access.test.ts`：校验 57 个设置项无遗漏、无重复、单 scope 管理员直达与 403 拦截全覆盖。
   - `web/src/hooks/__tests__/sidebar-view.test.tsx` 与 `sidebar-config.test.tsx`：校验新分组（含 `Employee Workspace`、管理员 2 个分组、空组自动隐藏、待定价角标、员工/普通/只读管理员/超管视图）、移除失效管理员开关后的 `SidebarModulesAdmin` 兼容行为。
   - `web/src/components/__tests__/command-menu.test.tsx`：校验搜索按角色过滤及 `Request processing` 紧随 `Plugins`。
   - `web/src/features/system-settings/maintenance/__tests__/log-settings.test.tsx`：校验 `Log Maintenance` 双页签切换、表单草稿保留、只读管理员仅浏览不可修改/不可触发清理。
   - 路由重定向测试：`/marketplace → /pricing`、`/customers → /employees`。
2. **后端单元测试（Go）**：
   - 若同步对齐 `service/authz/resources_system_settings.go` 及 `/api/admin/customer` 权限，运行 `go test ./service/authz/... ./controller/... ./router/...`。
3. **工程门禁**：
   - `web/`: `bun run typecheck`、`bun run lint`、`bun run test`、`bun run build`
   - 受保护 5 个上游认证文件 diff 检查为空；7 种语言 JSON 键完整性与 UTF-8 无 BOM 校验。

---

## 9. 用户确认决策与实施结果（2026-11-27）

用户确认按全方案实施，且两项取舍均选择 **方案 A**：

1. **旧 `/customers` 合并与鉴权补齐（M2 方案 A）**：
   - 将 `CustomersTab` 与 `QuotaLogsTab` 并入 `/employees`（[employees/index.tsx](file:///F:/code/new-api-er/web/src/features/employees/index.tsx)）的 `Customers` 与 `Recharge Logs` 页签，支持 URL `?tab=` 参数同步；
   - `/customers` 路由改为先校验 `admin_menu.employees` 权限再重定向至 `/employees?tab=customers`；
   - 后端 `router/api-router.go` 中 `/api/admin/customer` 路由组补齐 `middleware.RequirePermission(authz.AdminMenuEmployeesView)`，与员工管理菜单授权边界一致；
   - 保留 `web/src/features/customers/api.ts` 与 `types.ts` 供员工端 `/customer-console` 与 `usage-logs/audit` 复用。
2. **重复模型页与僵尸开关清理（M1、M3、M4）**：
   - `/marketplace` 改为兼容重定向至 `/pricing`，删除孤立组件 `web/src/features/marketplace/model-marketplace.tsx`；
   - 合并 `use-sidebar-config.ts` 与 `maintenance/config.ts` 的 `SidebarModulesAdmin` 解析为单一来源；在 `SidebarModulesSection` 隐藏 9 个已被 Casbin 接管的失效管理员开关（保留 `veridropDetection` 并说明权限管理位置），解析旧 JSON 保持向后兼容；
   - `Profile → SidebarModulesCard` 对齐侧边栏标题，并为员工账号展示 `My Customers` 与 `My Commission` 开关。
3. **主侧边栏与个人下拉菜单重整**：
   - 员工入口拆出为独立分组 `Employee Workspace`（`My Customers` → `My Commission`）；
   - `Personal` 与顶栏 `ProfileDropdown` 顺序统一为 `Wallet → Profile → Security & Access`；
   - `Admin` 15 项归为 `Operations & Business`、`Platform & Settings` 两个 `adminOnly` 分组，按权限逐项过滤并自动隐藏空分组。
4. **系统设置 9 组 / 57 分区与后端权限目录对齐（方案 A）**：
   - `system-settings.config.ts` 与 `access.ts` 按 9 个业务域重整全部 57 个分区（保留全部原 URL 与 Casbin scope），同步修正 `auth`、`request-policies`、`operations`、`security` 的组内顺序与 `Model Rate Limiting` 标题；
   - `service/authz/resources_system_settings.go` 同步更新全部 60 条权限资源的展示 `Group` / `GroupLabelKey` / `LabelKey` / `Sort`（不改任何 `Resource` ID），将 3 个历史兼容 scope 归入末尾 `Legacy compatibility` 分组。
5. **页内布局统一与 7 语言同步**：
   - `/task-plugins` 移除全仓最后残留的 `TabsList variant='line'`，统一为圆角分段 Tabs；
   - `/usage-logs/task` 与 `/usage-logs/drawing` 切换器统一为圆角分段 Tabs；
   - `operations/logs`（Log Maintenance）拆为 `Recording & Retention` 与 `Cleanup & Log Files` 两个页内分段 Tabs，保留切页草稿并支持只读管理员切换浏览（写操作与清理按钮均受 `canEdit` 保护）；
   - 12 个新增 UI 键已通过标准脚本写入全部 7 种前端语言文件并通过 `bun run i18n:sync` 规整，UTF-8 无 BOM。

### 9.2 二期迭代（2026-11-27）：移除员工页旧客户/划转页签 & 管理员权限重构

用户复核页面截图后确认一并实施两项改进：

1. **移除 `/employees` 中的旧版 `客户` 与 `充值日志` 页签**：
   - 核实后端 `controller/customer.go` 确认 `AdminListCustomers` 读取历史 `customer_profiles` 表（与实际按 `users.inviter_id` 归属的员工客户列表及 `/employees` 既有分配/改派/解绑弹窗脱节），且员工转额度 `EmployeeTransferQuota` / `transferQuotaToCustomer` 已停用，故 `customer_quota_logs` 为历史失效数据且文案易与系统充值日志混淆。
   - 从 [web/src/features/employees/index.tsx](file:///F:/code/new-api-er/web/src/features/employees/index.tsx) 与 [web/src/routes/_authenticated/employees/index.tsx](file:///F:/code/new-api-er/web/src/routes/_authenticated/employees/index.tsx) 移除 `customers` / `quota-logs` 页签，保留 `monthly` / `employees` / `tiers` / `commission` 四页签；
   - [web/src/routes/_authenticated/customers/index.tsx](file:///F:/code/new-api-er/web/src/routes/_authenticated/customers/index.tsx) 保持 `admin_menu.employees` 权限校验并直接重定向至 `/employees`；
   - 保留 `router/api-router.go` 对 `/api/admin/customer` 的 `AdminMenuEmployeesView` 权限守卫，以及 `web/src/features/customers/api.ts`、`types.ts` 供员工端 `/customer-console` 与 `usage-logs/audit` 复用。
2. **管理员权限逻辑修复与编辑器排版重构**：
   - **后端依赖归一化与菜单分组对齐**：
     - [service/authz/resources_admin_menu.go](file:///F:/code/new-api-er/service/authz/resources_admin_menu.go) 按管理侧边栏 2 大分组（`Operations & Business`、`Platform & Settings`）补齐 `Group` / `GroupLabelKey` / `Sort`；
     - [service/authz/resources_audit.go](file:///F:/code/new-api-er/service/authz/resources_audit.go) 将 `Audit Logs` 排序置于 `Security monitoring` 之前；
     - [service/authz/resources_system_settings.go](file:///F:/code/new-api-er/service/authz/resources_system_settings.go)、[service/authz/override.go](file:///F:/code/new-api-er/service/authz/override.go) 与 [service/authz/resolver.go](file:///F:/code/new-api-er/service/authz/resolver.go) 补齐依赖联动：`audit:export → audit:read`、`audit_security:(manage|export|delete) → audit_security:read` 及跨资源 `audit_security:* ↔ audit:read`（与 `router/api-router.go` 路由鉴权严格一致）。
   - **前端权限联动与抽屉排版重构**：
     - [web/src/lib/admin-permissions.ts](file:///F:/code/new-api-er/web/src/lib/admin-permissions.ts) 同步导出 `permissionPrerequisite` / `toggleAdminPermission` 并在 `normalizeAdminPermissions` 中镜像后端依赖规则；
     - [web/src/features/users/components/admin-permissions-editor.tsx](file:///F:/code/new-api-er/web/src/features/users/components/admin-permissions-editor.tsx) 重构排版：
       - **菜单访问**：按 2 个侧边栏分组展示，紧凑单行勾选并提供组级 `Show all`（仅开启可见，不误开敏感的 `View details`）/ `Clear`；
       - **系统设置**：默认隐藏 3 个已退役的历史兼容 scope（仅当该管理员仍持有授权时展示以便 Root 收回，总计从 `120` 回归 `114`）；提供搜索框、`All / Enabled only` 筛选、`Expand all / Collapse all`、按 9 大业务分组的可折叠紧凑矩阵（`设置项 | 可见 | 允许编辑`）与组级 `View all / Edit all / Clear` 快捷操作，消除 60 次重复样板描述与层级混淆；
       - **令牌/渠道/其他权限**：统一为带启用计数徽章的分卡片布局，`Security monitoring` 明确标注对 `Audit Logs` 查看权限的依赖；
     - 12 个新增权限编辑器 UI 键通过标准脚本同步至全部 7 种前端语言文件并完成 `bun run i18n:sync`（UTF-8 无 BOM）。

### 9.3 管理区分组二次合并（2026-12-17）

- 原「渠道与模型」「用户与商业」合并为 `Operations & Business`（`admin-operations`），9 个业务入口按核心在前、同层级字数由短到长排列；`Node Pool` 移至 `Platform & Settings`，与插件、请求处理等超管基础设施入口放在一起。
- 本次仅调整前端分组 ID、标题、顺序，以及后端权限目录的 `Group` / `GroupLabelKey` / `Sort`。11 个 `admin_menu.*` 资源 ID、动作、默认角色基线和用户已保存的授权矩阵均不变，无需权限数据迁移。
- 侧边栏、全局搜索和路由继续通过 URL → `admin_menu.*` 映射逐项过滤；空分组自动隐藏。插件、请求处理、号池节点仍仅超管可见，系统设置仍按 `system_settings.*` 分区权限显示，不新增组级绕过。
- 权限编辑器的组级 `Show all` / `Clear` 随目录归组作用于合并后的对应资源集合；`Show all` 仍只授予 `view`，不会附带开启请求日志的 `view_detail`。

### 验证记录

- **前端类型检查**：`bun run typecheck` (`tsgo -b`) 通过，0 错误。
- **前端 Lint**：`bun run lint` (`oxlint`) 通过，0 错误（仅保留仓库既有 7 条警告）。
- **前端单元测试**：全量 `bun run test` 既有 331 个文件（3,828 项）全部通过；新增 [admin-permissions-editor.test.tsx](file:///F:/code/new-api-er/web/src/features/users/components/__tests__/admin-permissions-editor.test.tsx) 与既有 [permissions.test.tsx](file:///F:/code/new-api-er/web/src/features/users/components/__tests__/permissions.test.tsx) 19/19 项全部通过（合计 **332 个文件、3,832 项测试**）。
- **前端生产构建**：`bun run build` (Rsbuild) 通过。
- **后端 Go 测试**：`go test -count=1 ./service/authz/... ./router/...` 全部通过（`service/authz` 1.34s，`router` 10.37s）。
- **合规检查**：5 个上游受保护认证文件 `git diff` 为空；7 语言 JSON 无 BOM；未改动任何 AI 中继热路径或数据库结构。
- **未执行项**：未在真实浏览器与运行中的后端实例上执行端到端视觉验收，未部署。
- **2026-12-17 二次合并复核**：前端 5 个相关测试文件 50/50 通过；`go test -count=1 ./service/authz/... ./router/...` 通过；`bun run typecheck`、`bun run lint`（0 错误）、`bun run build` 通过；全部 11 个菜单资源的目录分组/顺序、仅运营权限、仅平台权限、合并组批量授权均有回归覆盖；7 语言 JSON 完整且无 BOM，旧分组文案键已清理。
