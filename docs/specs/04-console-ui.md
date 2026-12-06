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
- 支持按 `15 分钟` / `1 小时` / `6 小时` / `24 小时` 切换统计时间窗口。
- **顶部 KPI 行（4 张 `<Card>`，带 `@number-flow/react` 滚字 + 趋势 `<Chip>`）**：
  1. 时间窗口内请求总量 & 实时在途并发；
  2. 请求成功率 & 错误率（含重试预算占用率）；
  3. 实时 TTFT P50 / P95（来自后端 DDSketch）与平均生成 TPS；
  4. Prompt Cache 命中率 & Hedge 触发/胜出率。
  - **空窗口中性占位**：当所选时间窗口内无请求样本（`totalRequests === 0`）时，请求成功率展示中性占位 `—` 与 `暂无请求`（不误报红色 `0%` / `错误 100.0%`）；无延迟样本时首字延迟显示 `—` 与 `P95 —`；无请求时缓存命中率显示 `—`，未触发对冲时显示 `对冲胜率 —`；趋势图在无样本时展示虚线空状态提示。
- **中段双图（`recharts` 绑定 HeroUI CSS 主题变量 + 自定义 `Surface` Tooltip）**：
  - 请求吞吐与错误趋势面积图；
  - TTFT P50/P95 与缓存命中率趋势图。
- **底部实时上游 Key 健康矩阵**：展示每把 Key 的健康分（`<Meter>`）、四档状态标签（`healthy` 绿 / `warm` 琥珀 / `risky` 橙 / `banned` 红）、实时并发 `a/L` 与当前冷却倒计时，支持快捷跳转到上游池。

### 2.2 `/topology` 实时路由拓扑视图（`TopologyPage`）
- 由 `RoutingFlowCanvas` 呈现三栏运行态路由拓扑，顶栏提供全局「成功 / 进行中 / 异常/取消」计数、一键「**账号打码**」隐私切换按钮（隐藏敏感密钥与客户端名称）与手动刷新。
- 面向多分组扩展提供「**关键字搜索 + 路由分组下拉选择 + 仅看活跃流转开关 + 重置筛选**」工具栏，支持点击实时流转节点滑出共享 `RequestLogDetailDrawer` 查看完整轨迹。
- 通过 `GET /api/admin/events` SSE 长连接（服务端推送默认概览与命名 `topology` 事件，有在途流量时 1s / 空闲时 2s 刷新，异常自动降级轮询）联动实时更新。

### 2.3 `/upstreams` 上游供应商与凭证池
- 左侧/顶部协议分段筛选、路由分组下拉筛选、关键字检索、**全部检测余额**按钮、**错误治理规则**抽屉入口（`ErrorRulesDrawer`）与**添加渠道**抽屉（`UpstreamFormDrawer`，支持协议/站点类型选择、模型选择、`New-API` 同步配置、**余额检测与自动告警**及 Tier 3 自定义 HTTP JSONPath 适配器、请求参数/请求头覆写与屏蔽特性开关）。
- 供应商卡片展示：渠道成本系数、默认 `P`/`W`、定时同步徽章、渠道级余额状态徽章 `BalanceBadge`、一键「**同步模型**」「**同步分组与倍率**（`NewApiGroupSyncDrawer`）」「**同步全部倍率**」「**添加密钥**」，下方展开可多选批量操作的 **Key 池 `<Table>`**（`UpstreamKeyColumns`）：
  - 列：密钥名称/受管标识/拨测状态、启停开关 `<Switch>`、单密钥余额徽章 `BalanceBadge`（弹窗展示分窗口限额详情）、所属分组、健康分与局部隔离标签、延迟/失败率、并发/RPM/TPM、有效倍率 `upstreams.cost_multiplier × group_multiplier` / 权重、单行操作（同步倍率、在线拨测、重置冷却、编辑、删除）。

### 2.4 `/groups` 路由分组、双栏可视化策略卡片与选路模拟器
- 采用面向 50–100+ 分组的 Master-Detail 布局：桌面端左侧可搜索/按策略过滤的分组目录（支持 `/groups?group=<slug>` 直达），窄屏自动切换可搜索选择器；支持通过 `GroupCreateDrawer` 新建分组与 `ModelPricesDrawer` 维护模型基准单价表。
- **`ModelPricesDrawer` 远程价格目录同步与规则管理**：
  - 内置 **CCHP 远程价格目录同步**区块：支持配置价格表 URL（默认 `https://cch-plus.com/pricing/v1/models.json`）、后台定时自动同步开关与同步间隔（`15–10080` 分钟，默认 `360` 分钟）、保存设置、一键「立即同步」，并展示同步状态/目录版本徽章与上次同步摘要；
  - 手动添加/更新的规则标记为 `manual`（手动覆盖），远程目录同步时自动保留不被冲掉；
  - 单价列表支持按模型名/厂商关键字搜索、按规则来源（`全部来源` / `手动覆盖` / `目录同步` / `内置默认`）筛选、来源徽章展示及每批 100 条渐进分页加载。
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
- 支持按状态（全部 / 成功 / 失败 / 客户端取消 (499) / 流式中断 / 触发对冲 / 命中缓存）、协议、操作类型、分组、上游渠道、错误类型、模型名及 Request ID / 报错关键词检索的分页 `<Table>`；表格明确展示**上游渠道**与**策略 / 分组**副标签（即使请求最终失败亦展示归因上游），并在「**Token / 成本**」列按跨协议口径（`computeLogCacheHitRate`）展示单条请求的缓存命中率百分比（有命中时绿色高亮，冷请求显示 `0%`，零 Prompt Token 异常/拦截请求自动隐藏）。
- 点击任意一行右侧滑出宽 `<Drawer>`（`RequestLogDetailDrawer`）：顶部摘要区（含**一键复制脱敏诊断包**，且「**Token 构成**」卡片同步展示缓存读/写与同口径单条缓存命中率百分比）、**请求结构骨架**、**Attempt Trail 时间线**（含状态码、排队/耗时、签名净化、命中错误规则、`ContentGate` 拦截原因、对冲胜负与脱敏 `AttemptForensics`）、**`ScoreTrace` 决策分解表**。
