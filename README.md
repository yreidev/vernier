<p align="center">
  <img src="web/public/logo.png" width="96" height="96" alt="Vernier Logo" />
</p>

# Vernier（游标）

**Vernier（游标）** 是一款单二进制、多协议 LLM 智能转发与概率调度网关，内嵌纯开源 HeroUI React v3 管理控制台。默认零外部依赖（SQLite WAL + Zstd 热态快照）开箱即用，也可通过 `DATABASE_URL` / `REDIS_URL` 平滑扩展为多实例高可用集群。

## 核心特性

- **多协议同构直通 + 跨协议互转**：原生接入 Anthropic `/v1/messages`（含离线 `count_tokens`）、OpenAI `/v1/chat/completions` 与 `/v1/responses`、Gemini `/v1beta/models/*` 及全模态端点（`/v1/embeddings`、`/v1/rerank`、`/v1/images/*`、`/v1/audio/*`、`GET /v1/realtime` WebSocket）。同构路径优先零损直通，跨密钥故障切换时自动清洗 Claude `thinking` 签名与 OpenAI `encrypted_content`。
- **贝叶斯概率调度与故障自愈**：内置价格优先（`auto_cost`）、成功率优先（`auto_success`）、首字速度优先（`auto_speed`）与手动分层加权（`manual`）四档路由策略；支持双向 60 桶 `RPM`/`TPM` 限流、有界排队、能力矩阵准入、模型与上下文超限降级链、跨分组溢出链及自定义正则错误治理规则。
- **实时路由拓扑与法医排障**：控制台提供 `/topology` 三栏实时路由流向图（含一键「账号打码」）、多维法医请求日志（覆盖 `499` 客户端取消、流式中断、入口拦截及脱敏诊断包）与系统诊断事件抽屉。
- **单机极速 / Redis 集群双模**：默认零外部依赖单机运行；配置 `REDIS_URL` 后自动切换为共享热态集群，并内置 `300ms` Fail-Open 熔断保护。
- **双通道更新与看门狗自动回退**：支持 `stable`（正式版）与 `prerelease`（测试/预发布版）双通道隔离更新；升级前执行 SHA-256 校验、`--self-test` 预检与 SQLite `VACUUM INTO` 原子备份；内置轻量父进程看门狗，新版启动异常或崩溃循环时自动秒级回退。

## 快速开始

### 1. Docker 一键运行

```bash
mkdir -p ./data && chown 10001:10001 ./data

docker run -d \
  --name vernier \
  --restart unless-stopped \
  -p 8080:8080 \
  -v "$(pwd)/data:/app/data" \
  -e ADMIN_PASSWORD="change-me-strong-password" \
  ghcr.io/yreidev/vernier:0.1.0-beta.12
```

> 首个正式版 `v0.1.0` 发布后，稳定通道将同步提供滚动镜像标签 `ghcr.io/yreidev/vernier:latest`。

启动后访问 `http://127.0.0.1:8080` 进入管理控制台，或请求 `http://127.0.0.1:8080/healthz` 检查健康状态。

### 2. Docker Compose（推荐生产使用）

```bash
ADMIN_PASSWORD="change-me-strong-password" docker compose up -d
```

> 默认拉取当前最新可用镜像 `ghcr.io/yreidev/vernier:0.1.0-beta.12`（正式版发布后切换为 `:latest`）；也可通过 `VERNIER_IMAGE` 指定任意版本标签。

### 3. Linux 原生二进制 + systemd

```bash
sudo ./scripts/install-linux.sh
```

安装脚本会自动下载对应架构（`linux/amd64` 或 `linux/arm64`）压缩包、校验 `checksums.txt` SHA-256、执行 `--self-test` 预检，并配置 `/etc/vernier/vernier.env` 与 `vernier.service`。

### 4. 从源码构建

需要 Go `1.26+`、Node.js `24+` 与 `pnpm 10`。

```bash
pnpm --dir web install --frozen-lockfile
make build
./bin/vernier
```

常用研发命令：

```bash
make test-go       # 运行后端单元测试
make test-web      # 前端类型检查与 Vitest 单测
make test-actions  # 校验 CI 发布策略脚本与单测
make check         # 全量校验
```

## 常用环境变量

| 变量名 | 默认值 | 说明 |
| --- | --- | --- |
| `ADDR` | `:8080` | 监听地址与端口 |
| `DATA_DIR` | `./data` | 数据目录（存放 `vernier.db`、`.master.key`、在线更新槽位与备份） |
| `ADMIN_PASSWORD` | `admin123` | 管理员登录密码（**生产环境务必修改**） |
| `ENCRYPTION_KEY` | 自动生成 | 32 字节主密钥（64 位 Hex 或 Base64）；未设置时自动持久化于 `$DATA_DIR/.master.key` |
| `SESSION_SECRET` | 派生自加密主密钥 | 管理员会话 Cookie 签名密钥 |
| `DATABASE_URL` | 空（SQLite WAL） | 可选 PostgreSQL DSN（`postgres://...`） |
| `REDIS_URL` | 空（单机模式） | 可选 Redis/Dragonfly 连接串（如 `redis://127.0.0.1:6379/0`） |
| `REDIS_FAILOPEN_MS` | `300` | Redis 操作超时熔断降级阈值（毫秒） |
| `LOG_RETENTION_DAYS` | `7` | 请求日志环形保留天数 |
| `LOG_MAX_ROWS` | `100000` | 请求日志最大保留条数 |
| `UPDATE_CHECK_ENABLED` | `true` | 是否开启后台版本更新检查 |
| `UPDATE_CHANNEL` | 自动（正式版 `stable` / 预发布版 `prerelease`） | 更新通道：`stable`（仅正式版）或 `prerelease`（含 `alpha`/`beta`/`rc`）；未显式设置时正式版默认 `stable`，预发布版默认跟随 `prerelease` |
| `UPDATE_REPO` | 构建注入 | 覆盖 GitHub 仓库标识（`owner/repo`） |
| `UPDATE_MIRROR_PREFIX` | 空 | 可选 GitHub 下载镜像前缀（如 `https://ghfast.top/`） |
| `VERNIER_SAFE_MODE` | 空 | 设为 `1` 时跳过所有在线更新槽位，强制以原始基础二进制冷启动 |

## 更多文档

- [部署、双通道更新与故障回退指南](docs/deployment.md)
- [更新日志（Changelog）](docs/CHANGELOG.md)
- [架构决策记录（ADR）](docs/DECISIONS.md)
