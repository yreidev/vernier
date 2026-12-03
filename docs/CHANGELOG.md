# 更新日志（Changelog）

本文件记录 `Vernier`（游标）每个发布版本的用户可见变更，遵循 [Keep a Changelog](https://keepachangelog.com/zh-CN/1.1.0/) 与 [语义化版本 2.0.0](https://semver.org/lang/zh-CN/) 规范。

- **正式版**（如 `0.1.0`、`0.2.0`）：面向所有 `stable` 通道用户，自动发布 GitHub `Latest` Release、滚动 `latest` 安装包与 GHCR `:latest` 镜像。
- **预发布版**（如 `0.2.0-beta.1`、`0.2.0-rc.1`）：面向 `prerelease` 通道用户，仅发布 `Pre-release` 与精确镜像标签，不影响正式版用户。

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
