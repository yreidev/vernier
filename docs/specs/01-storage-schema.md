# Spec 01：领域模型与双方言存储规范

> 单一事实源（SSoT）：本规范约束 `internal/store` 的 SQLite（默认 WAL）与 PostgreSQL 双方言表结构、凭证加密与生命周期清理不变量，并覆盖迁移 `001..006` 后的全量 Schema。

## 1. 存储引擎与通用约束

- **驱动与方言**：通过 `uptrace/bun` 统一驱动 `modernc.org/sqlite`（默认 `DATA_DIR/vernier.db`，开启 `PRAGMA journal_mode=WAL; busy_timeout=5000; foreign_keys=ON;`）与 `jackc/pgx/v5/stdlib`（当 `DATABASE_URL` 以 `postgres://` 或 `postgresql://` 开头时自动切换）。
- **主键格式**：所有业务实体主键采用时间有序字符串 ID（UUIDv7 或带前缀短 ID，如 `grp_...`, `up_...`, `uk_...`, `ck_...`, `er_...`, `req_...`），规避双方言自增序列差异；由 `internal/domain.NewID` 统一签发。
- **时间统一**：数据库内一律以 UTC RFC3339 毫秒字符串或 Unix 毫秒时间戳存储；展示层统一换算为本地/UTC+8（`domain.TaipeiLocation()`）。
- **凭证安全（`INV-STORE-01`）**：
  - `upstream_keys.secret_ciphertext` 与 `upstreams.mgmt_token_ciphertext` 必须使用 AES-256-GCM（密钥来自 `ENCRYPTION_KEY` 或首次启动自动生成并持久化到 `DATA_DIR/.master.key` 权限 `0600`）加密落盘；管理端 API 列表与详情永远只返回 `domain.MaskSecret` 生成的掩码前缀 `secret_hint`（如 `sk-ant-...a9f2`），绝不明文回显。
  - `client_keys.token_hash` 存储原始令牌的 SHA-256 十六进制摘要（`domain.HashTokenSHA256`）；明文令牌仅在创建/重置时返回一次。
  - `app_settings` 中承载的敏感凭证（如 `notify:serverchan_max` 的 `sendKeyCiphertext`）同样采用 AES-256-GCM 密文落盘。

## 2. 核心数据表 DDL 规范（11 张表）

### 2.1 `route_groups`（路由分组与策略配置）
| 列名 | 类型 | 约束/默认值 | 说明 |
| :--- | :--- | :--- | :--- |
| `id` | TEXT | PRIMARY KEY | 分组 ID |
| `slug` | TEXT | UNIQUE NOT NULL | 分组短标识（如 `default`、`claude-prod`） |
| `name` | TEXT | NOT NULL | 显示名称 |
| `description` | TEXT | NOT NULL DEFAULT `''` | 描述 |
| `routing_strategy` | TEXT | NOT NULL DEFAULT `'auto_cost'` | `auto_cost` \| `auto_success` \| `auto_speed` \| `manual` |
| `allow_cross_protocol` | BOOLEAN | NOT NULL DEFAULT `true` | 无同构上游时是否允许跨协议互转兜底 |
| `hedge_enabled` | BOOLEAN | NOT NULL DEFAULT `false` | 是否启用尾延迟对冲 |
| `first_content_timeout_ms` | INTEGER | NOT NULL DEFAULT `15000` | 对冲/首有效内容超时触发阈值（ms） |
| `max_switches` | INTEGER | NOT NULL DEFAULT `3` | 单请求最大换 Key 切换次数 |
| `outlier_max_ejection_pct` | INTEGER | NOT NULL DEFAULT `10` | 同池最大离群驱逐比例（`1..50`） |
| `sticky_enabled` | BOOLEAN | NOT NULL DEFAULT `true` | 是否开启前缀指纹与 Hyperion 缓存亲和 |
| `model_allowlist_json` | TEXT | NOT NULL DEFAULT `'[]'` | 分组级可调度模型规则（精确或 `doublestar`，空则不限） |
| `fallback_group_ids_json` | TEXT | NOT NULL DEFAULT `'[]'` | 跨分组溢出兜底分组 ID 有序链 |
| `model_fallbacks_json` | TEXT | NOT NULL DEFAULT `'{}'` | 跨模型降级链 `{"source": ["target1", ...]}` |
| `context_fallbacks_json` | TEXT | NOT NULL DEFAULT `'{}'` | 上下文超限大窗口替换映射 `{"source": "large_target"}` |
| `queue_policy` | TEXT | NOT NULL DEFAULT `'block'` | 满载排队策略：`block` \| `reject` \| `drop_oldest` |
| `queue_max_size` | INTEGER | NOT NULL DEFAULT `128` | 排队队列最大等待长度 |
| `queue_timeout_ms` | INTEGER | NOT NULL DEFAULT `2000` | 排队等待超时阈值（ms） |
| `sticky_wait_ms` | INTEGER | NOT NULL DEFAULT `1500` | 会话粘性密钥短时占满时的优先等待时长（ms） |
| `enabled` | BOOLEAN | NOT NULL DEFAULT `true` | 启停 |
| `created_at` / `updated_at` | DATETIME | NOT NULL | 时间戳 |

> 注：迁移 `004` 根据 ADR-009 正式移除了旧 `route_groups.group_cost_multiplier`，统一使用双因子乘法公式 `upstreams.cost_multiplier × upstream_keys.group_multiplier`。

### 2.2 `upstreams`（上游供应商）
| 列名 | 类型 | 约束/默认值 | 说明 |
| :--- | :--- | :--- | :--- |
| `id` | TEXT | PRIMARY KEY | 供应商 ID |
| `name` | TEXT | UNIQUE NOT NULL | 名称 |
| `protocol` | TEXT | NOT NULL | `anthropic` \| `openai_chat` \| `openai_responses` \| `gemini` |
| `base_url` | TEXT | NOT NULL | 上游基础地址（去尾斜杠） |
| `proxy_url` | TEXT | NOT NULL DEFAULT `''` | 可选独立 HTTP/HTTPS/SOCKS5 代理 |
| `extra_headers_json` | TEXT | NOT NULL DEFAULT `'{}'` | 附加请求头 KV JSON |
| `auth_header` | TEXT | NOT NULL DEFAULT `''` | 可选自定义认证头（空则按协议默认：`x-api-key` / `Authorization: Bearer` / `x-goog-api-key`） |
| `cost_multiplier` | REAL | NOT NULL DEFAULT `1.0` | 渠道级成本系数（如充值折扣 `0.5` 或汇率系数 `0.14`，与各密钥 `group_multiplier` 相乘） |
| `default_priority` | INTEGER | NOT NULL DEFAULT `100` | 手动模式默认优先级（降序，数值越大越先调度，与调度排序一致） |
| `default_weight` | INTEGER | NOT NULL DEFAULT `100` | 手动模式默认同级权重 |
| `supported_models_json` | TEXT | NOT NULL DEFAULT `'[]'` | 同步/手工配置的可用模型列表 |
| `model_aliases_json` | TEXT | NOT NULL DEFAULT `'{}'` | 模型别名重写 `{"requested_pattern": "upstream_model"}` |
| `probe_model` | TEXT | NOT NULL DEFAULT `''` | 主动自愈探活使用的轻量模型名 |
| `param_overrides_json` | TEXT | NOT NULL DEFAULT `'{}'` | 请求体顶层参数覆写 JSON |
| `param_deletes_json` | TEXT | NOT NULL DEFAULT `'[]'` | 转发前删除的请求体参数键数组 |
| `header_overrides_json` | TEXT | NOT NULL DEFAULT `'{}'` | 强制覆写的请求头键值对 JSON |
| `header_deletes_json` | TEXT | NOT NULL DEFAULT `'[]'` | 转发前剥离的请求头列表 |
| `disabled_capabilities_json` | TEXT | NOT NULL DEFAULT `'[]'` | 渠道级屏蔽能力标签（如 `vision`、`thinking`） |
| `upstream_type` | TEXT | NOT NULL DEFAULT `'auto'` | `auto` \| `standard` \| `new_api` \| `sub2api` \| `cchp` \| `cch` \| `litellm` \| `crs` |
| `mgmt_user_id` | TEXT | NOT NULL DEFAULT `''` | 上游系统管理用户 ID（New-API / Veloera 等） |
| `mgmt_token_ciphertext` | TEXT | NOT NULL DEFAULT `''` | 上游系统访问令牌 AES-256-GCM 密文 |
| `mgmt_token_hint` | TEXT | NOT NULL DEFAULT `''` | 系统访问令牌脱敏掩码提示 |
| `sync_config_json` | TEXT | NOT NULL DEFAULT `'{}'` | 自动同步周期、跳过 `auto` 分组、上次同步时间与状态摘要 |
| `balance_config_json` | TEXT | NOT NULL DEFAULT `'{}'` | 余额定时巡检、低余额阈值、耗尽自动禁用及 Tier 3 自定义 HTTP JSONPath 配置 |
| `balance_snapshot_json` | TEXT | NOT NULL DEFAULT `''` | 渠道级最新余额快照（保留原币种与共享账户去重结果） |
| `enabled` | BOOLEAN | NOT NULL DEFAULT `true` | 启停 |
| `created_at` / `updated_at` | DATETIME | NOT NULL | 时间戳 |

### 2.3 `upstream_keys`（上游凭证池）
| 列名 | 类型 | 约束/默认值 | 说明 |
| :--- | :--- | :--- | :--- |
| `id` | TEXT | PRIMARY KEY | 密钥 ID |
| `upstream_id` | TEXT | NOT NULL REFERENCES `upstreams(id)` ON DELETE CASCADE | 所属上游 |
| `name` | TEXT | NOT NULL | 密钥备注 |
| `secret_ciphertext` | TEXT | NOT NULL | AES-256-GCM 密文（base64） |
| `secret_hint` | TEXT | NOT NULL | 脱敏展示前缀+尾4位 |
| `max_concurrency` | INTEGER | NOT NULL DEFAULT `10` | 单 Key 并发上限（`<=0` 表示不限） |
| `rpm_limit` | INTEGER | NOT NULL DEFAULT `0` | 单 Key 每分钟请求数上限（`0` 不限） |
| `tpm_limit` | INTEGER | NOT NULL DEFAULT `0` | 单 Key 每分钟 Token 上限（`0` 不限） |
| `priority_override` | INTEGER | NULL | 手动模式优先级覆盖 |
| `weight_override` | INTEGER | NULL | 手动模式权重覆盖 |
| `group_multiplier` | REAL | NOT NULL DEFAULT `1.0` | 密钥在上游站点的分组倍率（「同步倍率」仅更新此列；有效成本 = `upstreams.cost_multiplier × group_multiplier`） |
| `model_allowlist_json` | TEXT | NOT NULL DEFAULT `'[]'` | 单 Key 模型白名单（空则继承上游） |
| `model_sync_exclusions_json` | TEXT | NOT NULL DEFAULT `'[]'` | 同步时排除的模型记忆列表 |
| `disabled_capabilities_json` | TEXT | NOT NULL DEFAULT `'[]'` | 单 Key 屏蔽能力标签 |
| `upstream_group` | TEXT | NOT NULL DEFAULT `''` | 上游分组标识（如 `default`、`svip`） |
| `managed_source` | TEXT | NOT NULL DEFAULT `''` | 受管来源（`''` 手工密钥 \| `'new_api'` 受管密钥） |
| `managed_token_id` | INTEGER | NOT NULL DEFAULT `0` | New-API 受管 Token ID |
| `ratio_source` | TEXT | NOT NULL DEFAULT `''` | 倍率来源（`cchp` \| `sub2api` \| `new_api` \| `cch` \| `manual` \| `token_probe`） |
| `ratio_synced_at` | DATETIME | NULL | 上次同步上游倍率时间 |
| `balance_snapshot_json` | TEXT | NOT NULL DEFAULT `''` | 单密钥最新余额与多窗口限额快照 JSON |
| `enabled` | BOOLEAN | NOT NULL DEFAULT `true` | 启停 |
| `created_at` / `updated_at` | DATETIME | NOT NULL | 时间戳 |

### 2.4 `group_upstreams`（分组与整渠道绑定）与 `group_keys`（分组与单密钥绑定）
`group_upstreams` 支持按整渠道挂载（含绑定级优先级、权重与请求覆写），`group_keys` 支持按单把密钥多对多绑定（`group_id` + `upstream_key_id` 联合主键，`ON DELETE CASCADE`）：
- 候选解析：当一把密钥显式绑定了 `group_keys` 分组标签时，仅在这些显式绑定的路由分组内参与调度；未打任何 `group_keys` 标签的密钥则沿用 `group_upstreams` 整渠道绑定继承。
| 列名 (`group_upstreams`) | 类型 | 约束/默认值 | 说明 |
| :--- | :--- | :--- | :--- |
| `group_id` | TEXT | NOT NULL REFERENCES `route_groups(id)` ON DELETE CASCADE | 分组 ID |
| `upstream_id` | TEXT | NOT NULL REFERENCES `upstreams(id)` ON DELETE CASCADE | 上游 ID |
| `priority_override` | INTEGER | NULL | 分组级优先级覆盖 |
| `weight_override` | INTEGER | NULL | 分组级权重覆盖 |
| `model_rewrites_json` | TEXT | NOT NULL DEFAULT `'{}'` | 分组级模型映射覆盖 |
| `param_overrides_json` | TEXT | NOT NULL DEFAULT `'{}'` | 分组绑定级请求体参数覆写 |
| `param_deletes_json` | TEXT | NOT NULL DEFAULT `'[]'` | 分组绑定级删除参数键 |
| `header_overrides_json` | TEXT | NOT NULL DEFAULT `'{}'` | 分组绑定级请求头覆写 |
| `header_deletes_json` | TEXT | NOT NULL DEFAULT `'[]'` | 分组绑定级剥离请求头 |
| PRIMARY KEY | `(group_id, upstream_id)` | | 联合主键 |

### 2.5 `model_prices`（模型基准单价与缓存折扣目录）
| 列名 | 类型 | 约束/默认值 | 说明 |
| :--- | :--- | :--- | :--- |
| `id` | TEXT | PRIMARY KEY | 记录 ID |
| `model_pattern` | TEXT | UNIQUE NOT NULL | 精确或 `doublestar` 模式（如 `claude-sonnet-4*`、`gpt-5*`） |
| `vendor` | TEXT | NOT NULL DEFAULT `'default'` | 厂商类别（`anthropic` \| `openai` \| `gemini` \| `default`，驱动 Hyperion 衰减曲线） |
| `input_per_million` | REAL | NOT NULL | 输入基准单价（USD / 1M tokens） |
| `output_per_million` | REAL | NOT NULL | 输出基准单价（USD / 1M tokens） |
| `cache_read_ratio` | REAL | NOT NULL DEFAULT `0.1` | 缓存读取相对输入折扣（Anthropic 0.1 / OpenAI 0.5 / Gemini 0.25） |
| `cache_write_ratio` | REAL | NOT NULL DEFAULT `1.25` | 缓存写入相对输入倍率（Anthropic 1.25 / OpenAI 1.0） |
| `source` | TEXT | NOT NULL DEFAULT `'manual'` | 规则来源：`manual`（手动覆盖，远程同步时保留） \| `catalog`（CCHP 远程价格目录流式同步写入，随目录增删更新） \| `seed`（内置通配符默认规则，迁移 `006` 对含 `*` 模式回填） |
| `updated_at` | DATETIME | NOT NULL | 更新时间 |

### 2.6 `client_keys`（下游接入密钥）
| 列名 | 类型 | 约束/默认值 | 说明 |
| :--- | :--- | :--- | :--- |
| `id` | TEXT | PRIMARY KEY | 下游 Key ID |
| `name` | TEXT | NOT NULL | 用途备注（如 `claude-code-laptop`） |
| `token_hash` | TEXT | UNIQUE NOT NULL | SHA-256 摘要 |
| `token_prefix` | TEXT | NOT NULL | 展示前缀（如 `sk-vrn-8f2a...`） |
| `allowed_group_ids_json` | TEXT | NOT NULL DEFAULT `'[]'` | 允许访问的分组 ID 列表（空为 `default` 分组） |
| `default_group_id` | TEXT | NOT NULL DEFAULT `''` | 默认路由分组 ID |
| `model_allowlist_json` | TEXT | NOT NULL DEFAULT `'[]'` | 模型白名单（支持 `doublestar`，空为不限） |
| `max_concurrency` | INTEGER | NOT NULL DEFAULT `0` | 单下游 Key 并发上限（`0` 不限） |
| `rpm_limit` | INTEGER | NOT NULL DEFAULT `0` | 单下游 Key 每分钟请求数上限（`0` 不限） |
| `tpm_limit` | INTEGER | NOT NULL DEFAULT `0` | 单下游 Key 每分钟 Token 上限（`0` 不限） |
| `enabled` | BOOLEAN | NOT NULL DEFAULT `true` | 启停 |
| `total_requests` | INTEGER | NOT NULL DEFAULT `0` | 累计请求数 |
| `total_input_tokens` | INTEGER | NOT NULL DEFAULT `0` | 累计输入 Token |
| `total_output_tokens` | INTEGER | NOT NULL DEFAULT `0` | 累计输出 Token |
| `total_cache_read_tokens` | INTEGER | NOT NULL DEFAULT `0` | 累计缓存命中 Token |
| `last_used_at` | DATETIME | NULL | 最近使用时间 |
| `created_at` / `updated_at` | DATETIME | NOT NULL | 时间戳 |

### 2.7 `request_logs`（请求与 `ScoreTrace` 轨迹日志）
| 列名 | 类型 | 约束/默认值 | 说明 |
| :--- | :--- | :--- | :--- |
| `id` | TEXT | PRIMARY KEY | 请求 ID（`req_...`） |
| `created_at` | DATETIME | NOT NULL | 请求开始时间（含 `created_at`、`(upstream_id, created_at)`、`(upstream_key_id, created_at)`、`(error_class, created_at)` 索引） |
| `client_key_id` | TEXT | NOT NULL | 下游 Key ID |
| `group_id` | TEXT | NOT NULL | 命中分组 ID |
| `routing_strategy` | TEXT | NOT NULL | 生效策略（`auto_cost` 等） |
| `inbound_protocol` | TEXT | NOT NULL | 入站协议 |
| `upstream_protocol` | TEXT | NOT NULL | 最终上游协议 |
| `is_passthrough` | BOOLEAN | NOT NULL | 是否零损直通 |
| `requested_model` | TEXT | NOT NULL | 客户端请求模型 |
| `upstream_model` | TEXT | NOT NULL | 实际发往上游模型 |
| `upstream_id` | TEXT | NOT NULL DEFAULT `''` | 最终或末次尝试上游 ID |
| `upstream_key_id` | TEXT | NOT NULL DEFAULT `''` | 最终或末次尝试上游 Key ID |
| `status_code` | INTEGER | NOT NULL | 最终返回状态码 |
| `error_class` | TEXT | NOT NULL DEFAULT `''` | 7 级错误分类（成功为空） |
| `error_message` | TEXT | NOT NULL DEFAULT `''` | 截断错误摘要（≤512B） |
| `attempts` | INTEGER | NOT NULL DEFAULT `1` | 总尝试次数 |
| `hedged` | BOOLEAN | NOT NULL DEFAULT `false` | 是否触发对冲 |
| `hedge_won` | BOOLEAN | NOT NULL DEFAULT `false` | 对冲备份分支是否胜出 |
| `cache_affinity_hit` | BOOLEAN | NOT NULL DEFAULT `false` | 是否命中前缀/会话缓存亲和 |
| `ttft_ms` | INTEGER | NOT NULL DEFAULT `0` | 首有效内容耗时（ms） |
| `total_ms` | INTEGER | NOT NULL DEFAULT `0` | 请求总耗时（ms） |
| `input_tokens` | INTEGER | NOT NULL DEFAULT `0` | 输入 Token |
| `output_tokens` | INTEGER | NOT NULL DEFAULT `0` | 输出 Token |
| `cache_read_tokens` | INTEGER | NOT NULL DEFAULT `0` | 缓存读取 Token |
| `cache_write_tokens` | INTEGER | NOT NULL DEFAULT `0` | 缓存写入 Token |
| `estimated_cost_usd` | REAL | NOT NULL DEFAULT `0` | 按 `domain.EstimateCostUSD`（含缓存读写折扣 × 倍率）估算的参考成本 |
| `client_agent` | TEXT | NOT NULL DEFAULT `''` | 客户端 Agent 识别（如 `claude-code`、`codex-cli`） |
| `operation` | TEXT | NOT NULL DEFAULT `''` | 请求操作语义（如 `messages`、`embeddings`、`realtime`） |
| `reject_stage` | TEXT | NOT NULL DEFAULT `''` | 拒绝阶段（如鉴权、模型白名单、限流、无可用候选） |
| `request_shape_json` | TEXT | NOT NULL DEFAULT `'{}'` | On-Error 法医脱敏请求形态特征（仅失败留痕） |
| `score_trace_json` | TEXT | NOT NULL DEFAULT `'{}'` | 候选评分与排序轨迹快照 |
| `attempt_trail_json` | TEXT | NOT NULL DEFAULT `'[]'` | 每次尝试与门控结果明细（失败时含脱敏 `AttemptForensics`） |

- **环形保留不变量（`INV-STORE-02`）**：后台清理协程每 10 分钟检查一次，删除超过 `LOG_RETENTION_DAYS`（默认 7 天）或超出 `LOG_MAX_ROWS`（默认 100,000 条）的最旧记录。

### 2.8 `runtime_checkpoints`（运行期热态持久化快照）
| 列名 | 类型 | 约束/默认值 | 说明 |
| :--- | :--- | :--- | :--- |
| `key` | TEXT | PRIMARY KEY | `'scheduler_state'` \| `'health_state'` |
| `payload_zstd` | BLOB | NOT NULL | Zstd 压缩 JSON 快照 |
| `updated_at` | DATETIME | NOT NULL | 写入时间 |

### 2.9 `error_rules`（动态错误治理规则）
| 列名 | 类型 | 约束/默认值 | 说明 |
| :--- | :--- | :--- | :--- |
| `id` | TEXT | PRIMARY KEY | 规则 ID |
| `name` | TEXT | NOT NULL | 规则名称 |
| `priority` | INTEGER | NOT NULL DEFAULT `100` | 匹配优先级（降序评估） |
| `enabled` | BOOLEAN | NOT NULL DEFAULT `true` | 启停 |
| `scope_protocol` | TEXT | NOT NULL DEFAULT `''` | 可选限定协议 |
| `scope_upstream_id` | TEXT | NOT NULL DEFAULT `''` | 可选限定上游 ID |
| `status_codes_json` | TEXT | NOT NULL DEFAULT `'[]'` | 匹配 HTTP 状态码列表 |
| `keyword_pattern` | TEXT | NOT NULL DEFAULT `''` | 子串或 `/regex/` 匹配模式 |
| `action` | TEXT | NOT NULL | 覆盖动作与错误分类策略 |
| `override_status_code` | INTEGER | NOT NULL DEFAULT `0` | 可选覆盖返回给下游的 HTTP 状态码 |
| `cooldown_seconds` | INTEGER | NOT NULL DEFAULT `0` | 自定义冷却时长（秒） |
| `created_at` / `updated_at` | DATETIME | NOT NULL | 时间戳 |

### 2.10 `app_settings`（应用级配置键值存储）
| 列名 | 类型 | 约束/默认值 | 说明 |
| :--- | :--- | :--- | :--- |
| `key` | TEXT | PRIMARY KEY | 配置键：`notify:serverchan_max`（Server酱 Max 告警配置）、`catalog:model_prices_sync`（CCHP 远程价格目录同步配置与状态，见 `domain.ModelPriceSyncSettings`） |
| `value_json` | TEXT | NOT NULL DEFAULT `'{}'` | 结构化配置 JSON（含敏感字段 AES-256-GCM 密文；`catalog:model_prices_sync` 存储 `catalog_url` 默认 `https://cch-plus.com/pricing/v1/models.json`、`auto_sync_enabled` 默认 `true`、`interval_minutes` 默认 `360` 范围 `15..10080` 及最近同步版本与状态摘要） |
| `updated_at` | DATETIME | NOT NULL | 更新时间 |
