# Spec 04：HeroUI React v3 管理控制台交互与视觉规范

> 单一事实源（SSoT）：约束 `web/` 控制台的工程底座、信息架构、动效细节与逐页验收清单。

---

## 1. 工程与视觉底座约束

- **核心技术栈**：React 19 + TypeScript + Vite 8（`css.transformer: "lightningcss"`, `chrome: 110 << 16`）+ Tailwind CSS v4 + `@heroui/react` & `@heroui/styles` (`^3.2.8`) + `react-aria-components` + `motion` + `@number-flow/react` + `@fontsource-variable/inter` + `@gravity-ui/icons` + `react-resizable-panels` + `@tanstack/react-router` / `react-query` / `react-table` + `recharts` + `openapi-fetch`。
- **样式引入顺序（强约束）**：主 CSS 入口必须按 `@import "tailwindcss";` → `@import "@heroui/styles";` → `@import "@fontsource-variable/inter";` 顺序引入，设定 `--font-sans: "Inter Variable", ui-sans-serif, system-ui, sans-serif;` 与 `@theme inline static` 语义色变量；**不使用**旧版 `HeroUIProvider`。
- **双主题切换**：在 `<html>` 同步切换 `class="light|dark"`、`data-theme="light|dark"` 与 `color-scheme`，持久化至 `localStorage`，并严格遵循 `prefers-reduced-motion`。
- **外壳与动效体验**：
  - 桌面端左侧可折叠导航栏（支持展开/收起宽度平滑 `motion` 过渡 + 移动端自动切换为 HeroUI `<Drawer>`）；
  - 顶栏包含面包屑、全局状态指示、快速刷新、主题切换与 `⌘K` 快速跳转命令面板；
  - 所有核心指标数字使用 `@number-flow/react` 实现平滑滚字更新，表格多选提供底部平滑滑入的浮动操作栏，所有数据表由 `@tanstack/react-table` 驱动并渲染在 HeroUI v3 `<Table>` 复合槽位内。

---

## 2. 登录与六大功能视图规范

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

### 2.2 `/upstreams` 上游供应商与凭证池
- 左侧/顶部供应商筛选与新建 `<Drawer>`（配置协议 `anthropic|openai_chat|openai_responses|gemini`、BaseURL、代理 URL、附加头 JSON、成本倍率、默认优先级/权重、模型别名映射）。
- 供应商行支持「**一键拉取 `/v1/models`**」同步可用模型列表，点击展开或切换至其下属 **Key 池 `<Table>`**：
  - 列：名称与脱敏前缀、状态开关 `<Switch>`、健康分与档位 `<Chip>`、贝叶斯预估 TTFT $\mu \pm \sigma$、活跃并发 `a/L`、成本倍率、手动优先级/权重、冷却/`Key×Model` 局部封禁详情；
  - 操作：新增/编辑 Key `<Drawer>`、**在线单 Key 拨测**（实时展示延迟与原始返回状态）、**一键重置冷却/离群状态**、删除确认 `<AlertDialog>`。

### 2.3 `/groups` 路由分组、双栏可视化策略卡片与选路模拟器
- 路由分组列表（支持新建/编辑/删除，默认含 `default` 分组）。
- **核心组件：双栏可视化「路由策略」选择器**：
  - **左侧大框「自动 `默认`」**：顶部副标题「按选定的目标自动挑选密钥，不使用密钥的优先级和权重；请求失败后在剩下的密钥里继续挑」，内部三列并排可选子卡片（带清爽内联 SVG 矢量示意图 + 选中高亮边框与实心单选圆点）：
    1. **价格优先 `推荐`**（`auto_cost`）：“基于动态价格预测能力，综合缓存率、成本倍率等因素提供动态路由决策。”
    2. **成功率优先**（`auto_success`）：“优先使用失败最少的密钥。”
    3. **首字速度优先**（`auto_speed`）：“优先使用响应最快的密钥，同时兼顾可靠性。”
  - **右侧框「手动」**（`manual`）：“按密钥自己的优先级依次尝试；同一优先级内按权重比例随机挑选。”附优先级拖拽条示意图。
  - **联动反馈**：处于「自动」时，下方绑定上游列表的优先级与权重列自动弱化并提示「当前自动策略下忽略静态优先级与权重」；切到「手动」时立即恢复可编辑高亮。
- **执行高级参数行**：跨协议互转兜底 `<Switch>`、尾延迟对冲 `Hedge` `<Switch>` + `FirstContentTimeout` 数字步进、最大切换次数、离群最大驱逐比例（`%`）、前缀缓存亲和开关。
- **交互式「选路模拟器（Route Simulator）」面板**：选择当前分组、输入目标模型名、入站协议、模拟输入 Token 数与可选会话前缀，点击「立即模拟」调用 `POST /api/admin/groups/{id}/simulate`，实时表格化呈现每个候选 Key 的准入过滤结果、有效成本倍率、经验贝叶斯 TTFT/失败率、Digamma 排队减速因子、Best-Prob 胜出概率 `<ProgressBar>` 与最终模拟排序！

### 2.4 `/keys` 下游接入密钥
- `<Table>` 展示所有下游接入 Key（名称、`sk-vrn-...` 前缀、状态 `<Switch>`、允许分组标签、模型白名单、并发上限、累计请求与缓存命中 Token、最近使用时间）。
- 新建密钥后通过 `<Modal>` **仅展示一次明文密钥**（带 `<InputGroup>` 一键复制按钮与复制成功提示），支持编辑权限与吊销。

### 2.5 `/sessions` 活跃会话与缓存亲和
- `<Table>` 实时展示内存 `otter/v2` 中活跃的 `XXH3-128` 前缀指纹会话与 OpenAI `Responses` 绑定：指纹摘要、厂商、模型、当前绑定上游 Key、空闲秒数、Hyperion 预估缓存留存率 $q(\Delta t)$ `<ProgressBar>`、命中次数，支持单条解绑或清空某 Key 下全部亲和。

### 2.6 `/logs` 请求日志与 `ScoreTrace` 显微镜
- 支持按状态（全部/成功/失败/触发对冲/命中缓存）、协议、模型、路由策略与关键字检索的分页 `<Table>`。
- 点击任意一行右侧滑出宽 `<Drawer>`：
  - 顶部摘要区（请求 ID、入站→上游协议、直通/转换标识、TTFT、总耗时、Token 构成含缓存读写、参考成本）；
  - **Attempt Trail 时间线**：逐次展示每次上游尝试（候选 Key、状态码、耗时、`ContentGate` 拦截原因、是否对冲分支及胜负）；
  - **`ScoreTrace` 决策分解表**：还原发起该请求瞬间所有候选 Key 的健康分、并发 `a/L`、预估成本、经验贝叶斯均值/方差、胜出概率与最终排序依据。
