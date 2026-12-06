# Spec 03：数据面协议入口、预提交流门控与容错执行规范

> 单一事实源（SSoT）：约束 `internal/ingress`、`internal/protocol` 与 `internal/executor` 的全部数据面转发、规范执行契约与容错不变量。

---

## 1. 数据面路由入口矩阵

| 入站路径 | 识别协议 (`Protocol`) | 鉴权方式 | 说明 |
| :--- | :--- | :--- | :--- |
| `POST /v1/messages` | `anthropic` | `x-api-key` 或 `Authorization: Bearer` | Anthropic Messages 原生入口（流式 & 非流式） |
| `POST /v1/messages/count_tokens` | `anthropic` | 同上 | 优先透传同构上游；无可用上游或失败时回退 `tiktoken-go/tokenizer` 离线精确估算 |
| `POST /v1/chat/completions` | `openai_chat` | `Authorization: Bearer` | OpenAI Chat Completions 入口 |
| `POST /v1/responses` | `openai_responses` | `Authorization: Bearer` | OpenAI Responses 入口（支持 `previous_response_id` 强状态绑定） |
| `POST /v1beta/models/{modelAction:.*}` | `gemini` | `x-goog-api-key` 或 `?key=` 或 `Bearer` | 解析 `{model}:generateContent` / `{model}:streamGenerateContent` |
| `POST /v1/embeddings` | `openai_chat` | `Authorization: Bearer` | OpenAI 文本向量入口（`RawExecRequest` 透明直通转发） |
| `POST /v1/rerank` | `openai_chat` | `Authorization: Bearer` | 重排接口（透明直通转发） |
| `POST /v1/images/generations` / `edits` | `openai_chat` | `Authorization: Bearer` | 图像生成与编辑（JSON / Multipart 透明直通转发） |
| `POST /v1/audio/speech` / `transcriptions` / `translations` | `openai_chat` | `Authorization: Bearer` | 语音合成、转写与翻译（Multipart / 二进制流式转发） |
| `GET /v1/realtime` | `openai_chat` | `Authorization: Bearer` / `Sec-WebSocket-Protocol` | OpenAI Realtime 全双工 WebSocket 代理 |
| `GET /v1/models` | `meta` | `Bearer` 或 `x-api-key` | 返回当前下游 Key 允许访问分组聚合的去重模型目录 |

- **规范执行契约（`internal/domain.ExecutionEngine`）**：`internal/ingress` 直接持有 `domain.ExecutionEngine` 接口并传递规范类型 `domain.ExecRequest` / `domain.RawExecRequest` / `domain.ExecResult` 与 `*executor.Engine` 交互，消除中间胶水适配层，统一由 `ExecResult.ToRequestLog` + `domain.EstimateCostUSD` 生成请求日志与计费估算。
- **分组选择规则**：支持请求头 `X-Vernier-Group: <slug>`（若为空则取 `client_key.default_group_id`，否则回退系统 `default` 分组）；必须校验该分组属于 `client_key.allowed_group_ids`（为空时不限）、模型匹配 `client_key.model_allowlist`（`doublestar`）及下游 RPM/TPM/并发配额。

---

## 2. 同构直通优先与跨协议互转桥（`internal/protocol`）

- **`INV-PROTO-01`（零损直通）**：当 `inboundProtocol == upstreamProtocol` 时，必须走直通快路径，仅通过 `tidwall/sjson` 原位替换 `model` 字段（若配置了模型别名映射），绝不对请求体做结构体全量反序列化/重序列化，确保 `cache_control`、`thinking` 签名、`reasoning`、`thoughtSignature` 等未知或厂商特有字段 100% 原样送达。
- **`INV-PROTO-02`（跨协议互转委托）**：仅当分组 `allow_cross_protocol == true` 且目标上游协议与入站协议不同时，调用 `github.com/router-for-me/CLIProxyAPI/v8/sdk/translator/builtin`（`builtin.Pipeline()`）：
  - 映射关系：`openai_chat → FormatOpenAI`、`openai_responses → FormatOpenAIResponse`、`anthropic → FormatClaude`、`gemini → FormatGemini`；
  - 请求走 `TranslateRequest`，流式响应逐块走 `TranslateStream`，非流式走 `TranslateNonStream`。
- **`INV-PROTO-03`（仅流式 Codex / Responses 上游非流式合成）**：当入站/转换后的非流式生成请求路由至 `openai_responses` 上游且上游返回 `stream: true` SSE 流（部分 Codex/Responses 上游仅支持流式响应）时，执行器强制设置 `stream: true` 发起上游调用，经 `ContentGate.CollectResponsesStreamAsNonStream` 在门控内从 `response.completed` / `response.incomplete` 事件聚合还原标准 Responses JSON 后再提交返回给下游（流提前中断未见终态事件时返回可重试门控错误）。

---

## 3. 统一预提交 `ContentGate` 防“假 200”门控（`internal/executor/stream_gate.go`）

基于 `github.com/tmaxmax/go-sse`（支持最大单帧 `10 MiB`，避免标准库 `bufio.Scanner` 64KB 截断大体积工具调用参数）。

- **`INV-GATE-01`（响应头延迟提交）**：收到上游 `HTTP 200` 后，网关**不得立刻向客户端调用 `WriteHeader(200)`**，必须先进入 `ContentGate` 预提交缓冲区（非保活前置事件上限 `PrebufferEvents = 128`、`MaxBufferBytes = 10 MiB`；纯 `ping`/`keepalive`/`heartbeat` 帧计入字节上限但不消耗事件计数配额）。
- **`INV-GATE-02`（有效内容判定规则）**：
  - 流式 SSE：只有读到**实质有效增量帧**（Anthropic：`content_block_delta` 含非空 `text`/`thinking`/`partial_json` 或 `content_block_start` 含 `tool_use`；OpenAI Chat：`choices[].delta` 含非空 `content`/`reasoning_content`/`tool_calls`；OpenAI Responses：非空文本/拒绝/推理/工具输入 `delta`、工具动作类 `response.output_item.added`、含加密推理或内容的 `response.output_item.done`、或含输出项的 `response.completed` / `response.incomplete`；Gemini：`candidates[].content.parts[]` 非空）时，判定 `VerdictValid` 并一次性冲刷缓冲头与事件给客户端。
  - 非流式 JSON：校验响应体非空、为合法 JSON、不含顶层 `error` 对象且至少含有效候选/内容字段后提交。
- **`INV-GATE-03`（假 200 无感故障转移）**：若在 `VerdictValid` 之前遇到以下任一情况，必须丢弃缓冲区、不向客户端写入任何字节，返回可重试错误供外层无缝切换下一候选 Key：
  1. 空流 EOF（上游发 200 后 0 字节或仅发心跳/`[DONE]` 关闭）；
  2. 首包内嵌 SSE `event: error` 或 JSON `{"error": ...}`；
  3. 超过 `FirstContentTimeout` 仍无有效增量（首包卡死）；
  4. SSE/JSON 解码损坏或上游连接中途重置。
- **`INV-GATE-04`（提交后三协议原生 Keepalive）**：一旦进入已提交流态，上游每空闲 `5s` 自动向客户端下发协议原生保活帧（Anthropic `event: ping\ndata: {"type":"ping"}\n\n`，其余 SSE `: ping\n\n`），防止下游代理/客户端误断长思考流。
- **终态事件即时收尾与防误判 `499`（`stream_gate.go`、`engine.go` & `raw_relay.go`）**：
  - **终态事件识别**：`GatedStream.CommitAndRelay` 通过 `isTerminalStreamEvent` 识别各协议正常完结终态帧：通用 `[DONE]`、`openai_responses` 的 `response.completed` / `response.incomplete`、以及 `anthropic` 的 `message_stop`。
  - **跨协议转 `openai_chat` 即时补发 `[DONE]` 并 `Flush`**：当跨协议转发目标 `inboundProto == openai_chat` 且上游终态事件写出时，若尚未下发 Chat 终态标记（`!wroteChatDone`），立即触发翻译器 `[DONE]` 尾块并写出唯一的 `data: [DONE]\n\n` 随即 `Flush`，消除等待远端上游关闭 TCP EOF 才补发 `[DONE]` 带来的尾延迟。
  - **终态无错送达后不误判 `499`**：一旦终态事件无错写入并 `Flush`（`terminalDelivered = true`），若下游客户端或同机反向代理立即关闭连接触发 `ctx.Done()` / `context.Canceled`（早于远端上游 EOF），`CommitAndRelay` 按正常完结返回 `nil`；同时 `Engine` 与 `raw_relay` 仅在转发/写出阶段实际返回非空错误（`relayErr != nil` / `writeErr != nil`）且伴随 `context.Canceled` 时才记录 `499` / `client_canceled`，绝不将已完整送达的 `200` 响应覆盖为 `499`（真正的流中途断连仍正常记录 `499 client_canceled` 且不误罚上游密钥）。

---

## 4. `failsafe-go` 对冲竞速、自定义规则治理与防风暴预算（`internal/executor/engine.go`）

- **7 级语义错误分类（`classifier.go`）与自定义规则覆写（`error_rules.go`）**：
  - 首先按 `Priority DESC` 评估已启用的 `ErrorRule`（支持按 `scope_protocol`、`scope_upstream_id`、`status_codes`、大小写不敏感子串或缓存 `/regex/` 匹配响应与错误消息），命中使用其指定 `action`、`override_status_code` 与 `cooldown_seconds`；未命中时回落至内置 7 级分类：
  1. `client_invalid`（HTTP 400/422 且非能力/模型不匹配、安全策略阻断）：**不重试、不扣健康分、原样透传**；
  2. `auth_error`（HTTP 401/403）：**可切 Key**，触发 `unauthorized` 冷却（6h→24h）；
  3. `payment_error`（HTTP 402 或余额耗尽文案）：**可切 Key**，触发 `payment` 冷却（30m）；
  4. `rate_limit`（HTTP 429 或限流/过载文案）：**可切 Key**，触发指数冷却（15s×2^k≤300s，尊重 `Retry-After`）；
  5. `model_unavailable`（模型不存在/未授权）：**可切 Key**，仅拉黑 `(KeyID, Model)` 1h；
  6. `server_or_transport`（HTTP 5xx、连接拒绝、TLS/DNS 超时）：**可切 Key**，计入 Envoy 离群连续失败；
  7. `fake_200_empty_stream`（`ContentGate` 拦截的空流/首包错/首包超时）：**可切 Key**，计入失败率与离群统计。
- **`INV-EXEC-01`（全局重试/对冲防风暴预算）**：通过 `failsafe-go/budget` 维护全局活动请求比例预算（`minRetries = 3, maxRetryRatio = 0.10`），超预算时停止追加重试或对冲，防止上游抖动期网关放大雪崩。
- **`INV-EXEC-02`（尾延迟对冲竞速）**：当分组 `hedge_enabled == true` 且候选列表 ≥ 2、请求为流式且可对冲时，挂载 `failsafe-go/hedgepolicy`（延迟 `first_content_timeout_ms`、`maxHedges = 1`）：
  - 主分支超时未通过 `ContentGate` 时自动拉起下一去重候选并发执行；
  - 首个通过 `ContentGate` 拿到响应流控句柄的分支原子胜出并写入客户端，`failsafe-go` 立即取消败方 `context` 并安全关闭其上游连接；
  - 日志记录 `hedged = true` 与 `hedge_won = (winnerAttempt > 1)`。
- **`INV-EXEC-03`（零泄露在途租约与失败归因）**：无论请求正常结束、对冲败方取消、还是下游客户端主动断连，均通过 `defer` 精确释放下游 Key 并发槽位与上游 Key 活跃在途计数 `inflight`；若所有候选失败，仍保留末次/有效尝试的 `UpstreamID` 与 `UpstreamKeyID` 以及脱敏 `AttemptForensics`（请求头/URL 凭证自动打码、`raw_err_body` 截断 16 KB）供日志溯源。
