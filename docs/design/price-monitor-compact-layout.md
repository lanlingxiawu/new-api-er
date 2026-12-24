# 价格巡检页：压缩顶部信息区并移除单元格内的亏损价格对比明细

> 状态：已实现（2026-12-21）。前端展示层调整，不改后端接口、快照结构或计费口径。

## 1. 背景与目标

用户反馈：

1. 价格巡检页顶部占用了太多空间：汇总指标占两行卡片，筛选区又单独占一张卡片，表格首屏只能看到很少的数据行。
2. 单元格里的「上游成本 / 我们最低售价」逐项对比没有意义：每条明细重复展示放大后的价格，与上方原始报价并列时难以解读；口径未知（Partially compared）时还同时给出逐项对比，信息自相矛盾，且把整行撑得很高。

目标：

- 把顶部汇总指标与筛选区合并为一个紧凑面板，汇总指标改为单行流式排布，筛选控件缩小间距，为价格矩阵腾出首屏高度。
- 移除矩阵单元格内「上游成本 / 我们最低售价」的逐项明细和口径说明段落，只保留紧凑徽标（需要排查的实测亏损/配置亏损仍可识别），配置亏损的系数说明保留。
- 不改动改价弹窗、成本系数核对视图、公开分享页和后端亏损判定/明细字段。

## 2. 现有逻辑与相关路径核查

- `web/src/features/system-settings/models/price-monitor-panel.tsx`（当前 `SectionPageLayout` 的统计面板块）：
  - 汇总卡片为 `grid md:grid-cols-2 xl:grid-cols-4 2xl:grid-cols-8`。未启用 models.dev 时有 9 张卡，2xl 下第 9 张「价格来源」单独换到第二行，产生整行空白高度。卡片内部固定 `rounded-lg border p-3`，label + `mt-1 text-xl` 数值。
  - 筛选卡片固定 `rounded-lg border p-3`，第一行是带可见 Label 的模型筛选/显示来源/三个按钮，第二行是主筛选 ToggleGroup、更多筛选 Select 和单位说明。
  - `PriceCell` 在价格行与徽标之后，渲染 `loss_lines` 的每一条「上游成本 / 我们最低售价」明细；`comparison_reason === 'normalization_semantics_unknown'` 时还会渲染整句「token 统计口径不同或未知…」。
  - `SummaryMetric` 点击行为：成本系数不一致的指标打开成本核对视图；需要场景对比的指标把筛选切到 `needs_review`。
- `web/src/features/system-settings/types.ts`：`PriceMonitorPriceCell` 仍保留 `loss_lines`、`upstream_factor` 等字段；本次不删除类型和请求。
- `web/src/features/system-settings/models/price-monitor-pricing-dialog.tsx` 等改价路径、`price-monitor-channel-costs.tsx` 独立成本核对视图、后端分享页 `controller/price_monitor_page.go` 均不读取这里的 `loss_lines` 展示。
- 间距风格参考 `web/src/features/dashboard/components/models/performance-overview.tsx` 的流式 InlineMetric 条带（`flex flex-wrap items-center gap-x-* gap-y-*`）。

## 3. 变更设计

### 3.1 顶部区域

- 原统计卡片网格和筛选卡片合并为一个 `rounded-lg border px-3 py-2` 面板。
- 面板顶部为 `flex flex-wrap items-center gap-x-4 gap-y-1` 的汇总指标条：每项是「次要色小号 label + 紧凑数值」，可点击项复用 `Button`（ghost, xs，aria-label 仍为「label: value」），不可点击项为 `div`。保留原有全部指标、展示顺序、数值颜色规则（亏损模型恒红、成本系数不一致 >0 时红）与点击动作；移除 `md:grid-cols-2 xl:grid-cols-4 2xl:grid-cols-8` 卡片网格，避免第 9 张卡单独换行。
- 汇总条下方使用 `Separator` 分隔筛选区；筛选区保持所有控件、Label 与行为不变，只把字段间距、标签字号和面板内边距收紧（`gap-1`、`text-xs`、`p-2` 级别）。
- 错误提示（最近一次巡检失败）移到汇总条下方，字号保持次要。

### 3.2 矩阵单元格

- `PriceCell` 不再渲染 `loss_lines` 列表与 `Upstream cost / our lowest price` 标题，也不再渲染 `normalization_semantics_unknown` 的整句说明。
- `Partially compared` 徽标保留，说明文本放入 Badge 的 `title` 属性，鼠标悬浮仍可看到原因。
- 保留 `Scenario comparison required`、`Highest price`、`Measured loss`、`Configured loss` 徽标和 `Configured loss` 的「成本系数高于最低分组倍率」一句话说明。
- 删除因此不再使用的 `PriceMonitorLossLine` 引用和 `lossLineLabel` 辅助函数；`types.ts` 与后端返回字段保持不变。

## 4. 影响面

- 仅前端 `price-monitor-panel.tsx` 与对应测试。不涉及接口、数据库、配置、权限或定时任务。
- 主链路（AI relay）不受影响：这是管理端页面渲染，不进入 relay 请求处理路径。
- 公开分享页保持原样（原本就只显示亏损徽标，不显示明细）。

## 5. 测试

- 更新 `web/src/features/system-settings/models/__tests__/price-monitor-panel.test.tsx`：
  - 带 `loss_lines` 的单元格仍展示 `Measured loss` 徽标，但不再渲染 `Upstream cost / our lowest price` 与逐项明细文本。
  - 汇总指标仍可按可访问名称点击切到 `needs_review`；汇总容器为 `flex flex-wrap` 布局而非多列卡片网格。
  - 保持原有保存设置与场景徽标用例通过。
