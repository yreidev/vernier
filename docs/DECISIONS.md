# `Vernier`（游标）架构决策记录（ADR）

> 记录时间：`2026-12-02 17:18 UTC+8`

## ADR-001：后端语言、运行时状态与单二进制部署形态
- **结论**：采用 `Go 1.27` 单二进制 + 进程内无锁原子调度态（MVCC 实时统计叠层 + 每 30s 及停机 Zstd 快照持久化）+ 纯 Go `modernc.org/sqlite`（WAL 模式，默认零外部依赖，同时通过 `uptrace/bun` + `jackc/pgx/v5` 支持 `DATABASE_URL=postgres://...` 切换 PostgreSQL），前端编译产物经 `go:embed` 内嵌。
- **依据**：LLM API 转发核心瓶颈在上游百毫秒级 I/O 与长流式连接而非网关微秒级 CPU；Go 在流式并发对冲（赢家接管 `http.ResponseWriter`、败方 `context` 取消排空）与轻量服务器及本地开发环境下的秒级编译迭代上优势明显；内嵌 SQLite + 定期快照可实现零 Redis 依赖的亚微秒选路同时保证重启不丢失贝叶斯热态。

## ADR-002：协议接入与跨协议互转边界
- **结论**：原生接入 Anthropic `/v1/messages`（含 `/v1/messages/count_tokens`）、OpenAI `/v1/chat/completions`、OpenAI `/v1/responses`、Gemini `/v1beta/models/*` 及 `/v1/models`。严格遵循**同构零损直通优先（Passthrough-First）**，仅在同构上游不可用或分组启用跨协议兜底时委托 `github.com/router-for-me/CLIProxyAPI/v8/sdk/translator/builtin` 执行双向流式/非流式互转。
- **依据**：同构路径使用 `gjson`/`sjson` 原位改写 `model`，100% 保留 `thinking` 签名、`cache_control`、`reasoning`、`thoughtSignature` 等专有字段；跨协议路径复用高 Star MIT 开源转换库避免维护数千行脆弱协议代码。

## ADR-003：业务边界裁剪（聚焦转发与调度）
- **结论**：保留单管理员登录鉴权（Argon2id + HttpOnly Session Cookie）与轻量下游接入 Key 管理（名称、启停、绑定允许的路由分组、模型白名单、单 Key 并发上限、请求与 `ScoreTrace` 日志观测）。**明确不做**多用户注册、多租户组织、余额钱包、在线支付充值、兑换码与邀请返利系统。
- **运维边界**：请求日志与 `ScoreTrace` 异步批量落库，默认环形保留最近 `7 天` 或 `100,000 条`（不落盘大体积 Base64/完整对话负载）。

## ADR-004：上游凭证模型与四档路由策略
- **结论**：上游支持标准静态凭证（API Key / Bearer / Claude `setup-token`）+ 自定义 BaseURL + 自定义请求头 + 独立上游 HTTP/SOCKS5 代理 + 一键拉取 `/v1/models` + 成本倍率 `cost_multiplier`，不包含 OAuth 订阅账号自动续期。
- **路由策略**：每个路由分组支持两类共四档策略：
  - **自动（默认）**：忽略密钥静态 `priority`/`weight`，失败后在剩余候选中继续挑选，下设 **`auto_cost`（价格优先 · 默认推荐）**、**`auto_success`（成功率优先）**、**`auto_speed`（首字速度优先）**。
  - **手动（`manual`）**：严格按密钥优先级分层依次尝试，同一优先级内按权重比例无放回随机抽样。

## ADR-005：轻量实用 SDD（Spec-Driven Development）与成熟库优先
- **结论**：以 `docs/specs/` 为单一事实源（`openapi.yaml` 契约、核心 Schema、带 `INV-*` 编号的调度与门控不变量、UI 交互规范）。后端由 `oapi-codegen/v2` 生成 `StrictServerInterface`，前端由 `openapi-typescript` + `openapi-fetch` 生成类型安全客户端，通过 `make check-spec` 防止契约漂移；通用基础设施优先选用高 Star 成熟开源库（`failsafe-go`、`imroc/req/v3`、`maypok86/otter/v2`、`gonum`、`DataDog/sketches-go`、`tmaxmax/go-sse`、`tiktoken-go/tokenizer`、`coder/websocket`、`redis/go-redis/v9`、`@heroui/react` v3 + `motion` + `@number-flow/react` + `@tanstack/react-table`）。

## ADR-006：正式项目定名 `Vernier`（游标）与 Phase D 全量调度底座
- **结论**：项目正式定名为 **`Vernier`（游标）**（Go 模块 `github.com/yreidev/vernier`，入口 `cmd/vernier`，编译单二进制 `bin/vernier`，下游密钥前缀 `sk-vrn-...`，路由头 `X-Vernier-Group` / `X-Vernier-Session`，响应追踪头 `X-Vernier-Request-Id`，管理会话 Cookie `vernier_session`，默认 SQLite 文件 `DATA_DIR/vernier.db`，Redis 键前缀 `vernier:`）。
- **调度与集群策略**：默认零外部依赖单机极速内存热态；当配置 `REDIS_URL` 时自动切换至 Redis/Dragonfly 原子 Lua 共享热态（并发租约、60 桶 RPM/TPM 滑窗、最长前缀亲和与配置广播），并强制施加 `300ms` Fail-Open 熔断保护。数据面覆盖全模态（含 `/v1/embeddings`、`/v1/rerank`、`/v1/images/*`、`/v1/audio/*`、`/v1/realtime` WebSocket），并采用「成功零膨胀、报错留全尸」的 On-Error 法医诊断体系与 `/topology` 实时路由流向拓扑视图。

## ADR-007：GitHub Actions 双通道发版与看门狗自愈更新/多槽位回退机制
- **结论**：
  - **双通道发布隔离**：源码版本与内嵌 `docs/CHANGELOG.md` 为单一事实源；GitHub Actions 自动以 `${{ github.repository }}` 注入 `repoSlug`，正式版更新 `Latest` Release、滚动 `latest` 压缩包与 GHCR `:latest`/`:X.Y` 标签；预发布版（`-alpha`/`-beta`/`-rc`）仅发布 `Pre-release` 与精确镜像标签，绝不污染稳定版通道。
  - **内置看门狗监督与多槽位回退**：原始安装/镜像二进制永不覆写，在线更新存放在 `$DATA_DIR/updates/slots/<ver>/vernier`（最多保留 `active` + `previousStable` 两槽位）。升级前强制校验 `checksums.txt` SHA-256、执行 `--self-test`（前端/Changelog/内存迁移预检）并生成 SQLite `VACUUM INTO` 快照；切换后由内置轻量父进程看门狗监听子进程生命周期与 `/healthz`（20s 启动门限 + 30s 稳定期 + 5 分钟 3 次崩溃循环检测），异常时进程内秒级自动回退并保留 8 KB 崩溃日志与 `SystemEvent`；同时提供 Web 面板、CLI `--rollback` 与 `VERNIER_SAFE_MODE=1` 三路手动回退。

## ADR-008：品牌视觉标志定稿（非拟物 2D Flat-Plus 正负形「星芒准星 × V」）
- **结论**：正式选定非拟物化高阶抽象几何（Flat-Plus Vector）**方案 A：正负形「星芒准星 × V」**作为 `Vernier` 官方品牌标志，统一输出 `web/public/{logo.webp,logo.png,favicon.ico,favicon-32.png,favicon-64.png,apple-touch-icon.png}` 并接入控制台（`VernierLogo.tsx`、`AppShell.tsx`、`LoginPage.tsx`、`RoutingFlowCanvas.tsx`、`web/index.html`）与 `README.md`。
- **依据**：外轮廓为极简 2D 几何大写字母 `V`（`#4F46E5 → #2563EB → #06B6D4` 线性渐变），内部利用横向游标合度切缝与内凹圆弧在纯负空间中构筑四芒光学准星 / AI 领航星轨，兼顾单色剪影识别度、`16px–512px` 跨尺寸清晰度及现代开发者工具控制台的一致视觉气质。

## ADR-009：双因子真实进货成本倍率模型与多分组可扩展导航
- **结论**：
  - **成本倍率收敛为唯一正交双因子乘法公式**：`EffectiveCostMultiplier = Upstream.CostMultiplier × UpstreamKey.GroupMultiplier`。其中 `Upstream.CostMultiplier`（渠道成本系数，默认 `1.0`）代表站点级充值折扣或汇率系数（如 5 折充值 `0.5`），`UpstreamKey.GroupMultiplier`（上游分组倍率，默认 `1.0`）代表单把密钥在上游站点所选计费分组的标价倍率；执行「同步倍率」或「New-API 分组同步」仅更新 `GroupMultiplier`，完整保留渠道成本系数。
  - **端到端移除路由分组与绑定级倍率字段**：鉴于 [ADR-003](#adr-003业务边界裁剪聚焦转发与调度) 明确 `Vernier` 不做下游售卖计费，路由分组仅承担选路池职责，彻底移除 `route_groups.group_cost_multiplier`、`group_upstreams.cost_multiplier_override` 与 `group_keys.cost_multiplier_override`，避免与“上游分组倍率”产生概念混淆。
  - **面向 50–100+ 路由分组的控制台可扩展导航**：将 `GroupsPage` 从单行横向 Tabs 重构为左侧可搜索/按策略过滤的分组目录 + 右侧详情双栏 Master-Detail 架构（窄屏降级为可搜索下拉选择器），同步将 `TopologyPage` 分组筛选及全站多处平铺分组多选升级为可搜索有限高组件，并支持 `⌘K` 命令面板直达任意路由分组（`/groups?group=<slug>`）。

## ADR-010：全栈架构降熵、领域契约归一与可执行防回归约束
> 记录时间：`2026-12-04 12:08 UTC+8`
- **结论**：
  - **领域单一事实源（SSoT）收口**：将分散在多处的身份 ID 生成、密钥脱敏、UTF-8 截断、Taipei 时区、Client Token 生成/SHA-256 哈希、Server酱 Max 校验与已解析入口地址 `resolvedBaseUrl`、厂商归属映射与参考成本估算公式 `domain.EstimateCostUSD`（统一计入缓存读写折扣与双因子倍率），以及跨协议错误输出 `protocol.WriteError` / `protocol.GeminiStatusFromHTTP`、数据面规范执行契约 `domain.ExecutionEngine`（`ExecRequest`/`RawExecRequest`/`ExecResult`）统一收敛至 `internal/domain` 与 `internal/protocol`。
  - **消除反向耦合与无价值胶水层**：彻底解除 `internal/store -> internal/notify` 反向依赖（使 `internal/store` 仅依赖 `config` 与 `domain`）；删除 `cmd/vernier/adapters.go` 中冗余的 `ingressExecutorAdapter`，令 `ingress` 直接依赖规范接口；在 `executor` 内抽出共享辅助（`flow_common.go`、`probe_sync.go`），在 `store` 与 `admin` 内按业务域拆分为高内聚模块并删除旧单体巨型文件。
  - **前端模块化与测试环境收敛**：通过 `web/vite.config.ts` 与 `web/src/__tests__/setup.ts` 集中提供 `jsdom` 与 `CSS.escape` polyfill（移除测试文件顶行环境指令与内联垫片）；将 `UpstreamsPage`、`GroupsPage` 与 `VersionUpdateCenter` 拆分至各自 `upstreams/`、`groups/`、`version-update/` 领域子组件。
  - **机器可执行防回归门禁（`arch_test.go` + `Makefile check`）**：通过根包 `arch_test.go` 在每次 `go test ./...` 中自动校验：`internal/` 无环且严守分层依赖边界（Layer 0 零内部依赖、`store` 仅依赖 `config`/`domain`、叶包仅依赖 `domain`、`admin` 不直连 `store`/`executor`/`ingress`/`scheduler`、`internal/*` 不依赖 `cmd/*`）、手写非测试源码文件规模上限（Go `<= 2000` 行，Web `<= 1500` 行）、`gofmt` 洁净度、前端测试集中配置卫生，以及 `release.DefaultVersion == web/package.json version == docs/CHANGELOG.md` 顶版号一致性；并在 `Makefile check` 中纳入 `check-spec` 与 `vet-go`。
