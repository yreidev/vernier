# Vernier（游标）部署、更新与故障回退指南

本文涵盖 Vernier 的生产部署方式（Docker、Docker Compose、Linux systemd）、双通道发布与在线自更新机制，以及看门狗自动回退与三路手动回退操作。

---

## 1. Docker 单容器部署

官方多架构镜像（`linux/amd64`、`linux/arm64`）发布在 GitHub Container Registry（GHCR）：

- **正式版标签（`stable`）**：`:latest`、`:main`、`:<X.Y.Z>`、`:<X.Y>`、`:<X>`、`:sha-<commit>`
- **预发布版标签（`prerelease`）**：仅推送精确版本标签（如 `:0.2.0-rc.1`），**绝不**覆盖 `:latest`、`:main`、`:<X.Y>` 或 `:<X>`

容器默认以非 root 用户 `app`（`UID 10001` / `GID 10001`）运行，数据统一持久化在 `/app/data`（包含 SQLite 数据库、自动生成的 `.master.key` 以及在线更新槽位 `/app/data/updates/`）。

```bash
# 1. 准备数据目录并授权给 UID 10001
mkdir -p /srv/vernier/data
chown -R 10001:10001 /srv/vernier/data

# 2. 启动容器
docker run -d \
  --name vernier \
  --restart unless-stopped \
  -p 8080:8080 \
  -v /srv/vernier/data:/app/data \
  -e ADMIN_PASSWORD="your-strong-password" \
  -e UPDATE_CHECK_ENABLED="true" \
  -e UPDATE_CHANNEL="stable" \
  ghcr.io/yreidev/vernier:latest

# 3. 验证健康状态
curl -fsS http://127.0.0.1:8080/healthz
```

> **提示**：镜像内建 `HEALTHCHECK`（每 30 秒检查 `http://127.0.0.1:8080/healthz`），基础二进制 `/app/vernier` 保持只读不可变，在线自更新下载的新版本存放在挂载卷 `/app/data/updates/slots/<version>/vernier`。当你重新拉取更新的 Docker 镜像时，Vernier 会自动识别镜像基础版本更高并清理旧的在线更新槽位。

---

## 2. Docker Compose 部署

仓库根目录提供了生产级 [`docker-compose.yml`](../docker-compose.yml)。

### 2.1 单机模式（零外部依赖，SQLite WAL）

```bash
mkdir -p ./data && chown -R 10001:10001 ./data

cat <<'EOF' > .env
VERNIER_IMAGE=ghcr.io/yreidev/vernier:latest
VERNIER_PORT=8080
ADMIN_PASSWORD=your-strong-password
UPDATE_CHECK_ENABLED=true
UPDATE_CHANNEL=stable
EOF

docker compose up -d
```

如需升级镜像：

```bash
docker compose pull && docker compose up -d
```

### 2.2 多实例集群模式（可选 Redis + PostgreSQL）

在多实例部署场景下，配置 `DATABASE_URL`（PostgreSQL）与 `REDIS_URL`（Redis/Dragonfly）即可启用共享并发租约、60 桶 `RPM`/`TPM` 限流与配置变更广播；若 Redis 出现抖动，内置 `REDIS_FAILOPEN_MS`（默认 `300ms`）会自动熔断降级至本地内存热态以保障业务不中断。

取消 `docker-compose.yml` 中 `redis` 服务区块与 `volumes` 的注释，并在 `.env` 中配置 `REDIS_URL=redis://redis:6379/0` 后启动：

```bash
docker compose --profile cluster up -d
```

---

## 3. Linux 原生二进制 + systemd 部署

### 3.1 使用安装脚本一键部署

```bash
# 安装最新稳定滚动版（latest）
sudo ./scripts/install-linux.sh --repo yreidev/vernier

# 安装指定正式版或预发布版
sudo ./scripts/install-linux.sh --repo yreidev/vernier --version v0.2.0
sudo ./scripts/install-linux.sh --repo yreidev/vernier --version v0.2.0-rc.1

# 网络受限环境可指定镜像前缀
sudo ./scripts/install-linux.sh --repo yreidev/vernier --mirror https://ghfast.top/
```

脚本执行步骤：
1. 自动识别 `linux/amd64` 或 `linux/arm64`，从 GitHub Releases 下载对应压缩包与 `checksums.txt`。
2. 强制比对 SHA-256 校验和，不匹配立即中止。
3. 预执行 `vernier --self-test` 验证内嵌前端、Changelog 与内存迁移状态。
4. 备份既有 `/usr/local/bin/vernier` 至 `/usr/local/bin/vernier.prev`，并原子替换二进制。
5. 创建 `vernier` 系统用户、`/var/lib/vernier` 数据目录、`/etc/vernier/vernier.env` 配置文件（不覆盖已有配置），安装并启用 `vernier.service`。

### 3.2 配置文件与常用运维命令

编辑环境配置 `/etc/vernier/vernier.env`（修改后重启生效）：

```ini
ADDR=:8080
DATA_DIR=/var/lib/vernier
ADMIN_PASSWORD=your-strong-password
UPDATE_CHECK_ENABLED=true
UPDATE_CHANNEL=stable
# UPDATE_MIRROR_PREFIX=https://ghfast.top/
```

systemd 常用操作（服务模板位于 [`deploy/systemd/vernier.service`](../deploy/systemd/vernier.service)）：

```bash
sudo systemctl status vernier
sudo systemctl restart vernier
sudo journalctl -u vernier -f
```

> **安全加固注意**：`vernier.service` 启用了 `ProtectSystem=strict` 与 `ReadWritePaths=/var/lib/vernier`，但**未对 `/var/lib/vernier` 设置 `NoExecPaths`**，以允许内置看门狗执行 `/var/lib/vernier/updates/slots/<version>/vernier` 中的在线升级版本。

---

## 4. 双通道更新机制（`stable` / `prerelease`）

Vernier 在发版流水线与客户端更新器两端实施严格的双通道隔离：

| 通道 | 适用版本号示例 | GitHub Release | 滚动 `latest` 下载链接 | GHCR Docker 标签 |
| --- | --- | --- | --- | --- |
| **`stable`（正式版）** | `0.1.0`、`0.2.0` | 正式 Release（`Latest` 徽章） | 更新 `releases/download/latest/vernier-*.tar.gz` | `:0.2.0`、`:0.2`、`:0`、`:latest`、`:main`、`:sha-*` |
| **`prerelease`（预发布版）** | `0.2.0-beta.1`、`0.2.0-rc.1` | 标记为 `Pre-release`（不抢占 `Latest`） | **绝不触碰** | **仅** `:0.2.0-rc.1` |

### 在线更新安全流水线（Linux / macOS）

在控制台左下角点击版本号打开「版本管理与故障回退」，可随时切换更新通道（`稳定版` / `测试预发布版`）或执行一键升级：

1. **下载与 SHA-256 校验**：拉取目标版本的 `checksums.txt` 与对应平台 `.tar.gz`，流式校验 SHA-256。
2. **预检（`--self-test`）**：在独立临时目录启动新二进制执行 `--self-test`，确认前端静态资源、内嵌 Changelog 与内存数据库迁移全部通过。
3. **升级前数据库快照**：若使用 SQLite，通过在线原子 `VACUUM INTO` 在 `$DATA_DIR/updates/backups/` 生成升级前完整快照（默认保留最近 3 份）。
4. **双槽位落盘**：写入 `$DATA_DIR/updates/slots/<version>/vernier`（最多保留 `activeVersion` 与 `previousStableVersion` 两个槽位），原始安装二进制或镜像内 `/app/vernier` 永不覆写。
5. **优雅排空切换**：等待在途请求与流式响应排空后切换至新版本，并由内置看门狗接管监控。

> Windows 平台暂不支持进程内在线热替换，控制台会自动提供手动下载与替换指引。

---

## 5. 看门狗自动回退与三路手动回退

### 5.1 自动看门狗（Watchdog Supervisor）

启用在线升级后，Vernier 的轻量父进程看门狗会持续守护子进程并在 `$DATA_DIR/updates/manifest.json` 维护健康状态：

- **启动门限**：新版本启动后需在 **20 秒** 内通过 `/healthz` 就绪探针（返回 `200 OK` 且版本匹配），否则判定启动失败。
- **稳定期验证**：通过就绪后持续稳定运行 **30 秒** 才标记为 `Stable`；稳定前连续失败达到阈值（默认 2 次）立即自动回退。
- **崩溃循环保护**：即便已进入稳定态，若 **5 分钟内崩溃达到 3 次**，看门狗仍会触发自动回退。
- **智能 SQLite 恢复**：自动回退时若检测到新版本已推进数据库迁移版本或 `PRAGMA quick_check` 异常，会自动恢复升级前的 SQLite 快照（并将异常库另存为 `.failed-<ts>.bak` 备查）。
- **取证留痕**：自动回退后记录最多 8 KB 崩溃日志尾（`crashLogTail`）与系统事件，控制台顶部会展示醒目的自动回退横幅与取证详情。

### 5.2 手动回退 1：Web 控制台一键回退

1. 点击侧边栏左下角版本号打开「版本管理与故障回退」弹窗。
2. 在「手动回退」区块选择目标版本：**上一稳定版（推荐）** 或 **初始基础版**。
3. 如升级涉及跨库结构变更导致数据异常，可勾选 **「同时恢复升级前的 SQLite 数据快照」**（默认关闭，仅回退程序以保留升级期间的新数据）。
4. 点击 **「回退并平滑重启」**，确认后网关将自动排空流量并切换回目标版本。

### 5.3 手动回退 2：CLI `--rollback` 与脚本回退

适用于控制台无法访问、需要 SSH 直接介入的场景：

```bash
# 1. 回退至上一稳定版（若看门狗正在运行，会自动发送 SIGUSR2 热切）
DATA_DIR=/var/lib/vernier /usr/local/bin/vernier --rollback

# 2. 指定回退至初始基础版，并同步恢复升级前的 SQLite 快照
DATA_DIR=/var/lib/vernier /usr/local/bin/vernier --rollback --rollback-target=base --restore-db

# 3. 使用 Linux 安装脚本回退（自动识别在线槽位回退或恢复 /usr/local/bin/vernier.prev）
sudo ./scripts/install-linux.sh --rollback
sudo ./scripts/install-linux.sh --rollback --rollback-target base --restore-db
```

Docker 容器内也可直接执行：

```bash
docker exec -it vernier /app/vernier --rollback
```

### 5.4 手动回退 3：逃生安全模式（`VERNIER_SAFE_MODE=1`）

当极端情况下连槽位元数据或更新器本身都不可用时，设置环境变量 `VERNIER_SAFE_MODE=1` 可**完全绕过看门狗与所有在线更新槽位**，强制以原始基础二进制（镜像内置 `/app/vernier` 或宿主 `/usr/local/bin/vernier`）直接冷启动：

- **Docker / Compose**：在 `.env` 或 `-e` 中添加 `VERNIER_SAFE_MODE=1` 并重建/重启容器。
- **systemd**：在 `/etc/vernier/vernier.env` 中取消 `VERNIER_SAFE_MODE=1` 注释后执行 `sudo systemctl restart vernier`。

恢复正常并清理异常槽位后，移除 `VERNIER_SAFE_MODE=1` 重启即可恢复正常守护模式。

---

## 6. 维护者发版说明

Vernier 采用 **源码版本号 + `docs/CHANGELOG.md` 单一事实源** 自动发版，推送 `main` 分支后由 GitHub Actions 自动完成测试、五平台构建、GHCR 多架构镜像推送与 GitHub Release 发布：

1. 更新 `internal/release/version.go` 中的 `DefaultVersion`（正式版如 `0.2.0`，预发布版如 `0.2.0-rc.1`）。
2. 在 `docs/CHANGELOG.md` 顶部新增对应 `## [0.2.0] - YYYY-MM-DD` 章节（CI 会强校验版本条目存在并内嵌到二进制中）。
3. 合并并推送至 `main` 分支：
   - 推送串行化（`concurrency.group: vernier-publications`, `cancel-in-progress: false`），不会丢弃并发合并。
   - 若版本未变更，CI 自动跳过重复创建版本化 Release，避免覆写既有不可变资产。
   - 若对历史提交执行 Workflow Re-run，发布策略脚本会自动判定 `rolling=false`，绝不导致 `latest` Release 或 `:latest` 镜像回退。
