# 更新日志（Changelog）

本文件记录 `Vernier`（游标）每个发布版本的用户可见变更，遵循 [Keep a Changelog](https://keepachangelog.com/zh-CN/1.1.0/) 与 [语义化版本 2.0.0](https://semver.org/lang/zh-CN/) 规范。

- **正式版**（如 `0.1.0`、`0.2.0`）：面向所有 `stable` 通道用户，自动发布 GitHub `Latest` Release、滚动 `latest` 安装包与 GHCR `:latest` 镜像。
- **预发布版**（如 `0.2.0-beta.1`、`0.2.0-rc.1`）：面向 `prerelease` 通道用户，仅发布 `Pre-release` 与精确镜像标签，不影响正式版用户。

## [0.1.0-beta.12] - 2026-12-07

修复 `openai_responses` 协议拨测请求体格式与流式 SSE 响应解析兼容性，并消除后台自愈探活与手动拨测重复调用 `RecordProbeResult` 引发的双倍扣分与 2 分钟冷却无限续期死循环。

### 健康探活与调度修复
- **兼容严格校验的 `openai_responses` 拨测请求与 SSE 响应**：将 `/v1/responses` 拨测负载由字符串简写改为标准消息数组 `input` 并显式启用 `stream: true`，同时支持校验 `HTTP 200` JSON 与 `text/event-stream` SSE 流响应（含空流、`response.failed` 与 `response.error.message` 提取）及 `20s` 默认拨测超时。
- **优先选用密钥级 `ModelAllowlist` 拨测模型**：当上游未显式指定 `ProbeModel` 时，优先从当前密钥的 `ModelAllowlist` 挑选轻量文本模型再回退至渠道 `SupportedModels`，避免受限白名单密钥因探测越权模型误判失败。
- **消除重复扣分与后台自愈冷却无限续期死循环**：后台自愈探活器（`Prober`）仅在拨测成功时解除既有冷却，失败时不再叠加额外探活惩罚或重置 2 分钟冷却窗口，确保冷却到期后自然退出轮询；管理端手动拨测接口复用 `Engine.ProbeKey` 单次健康状态更新结果，保留 `400/404/422` 参数/单模型错误不封禁整把密钥的保护语义。

## [0.1.0-beta.11] - 2026-12-06

修复控制台手动路由与自定义错误规则中的优先级排序方向矛盾，对齐请求日志拦截阶段中文映射枚举，消除外层 `NODE_ENV=production` 导致 Vitest 运行 React 19 单测失败的兼容性问题，并同步全套架构规格、OpenAPI 标签与部署文档。

### 控制台与测试修复
- **统一优先级降序展示与排序**：修正 `GroupBindingsSection` 手动策略联动横幅与 `ErrorRulesDrawer` 表单标签、客户端列表排序及预设模板刻度，全部对齐后端 `priority DESC`（数值越大越先调度/匹配）的真实语义，并补充 `ErrorRulesDrawer` 与 `RoutingStrategyPicker` 回归测试。
- **请求日志拦截阶段映射对齐后端 SSoT**：将 `REJECT_STAGE_META` 完整对齐后端 `internal/ingress` / `internal/executor` 实际写入的 9 类 `reject_stage` 枚举（`auth`、`group_acl`、`payload_parse`、`model_acl`、`client_concurrency`、`client_ratelimit`、`no_candidates`、`executor_unavailable`、`client_disconnect`），移除未匹配旧键并补齐 `LogsPage` 列表与详情抽屉渲染测试。
- **修复 `NODE_ENV=production` 下 Vitest 兼容**：在 `web/vite.config.ts` 中针对测试模式归一 `NODE_ENV=test`，避免外层环境变量携带 `NODE_ENV=production` 时 React 19 加载生产包触发 `React.act is not a function`，且不影响生产构建与开发服务器。

### 规格与文档对齐
- **架构规格与 OpenAPI 同步**：同步 `docs/specs/01~04` 至当前最新代码事实（`006` 迁移与 `model_prices.source`、`app_settings` 键名、跨协议 `PromptCacheHitRatio` 口径、`GET /v1/realtime` 协议与 `beta.10` 流终态收尾门控、Admin SSE 路由 `GET /api/admin/events` 及近期控制台能力），为 `openapi.yaml` 的 5 个系统版本/更新接口补全 `tags: [system]`。
- **历史记录与部署文档修正**：修正 `DECISIONS.md`（Go 1.26）、`CHANGELOG.md`（`beta.7` 中 `/api/admin/events` 路径）、`README.md`（`UPDATE_CHANNEL` 预发布默认通道说明与镜像标签）、`docker-compose.yml` 与 `docs/deployment.md` 版本示例。

## [0.1.0-beta.10] - 2026-12-06

修复流式与跨协议流响应正常完结后因下游立即关闭连接被误判为 `499 client_canceled` 的竞态问题，消除跨协议转 `openai_chat` 等待远端上游关闭 TCP EOF 才补发 `[DONE]` 的尾延迟。

### 数据面与流式收尾修复
- **终态事件即时收尾与防误判 `499`**：在 `GatedStream.CommitAndRelay` 中识别协议终态事件（`[DONE]`、`openai_responses` 的 `response.completed` / `response.incomplete`、`anthropic` 的 `message_stop`）；跨协议目标为 `openai_chat` 时于终态事件写出后立即补发唯一的 `data: [DONE]\n\n` 并 `Flush`，终态无错送达后若下游先于远端上游 EOF 断开连接，按正常完结返回 `nil`。
- **仅在实际转发报错时归类客户端取消**：修正 `Engine` 与 `raw_relay` 在 `relayErr == nil` / `writeErr == nil` 时仍检查收尾阶段 `ctx.Err()` 的缺陷，避免同机反向代理（如 New API / GGAPI）读到 `[DONE]` 立即断开连接时将已完整送达的 `200` 响应覆盖为 `499 client_canceled`；真正的流中途断连仍正常记录 `499` 且不误罚上游密钥。

## [0.1.0-beta.9] - 2026-12-05

接入 CCHP 远程价格目录（`cchp.pricing-table/v1` 及站点公开 `/api/public/catalog/models`）流式同步与手动覆盖保护，修复运行概览零请求窗口误报 `错误 100.0%` 的显示问题，并将 GitHub Actions 工作流全面升级至 Node 24 运行时。

### 成本单价目录与路由匹配增强
- **CCHP 远程价格表自动与手动同步**：`model_prices` 新增 `source`（`manual` / `catalog` / `seed`）与后台定时同步配置（默认拉取 `https://cch-plus.com/pricing/v1/models.json`，启动后自动首轮拉取并按间隔定期刷新）；采用 `json.Decoder` 流式逐条解析大容量目录 JSON，精确折算 `input_per_million`、`output_per_million`、`cache_read_ratio` 与 `cache_write_ratio`，同时保留用户手动覆盖规则不被远程同步冲回。
- **日期快照后缀自动归一匹配**：路由快照 `matchPriceNormalized` 在精确模型名未命中时，优先自动剥离 `-YYYYMMDD` / `-YYYY-MM-DD` 日期后缀匹配基础模型单价，再回退通配符规则。
- **单价管理抽屉升级**：`ModelPricesDrawer` 新增远程价格表 URL、自动同步开关、间隔设置、立即同步按钮、目录版本状态展示，以及按关键字搜索、按规则来源筛选和渐进分页加载。

### 控制台与构建流水线修复
- **运行概览空窗口中性占位**：修复 `OverviewPage` 在选定时间窗口内 `totalRequests === 0` 时将请求成功率渲染为红色 `0%` / `错误 100.0%` 的误报问题，无流量时统一显示中性占位 `—` 与 `暂无请求`。
- **GitHub Actions 升级至 Node 24**：将 `ci-release.yml` 与 `docker-ghcr.yml` 中全部官方 Action 升级至原生 `node24` 主版本，消除 Node.js 20 弃用警告。

## [0.1.0-beta.8] - 2026-12-05

统一跨协议 Prompt Cache 命中率计算口径，并在控制台请求日志列表与详情抽屉中新增单条请求的缓存命中率百分比展示。

### 调度器与领域修复
- **跨协议缓存命中率单一事实源（SSoT）**：在 `internal/domain` 新增 `PromptCacheHitRatio` 并在 `Observation` 中携带 `UpstreamProtocol`；`anthropic` 固定以 `inputTokens + cacheReadTokens + cacheWriteTokens` 为总输入分母（修复 `cache_read <= input`、含 `cache_write` 以及首轮纯 `cache_write` 冷请求未记录 `0%` 样本的分母偏差），`openai_chat` / `openai_responses` / `gemini` 以已包含缓存的 `inputTokens` 为分母。
- **全链路缓存读写观测上报补齐**：`Engine`、`raw_relay` 与 `realtime_ws` 上报调度观测时统一携带上游协议及完整 `CacheReadTokens` / `CacheWriteTokens`。

### 控制台与可观测性增强
- **请求日志单条缓存命中率展示**：`/logs` 列表「Token / 成本」列与详情抽屉「Token 构成」卡片新增按协议口径折算的单条缓存命中率百分比展示（有命中时绿色高亮，冷请求显示 `0%`，0 token 异常/拦截请求自动隐藏）。

## [0.1.0-beta.7] - 2026-12-04

修复 `openai_responses` 长思考与工具调用流的预缓冲误杀（`fake_200_empty_stream`）、在线自升级与退出时控制台 SSE 长连接阻塞优雅关闭超时，以及控制台全页面 HeroUI v3.2 `<Switch>` 结构对齐问题。

### 数据面与协议门控修复
- **`openai_responses` 长思考流预缓冲防误杀**：将 `ContentGate` 的 `PrebufferEvents` 默认上限由 `8` 提升至 `128`，使纯保活帧（`ping` / `keepalive` / `heartbeat`）在流式与流转非流聚合中仅计入 `10 MiB` 字节上限而不消耗前置事件配额，并补全 `IsValidStreamEvent` 对自定义工具增量（如 Codex `apply_patch` 的 `response.custom_tool_call_input.delta`、`mcp_call_arguments.delta`、`refusal.delta`）、工具动作类 `response.output_item.added`、含 `encrypted_content` 或非空摘要的 `response.output_item.done` 及带输出项 `response.incomplete` 的有效帧识别。

### 控制面与控制台修复
- **优雅关闭立即释放活跃 SSE 连接**：`admin.Server` 新增 `Shutdown()` 关闭广播通道并注册至 `http.Server.RegisterOnShutdown`，使活跃的 `/api/admin/events` SSE 客户端连接在在线自升级或进程退出时立即退出，消除此前固定拖满 15 秒优雅关闭超时的阻塞问题。
- **HeroUI v3.2 `<Switch>` 槽位结构统一与守护**：修正控制台全部抽屉、弹窗与页面的 `<Switch>` 组件结构（`<Switch.Control>` 置于 `<Switch.Content>` 内，`<Description>` 作为同级兄弟节点），并在 `arch_test.go` 新增 `TestHeroUISwitchAnatomy` 架构防回归检查。

## [0.1.0-beta.6] - 2026-12-04

完成全栈架构降熵治理、领域单一事实源（SSoT）归一、前后端核心模块拆解与可执行架构防回归守护，并修复 Server酱 Max 回调预览域名及入口计费缓存折扣偏差。

### 问题修复与规范归一
- **Server酱 Max 入口域名 SSoT 修复**：`ServerChanMaxSettingsView` 新增后端解析字段 `resolvedBaseUrl`，控制台 `NotificationSettingsDrawer` 直接展示服务端计算的真实 `.max.ft07.com` 推送端点，消除此前硬编码 `.push.ft07.com` 的前后不一致问题。
- **计费与错误响应权威收口**：全链路统一使用 `domain.EstimateCostUSD`（计入 Prompt Cache 读写折扣与渠道×分组双因子成本倍率）计算参考费用，同步修正数据面入口日志未扣减缓存折扣的偏差；跨协议错误输出收敛至 `protocol.WriteError`。

### 架构治理与可维护性提升
- **依赖解耦与领域归一**：将身份 ID 生成、密钥脱敏、UTF-8 截断、Taipei 时区、Client Token 哈希与执行契约 `domain.ExecutionEngine`（`ExecRequest`/`RawExecRequest`/`ExecResult`）收敛至 `internal/domain`，彻底消除 `internal/store -> internal/notify` 反向依赖及 `cmd/vernier` 冗余适配器。
- **核心巨型模块拆解**：按业务边界拆分 `internal/store`（6 个持久域模块）、`internal/admin`（7 个控制面域模块）、`internal/executor`（抽出 `probe_sync.go` 与 `flow_common.go`），并将前端 `UpstreamsPage`、`GroupsPage`、`VersionUpdateCenter` 拆分为领域子组件，同时在 `web/vite.config.ts` 集中统一 Vitest 测试环境配置。
- **可执行防回归守护（`arch_test.go` & `Makefile`）**：新增包分层与无环依赖检查、非测试手写源码行数预算门限、`gofmt` 检查与三端版本号一致性校验（`release.DefaultVersion == web/package.json == docs/CHANGELOG.md`），并在 `Makefile check` 纳入 `check-spec` 与 `go vet`。

## [0.1.0-beta.5] - 2026-12-04

新增上游渠道与密钥全市场余额检测、原生 Claude Code Hub（`cch`）渠道适配、Server酱 Max 告警推送与交互回调，以及请求日志上游渠道展示能力。

### 余额检测与原生 `cch` 适配
- **全平台余额适配体系**：内置支持 `new_api`（`/api/status` 动态汇率、`/api/user/self` + `/api/token/`、`/api/usage/token/` `unlimited_quota` 防负值保护、`hard_limit_usd >= 100000000` 哨兵识别及 `credit_grants`）、`sub2api`（`/v1/usage`）、`cchp`（`/v1/cchp/account`）、`cch`、`litellm`（`/key/info` & `/user/info`）、`crs`（`/apiStats/api/user-stats`）、主流直连供应商（DeepSeek、OpenRouter、SiliconFlow、Moonshot、MiniMax Token Plan、智谱 Coding Plan、xAI、Novita AI、302.AI、AIProxy、OpenAI-SB、CloseAI）及 Tier 3 自定义 HTTP JSONPath 适配器。
- **原生 Claude Code Hub（`cch`）适配器**：支持 `/api/auth/login` 会话登录与 `auth-token` Cookie 缓存自动续期、`getMyQuota` 10 维度限额窗口解析，以及 `getMyUsageLogsBatchFull` 近 24 小时加权倍率自动同步，无需额外代理服务。
- **安全与聚合规则**：单次/全量巡检受 singleflight 与并发/节流（并发 4、间隔 >=200ms）保护；瞬时异常自动保留上次成功余额与时间戳；保留各数据源原币种展示并区分账号共享型（多 Key 去重取代表值）与单密钥独立型；可选按渠道开启有限额度耗尽自动禁用（绝不因无限额或查询报错误禁）。

### Server酱 Max 推送与交互回调
- **告警通知引擎**：支持通过环境变量 `SERVERCHAN_SENDKEY` 或控制台数据库 AES-GCM 加密配置 `SendKey`，按 UID 自动匹配入口地址，支持多条变动汇总 Markdown 表格、同密钥冷却防抖、Tag 校验与一键发送测试推送。
- **ActionMotion 签名交互回调**：配置公网 HTTPS 回调域名后可下发 HMAC 签名的 `sccall://` 按钮，通过 `/api/scmax/action` 远程触发「立即复检全部余额」或「禁用指定密钥」。

### 控制台与请求日志增强
- **上游渠道控制台**：新增渠道与密钥级余额状态徽章、分窗口限额弹窗细节、一键检测/全部巡检操作、右上角 Server酱 Max 告警设置抽屉，以及单渠道「余额检测与自动告警」和自定义 HTTP 适配表单。
- **请求日志与故障归因**：`/logs` 表格新增「上游渠道」列与「策略 / 分组」副标签；执行器在所有尝试失败后自动回填最后/有效尝试的上游渠道与密钥标识，便于快速排查失败来源。

## [0.1.0-beta.4] - 2026-12-03

修复 `openai_responses`（`FormatCodex`）上游非流式请求兼容性与跨协议响应翻译失败兜底逻辑。

### 协议桥接与非流式兼容
- **仅流式 Codex 上游非流式生成合成**：`Engine.Execute` 与 `ContentGate.CollectResponsesStreamAsNonStream` 对非流式生成类请求路由至 `openai_responses` 上游时强制设置 `stream: true` 发起上游调用，在首包门控下读取 SSE 事件流并从 `response.completed` / `response.incomplete` 聚合还原标准 Responses JSON。
- **Codex 非流式响应自动包装与显式报错**：`Bridge.TranslateNonStreamResponse` 自动将无外层 `type` 包装的直接 Responses JSON 包装为 `response.completed` / `response.incomplete` 后再交由下游协议翻译器处理，并对空翻译结果返回显式错误。
- **非透传非流式翻译失败明确返回 `502`**：`Engine.Execute` 在非透传非流式翻译失败或返回空体时通过 `writeGatewayError` 返回 HTTP `502`（`translation_error`），不再泄漏未翻译原始上游响应。

## [0.1.0-beta.3] - 2026-12-03

重构双因子真实进货成本倍率模型，并全面升级大规模多路由分组控制台扩展性。

### 核心调度与数据模型
- **双因子真实进货成本模型（ADR-009）**：将原 5 处层级混杂的倍率字段统一收敛为唯一正交乘积公式 `EffectiveCostMultiplier = Upstream.CostMultiplier × UpstreamKey.GroupMultiplier`，渠道充值折扣与密钥所属上游分组倍率彻底解耦。
- **单向比率同步保真**：`SyncKeyRatio` 与 New-API 托管分组同步仅更新密钥的 `upstream_keys.group_multiplier`，不再覆盖所属渠道的统一充值折扣/汇率系数。
- **精简路由分组职责**：端到端移除 `route_groups.group_cost_multiplier`、`group_upstreams.cost_multiplier_override` 与 `group_keys.cost_multiplier_override`，并在 `UpstreamKeyView` 新增只读计算字段 `effectiveCostMultiplier`。
- **双栈无损迁移**：新增 `004_two_factor_cost_multiplier.sql`（兼容 SQLite 3.35+ 与 PostgreSQL），升级时自动按旧规则保留存量密钥实际有效成本倍率不变。

### 控制台与多分组体验
- **路由分组双栏 Master-Detail 布局**：`/groups` 移除易溢出的单行横向 Tab，桌面端升级为吸顶可搜索/可按策略筛选的左侧分组目录与右侧详情工作区（窄屏降级为可搜索下拉选择器），支持 `?group=<slug>` 直达并接入 `⌘K` 命令面板检索直达。
- **大规模多分组选择器**：新增统一可搜索、已选摘要置顶、限高纵向滚动的 `GroupMultiSelectField` 组件，接入上游单密钥编辑、批量设置所属分组及下游访问密钥分组限制弹窗，轻松承载 50～100+ 路由分组。
- **拓扑筛选与显示细节优化**：`/topology` 将横向全铺分组 Tab 升级为「搜索 + 下拉 + 仅看活跃流转」工具栏；全站分组名称与 `slug` 一致时不再重复渲染冗余括号；修复倍率 `NumberField` 精确小数输入被 `step` 取整的问题并增加公式实时预览。

## [0.1.0-beta.2] - 2026-12-03

优化双通道发版策略与在线自更新检测准确性。

### 发布与自愈更新
- 在线更新检查优先拉取 GitHub Releases 正式接口并校验 `checksums.txt` 与当前平台压缩包就绪状态，消除构建窗口期提前曝光导致的下载 `404` 风险（API 限流时自动回退 `CHANGELOG.md`）。
- 未显式指定 `UPDATE_CHANNEL` 时，预发布版本二进制自动默认订阅 `prerelease` 通道，正式版二进制默认订阅 `stable` 通道。
- CI `release-policy.sh` 增加预发布版本号倒退硬拦截，防止正式版或更高 RC 发布后误发低优先级预发布标签。
- `scripts/install-linux.sh` 在首个正式版发布前拉取 `latest` 遇 `404` 时自动回退安装最新可用预发布版本。

## [0.1.0-beta.1] - 2026-12-03

Vernier（游标）首个公开预发布测试版本（Beta 1）：单二进制多协议 LLM 智能转发与概率调度网关。

### 核心调度与协议
- 原生接入 Anthropic `/v1/messages`（含离线 `count_tokens`）、OpenAI `/v1/chat/completions`、OpenAI `/v1/responses`、Gemini `/v1beta/models/*` 及全模态端点（`/v1/embeddings`、`/v1/rerank`、`/v1/images/*`、`/v1/audio/*`、`GET /v1/realtime` WebSocket 双向代理）。
- 同构直通优先（Passthrough-First）叠加跨协议无损互转，支持跨密钥故障切换时的 Claude `thinking` 签名与 OpenAI `encrypted_content` 自动清洗。
- 内置贝叶斯概率调度内核（价格优先 / 成功率优先 / 首字速度优先 / 手动分层加权）、有界等待队列、双向 60 桶滑动窗口 `RPM`/`TPM` 限流、能力矩阵准入、模型/上下文超限降级链与跨路由分组溢出链。
- 支持 JSON-Path 参数与请求头覆写、自定义正则错误治理规则、密钥级多分组绑定与 CCHP / Sub2API / New-API 两层倍率及受管分组同步。
- 默认零外部依赖单机极速运行（SQLite WAL + Zstd 热态快照）；可选配置 `REDIS_URL` 平滑升级多实例集群热态并具备 300ms Fail-Open 熔断保护。

### 控制台与排障体验
- 内嵌纯开源 HeroUI React v3 控制台，提供运行概览、`/topology` 三栏实时路由流向图（含一键「账号打码」）、多维法医请求日志（覆盖 499 / 流式断流 / 入口拒绝与 16 KB 脱敏诊断包）与系统诊断事件抽屉。
- 全局配置页面支持悬浮未保存底栏与路由/抽屉/标签页离开拦截确认。

### 发布与自愈更新
- 内置双通道（`stable` 稳定版 / `prerelease` 测试预发布版）更新检查、SHA-256 校验与 `--self-test` 预检、升级前 SQLite `VACUUM INTO` 原子快照。
- 内置轻量父进程看门狗（Watchdog Supervisor）：新版启动失败、`/healthz` 超时或短时间崩溃循环时自动回退至上一稳定版或初始基础版并记录崩溃取证，同时提供 Web 面板与 CLI（`--rollback`）手动一键回退。
