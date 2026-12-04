# Spec 04：HeroUI React v3 管理控制台交互与视觉规范

> 单一事实源（SSoT）：约束 `web/` 控制台的工程底座、信息架构、动效细节与逐页验收清单。

---

## 1. 工程与视觉底座约束

- **核心技术栈**：React 19 + TypeScript + Vite 8（`css.transformer: "lightningcss"`, `chrome: 110 << 16`）+ Tailwind CSS v4 + `@heroui/react` & `@heroui/styles` (`^3.2.8`) + `react-aria-components` + `motion` + `@number-flow/react` + `@fontsource-variable/inter` + `@gravity-ui/icons` + `react-resizable-panels` + `@tanstack/react-router` / `react-query` / `react-table` + `recharts` + `openapi-fetch`。
- **样式引入顺序（强约束）**：主 CSS 入口必须按 `@import "tailwindcss";` → `@import "@heroui/styles";` → `@import "@fontsource-variable/inter";` 顺序引入，设定 `--font-sans: "Inter Variable", ui-sans-serif, system-ui, sans-serif;` 与 `@theme inline static` 语义色变量；**不使用**旧版 `HeroUIProvider`。
- **双主题切换**：在 `<html>` 同步切换 `class="light|dark"`、`data-theme="light|dark"` 与 `color-scheme`，持久化至 `localStorage`，并严格遵循 `prefers-reduced-motion`。
- **外壳与全局抽屉（`web/src/components/shell/`）**：
  - 桌面端左侧可折叠导航栏（支持展开/收起宽度平滑 `motion` 过渡 + 移动端自动切换为 HeroUI `<Drawer>`），底部挂载 `SidebarVersionButton` 与回退告警横幅 `AutoRollbackBanner`；
  - 顶栏包含面包屑、全局状态指示、快速刷新、主题切换、系统事件流抽屉（`SystemEventsDrawer`）、Server酱 Max 告警设置抽屉（`NotificationSettingsDrawer`，动态展示后端基于 `domain.ParseServerChanSendKey` 计算并下发的 `resolvedBaseUrl`）、版本更新与自愈回退中心（`VersionUpdateCenter`）以及 `⌘K` 快速跳转命令面板（`CommandPalette`）；
  - 所有核心指标数字使用 `@number-flow/react` 实现平滑滚字更新，表格多选提供底部平滑滑入的浮动操作栏，所有数据表由 `@tanstack/react-table` 驱动并渲染在 HeroUI v3 `<Table>` 复合槽位内。

---

## 2. 登录与七大功能视图规范

### 2.0 登录页 (`/login`)
- 居中高质感 `<Card>`，输入管理员密码调用 `POST /api/admin/auth/login`（Cookie HttpOnly Session）；未登录访问任意管理路由自动跳转 `/login`，登出后清空 Query Cache。

### 2.1 `/` Overview 实时调度态势大盘
- **顶部 KPI 行（4 张 `<Card>`，带 `@number-flow/react` 滚字 + 趋势 `<Chip>`）**：
  1. 近 1 小时请求数 & 实时在途并发；
  2. 整体成功率 & 错误率；
  3. 实时 TTFT P50 / P95（来自后端 DDSketch）与平均 TPS；
  4. Prompt Cache 命中率 & Hedge 触发/胜出率。
- **中段双图（`recharts` 绑定 HeroUI CSS 主题变量 + 自定义 `Surface` Tooltip）**：
  - 请求吞吐与成功率时序面积图；
  - TTFT P50/P95 与缓存命中率趋势图。
- **底部实时上游 Key 健康矩阵**：展示每把 Key 的健康分（`<Meter>`）、四档状态标签（`healthy` 绿 / `warm` 琥珀 / `risky` 橙 / `banned` 红）、实时并发 `a/L` 与当前冷却倒计时，支持快捷跳转到上游池。

### 2.2 `/topology` 实时路由拓扑视图（`TopologyPage`）
- 由 `RoutingFlowCanvas` + `RouteGroup` 运行态拓扑流构成，支持按路由分组过滤实时流量与节点健康状态、点击分支高亮路由详情，并联动 `/api/admin/topology/stream` 实时更新。

### 2.3 `/upstreams` 上游供应商与凭证池
- 左侧/顶部协议分段筛选、路由分组下拉筛选、关键字检索、**全部检测余额**按钮、**错误治理规则**抽屉入口（`ErrorRulesDrawer`）与**添加渠道**抽屉（`UpstreamFormDrawer`，支持协议/站点类型选择、模型选择、`New-API` 同步配置、**余额检测与自动告警**及 Tier 3 自定义 HTTP JSONPath 适配器、请求参数/请求头覆写与屏蔽特性开关）。
- 供应商卡片展示：渠道成本系数、默认 `P`/`W`、定时同步徽章、渠道级余额状态徽章 `BalanceBadge`、一键「**同步模型**」「**同步分组与倍率**（`NewApiGroupSyncDrawer`）」「**同步全部倍率**」「**添加密钥**」，下方展开可多选批量操作的 **Key 池 `<Table>`**（`UpstreamKeyColumns`）：
  - 列：密钥名称/受管标识/拨测状态、启停开关 `<Switch>`、单密钥余额徽章 `BalanceBadge`（弹窗展示分窗口限额详情）、所属分组、健康分与局部隔离标签、延迟/失败率、并发/RPM/TPM、有效倍率 `upstreams.cost_multiplier × group_multiplier` / 权重、单行操作（同步倍率、在线拨测、重置冷却、编辑、删除）。

### 2.4 `/groups` 路由分组、双栏可视化策略卡片与选路模拟器
- 采用面向 50–100+ 分组的 Master-Detail 布局：桌面端左侧可搜索/按策略过滤的分组目录（支持 `/groups?group=<slug>` 直达），窄屏自动切换可搜索选择器；支持通过 `GroupCreateDrawer` 新建分组与 `ModelPricesDrawer` 维护模型价格表。
- **核心组件：双栏可视化「路由策略」选择器（`RoutingStrategyPicker`）**：
  - **左侧大框「自动 `默认`」**（`auto_cost` 价格优先 · `auto_success` 成功率优先 · `auto_speed` 首字速度优先）；
  - **右侧框「手动」**（`manual`，按优先级与权重比例抽样），与下方 `GroupBindingsSection` 优先级/权重字段实时联动弱化/启用提示，并列出「单密钥直接绑定」汇总卡片；
- **执行高级参数与多级容灾编辑（`GroupFallbackSection`）**：跨协议转换、会话粘性、慢请求并发对冲与首字超时、最大切换次数、离群隔离上限、满载排队策略（`block`/`reject`/`drop_oldest`）与粘性等待、跨分组溢出链、跨模型降级链与上下文超限大窗口映射。
- **交互式「选路模拟器（Route Simulator）」面板**：调用 `POST /api/admin/groups/{id}/simulate` 实时展示候选 Key 准入过滤、有效进货成本、经验贝叶斯均值/方差、排队减速因子与 Best-Prob 胜出概率排序。

### 2.5 `/keys` 下游接入密钥
- `<Table>` 展示所有下游接入 Key（名称、`sk-vrn-...` 前缀、状态 `<Switch>`、允许分组标签、模型白名单、并发/RPM/TPM 上限、累计请求与缓存命中 Token、最近使用时间）。
- 新建密钥后通过 `<Modal>` **仅展示一次明文密钥**（带 `<InputGroup>` 一键复制按钮与复制成功提示），支持编辑权限与吊销。

### 2.6 `/sessions` 活跃会话与缓存亲和
- `<Table>` 实时展示内存 `otter/v2` 或 Redis 中活跃的 `XXH3-128` 前缀指纹会话与 OpenAI `Responses` 绑定：指纹摘要、厂商、模型、当前绑定上游 Key、空闲秒数、Hyperion 预估缓存留存率 $q(\Delta t)$ `<ProgressBar>`、命中次数，支持单条解绑或清空某 Key 下全部亲和。

### 2.7 `/logs` 请求日志与 `ScoreTrace` 显微镜
- 支持按状态（全部/成功/失败/触发对冲/命中缓存）、协议、模型、路由策略与关键字检索的分页 `<Table>`；表格明确展示**上游渠道**与**策略 / 分组**副标签（即使请求最终失败亦展示归因上游）。
- 点击任意一行右侧滑出宽 `<Drawer>`：顶部摘要区、**Attempt Trail 时间线**（含状态码、耗时、`ContentGate` 拦截原因、对冲胜负与脱敏 `AttemptForensics`）、**`ScoreTrace` 决策分解表**。
