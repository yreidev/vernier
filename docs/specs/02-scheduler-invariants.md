# Spec 02：调度算法、缓存亲和与健康状态机不变量规范

> 单一事实源（SSoT）：本文档中的每条编号不变量（`INV-*`）必须在 `internal/scheduler`、`internal/session`、`internal/health` 的单元测试中存在直接对应的自动化断言。

---

## 1. 自适应遗忘与实时统计矩（`internal/scheduler/decay.go`）

每个 `(UpstreamKeyID, Model, Operation)` 统计单元 `DecayedCell` 维护充足统计量：`Attempts`、`Failures`、`WasteSum`、`TTFTN/TTFTSum/TTFTSq`（对数秒）、`TPSN/TPSSum/TPSSq`（对数 tok/s）、`CacheHitEMA`、`RateAttempts` 与 `ExposureHours`。

- **`INV-DECAY-01`（速率自适应时间常数）**：
  给定小时到达率 $\lambda = \text{RateAttempts} / \max(\text{ExposureHours}, 10^{-6})$，各维度时间常数（秒）满足：
  $$\tau_m(\lambda) = \min\!\left(86400,\; 3600\sqrt{\frac{c_m}{\max(\lambda, 10^{-6})}}\right)$$
  常数采用实证校准值：$c_F = 4.006$、$c_T = 2.471$、$c_R = 2.945$，速率计数器半衰时间常数 $\tau_{\text{rate}} = 14421.6\text{ s}$。到达率越高，$\tau_m$ 严格非增；任意正 $\lambda$ 下 $\tau_m \in (0, 86400]$。
- **`INV-DECAY-02`（亚秒级 Overlay 实时可见）**：
  请求结果写入 `Recorder.Record(obs)` 后，**下一次 `Plan()` 调用必须立即可见该样本**（零等待后台周期重算），且不阻塞并发读路径。
- **跨协议缓存命中率口径（`domain.PromptCacheHitRatio`）**：
  - `MomentsOf(obs)` 统一调用 `internal/domain.PromptCacheHitRatio(obs.UpstreamProtocol, obs.InputTokens, obs.CacheReadTokens, obs.CacheWriteTokens)` 折算单次请求 Prompt Cache 命中率 $r \in [0, 1]$，按失败维度衰减因子 $e^{-\Delta t/\tau_F}$ 归并至 `CacheN` / `CacheSum` 并刷新 `CacheHitEMA = clamp(CacheSum / CacheN, 0, 1)`；执行器（`Engine`、`raw_relay`、`realtime_ws`）上报 `Observation` 时统一携带 `UpstreamProtocol` 及完整 `CacheReadTokens` / `CacheWriteTokens`。
  - **分母定义**：
    - `anthropic`（或协议缺失/上游异常返回 `cacheReadTokens > inputTokens` 时的防御性回退）：`inputTokens` 仅表示未命中缓存的输入 Token，总输入分母固定为 $\text{totalInput} = \text{inputTokens} + \text{cacheReadTokens} + \text{cacheWriteTokens}$；
    - `openai_chat`、`openai_responses`、`gemini`：`inputTokens` 已包含缓存读取 Token，正常情况下（`cacheReadTokens <= inputTokens`）以 $\text{totalInput} = \text{inputTokens}$ 为分母。
  - **纯 `cache_write` 冷请求与零样本规则**：凡 $\text{totalInput} > 0$ 均返回 `(clamp(cacheReadTokens / totalInput, 0, 1), true)` 并计入 `CacheN += 1`——其中**纯 `cache_write` 冷请求**（例如 Anthropic 首轮 `input=0, cache_read=0, cache_write>0`）以及普通冷请求（`cache_read=0`）均合法记为 `0%` 样本，避免只记录命中样本导致 `CacheHitEMA` 虚高；仅当 $\text{totalInput} \le 0$（如无 Token 统计的异常/拦截请求）时返回 `(0, false)` 不记入样本。

---

## 2. 层次经验贝叶斯池化估计（`internal/scheduler/estimate.go`）

- **`INV-BAYES-01`（DerSimonian-Laird $\tau^2$ 池间随机效应方差）**：
  对同一 `(Model, Operation)` 下各候选的局部观测均值 $y_i$ 与抽样方差 $v_i$，以逆方差权重 $w_i = 1/v_i$ 计算固定效应均值 $\bar{y}$ 与异质性统计量 $Q = \sum w_i(y_i - \bar{y})^2$，得：
  $$\tau^2 = \max\!\left(0,\; \frac{Q - (k - 1)}{\sum w_i - \frac{\sum w_i^2}{\sum w_i}}\right)$$
  当有效候选数 $k \le 1$ 或分母 $\le 0$ 时回退至先验 $\tau_0^2$。
- **`INV-BAYES-02`（冷启动单调收缩）**：
  单候选后验均值由自身观测与 Pool 先验按精度加权合成：
  $$\hat{\mu}_i = \frac{y_i / v_i + \mu_{\text{pool}} / \tau^2}{1/v_i + 1/\tau^2}, \qquad \hat{v}_i = \frac{1}{1/v_i + 1/\tau^2}$$
  **验收不变量**：当候选有效样本数 $n_i = 0$ 时，$\hat{\mu}_i = \mu_{\text{pool}}$（无观测池则落入 `ColdPool`：$p_0 = 0.0714, W_0 = 15.6\text{s}, \text{TTFT}_0 = 4.98\text{s}, \text{TPS}_0 = 28.5, \text{Cache}_0 = 0.7413$）；随 $n_i$ 单调增大，$\hat{\mu}_i$ 严格单调向自身样本均值 $y_i$ 收敛且后验方差 $\hat{v}_i$ 严格单调递减。

---

## 3. 实时并发排队减速（`internal/scheduler/load.go`）

- **`INV-LOAD-01`（Jeffreys Beta M/M/1 Digamma 减速）**：
  对配置了并发上限 $L > 0$ 且当前活跃在途数为 $a \ge 0$ 的 Key（钳位 $a' = \min(a, L)$），通过 `gonum/mathext.Digamma` 计算：
  $$S(a, L) = \exp\!\Big(\psi(L + 1) - \psi(L - a' + 0.5)\Big)$$
  **验收不变量**：$L \le 0$ 时 $S = 1.0$；$L > 0$ 时 $S(a, L)$ 随 $a \in [0, L]$ 严格单调凸递增（例如 $L=10$ 时 $S(0,10)\approx 1.05,\; S(9,10)\approx 10.13$），并直接乘入预期响应时间 $T_{\text{succ}}' = T_{\text{succ}} \cdot S$。
- **`INV-LOAD-02`（满载溢出降级）**：
  当 $L > 0 \land a \ge L$ 时，候选标记 `Spilled = true`；最终排序器必须将所有 `Spilled = false` 候选排在 `Spilled = true` 之前。

---

## 4. 四档路由策略与 Best-Probability 选路（`internal/scheduler/bestprob.go` & `scheduler.go`）

### 4.1 `phiFast` 与 Best-Prob 数值积分
- **`INV-BP-01`（`phiFast` 精度）**：在 `[-8.5, 8.5]` 区间 1089 节点（步长 $1/64$）三阶泰勒展开相对 `math.Erfc` 精确正态 CDF 最大绝对误差 $< 10^{-9}$。
- **`INV-BP-02`（概率分布守恒与探索地板）**：
  对任意 $N \ge 1$ 个候选 $\mathcal{N}(\mu_i, \sigma_i^2)$，经 `bestProbabilities`（梯形 / 10 点 `gonum/integrate/quad.Legendre` 求积 + $O(m)$ 前后缀积，预算上限 4096 点）求得胜出概率 $p_i^{\text{best}}$ 后，混入有效样本探索地板：
  $$\text{floor} = \min\!\left(\frac{2.2466300549176235}{\max(\lambda_{\text{pool}}, 10^{-6})},\; \frac{1}{N}\right), \qquad p_i = (1 - N\cdot \text{floor})\,p_i^{\text{best}} + \text{floor}$$
  必须严格满足 $\forall i,\; p_i \ge \text{floor} > 0$ 且 $\left|\sum_{i=1}^N p_i - 1\right| < 10^{-9}$。

### 4.2 四档路由策略行为规范
| 策略枚举 | 含义 | 是否忽略静态优先级/权重 | 排序内核 |
| :--- | :--- | :--- | :--- |
| `auto_cost` | **自动 · 价格优先（默认推荐）** | 是 | 按 `EffectivePrice = BasePrice(100:1) × cost_multiplier × CacheDiscount(r_hit)` 结合 3-hop 失败回退期望成本 $(1-p_i)P_i + p_i P_{\text{rest}}$ 与 Hyperion 缓存留存净值排序；通过 Best-Prob 效用 ROC 权重 `["money", "cache", "reliability", "time"]`（`w = [7/48, 3/48, 13/48, 25/48]`）做平滑概率探索与防抖 |
| `auto_success` | **自动 · 成功率优先** | 是 | 层次经验贝叶斯 + Best-Prob，ROC 权重 `["reliability", "cache", "time", "money"]` $\implies w = [25/48,\, 7/48,\, 13/48,\, 3/48]$ |
| `auto_speed` | **自动 · 首字速度优先** | 是 | 层次经验贝叶斯 + Best-Prob，ROC 权重 `["time", "reliability", "cache", "money"]` $\implies w = [13/48,\, 25/48,\, 7/48,\, 3/48]$ |
| `manual` | **手动（优先级 + 同级权重）** | 否 | 严格按有效 `priority` 降序分梯队；同梯队内按 $\text{score}_i = \text{weight}_i \times m_{\text{health},i} \times \operatorname{SoftQuotaFactor}(a_i, L_i)$ 经 SHA-256 指数竞赛 $-\ln(u_i)/\text{score}_i$ 无放回比例抽样 |

- **`INV-STRAT-01`（自动模式屏蔽静态优先级与权重）**：在 `auto_cost`、`auto_success`、`auto_speed` 下，修改任意候选的 `priority` 或 `weight` 不得改变任何候选的得分与期望概率。
- **`INV-STRAT-02`（价格优先单调性）**：在 `auto_cost` 下，当两把健康 Key 可靠性与延迟相同、Key A 的有效成本倍率低于 Key B 时，Key A 的选路胜出概率严格高于 Key B。
- **`INV-STRAT-03`（手动模式严格分层与同级比例）**：在 `manual` 下，高 `priority` 梯队中任意健康未满载 Key 必须始终排在低 `priority` 梯队之前；同一梯队内大量独立种子抽样的首中频率收敛至 $\text{score}_i / \sum_j \text{score}_j$。
- **`INV-STRAT-04`（直通优先保护）**：在无强粘性覆盖时，所有 `IsPassthrough == true` 的健康未溢出候选必须排在跨协议转换候选之前。

---

## 5. 会话前缀指纹与 Hyperion 缓存切换博弈（`internal/session`）

- **`INV-AFFIN-01`（链式 XXH3-128 最长前缀匹配）**：
  Depth 0 对 `system + "\x1f" + join(sort(unique(tools)), "\x1f")` 计算 `XXH3-128`；Depth $k$ 链式哈希 `prev_fp || role || canonical_content`（滑动上限 64 条）。当会话追加新一轮 `user` 消息时，必须通过最长前缀回溯命中上一轮写入 `otter/v2` 的 `UpstreamKeyID`（即便请求不含任何 Session Header）。
- **`INV-AFFIN-02`（Hyperion 厂商缓存衰减与切换裁决）**：
  - 内置 13 桶厂商留存衰减函数 $q_{\text{vendor}}(\Delta t)$（Anthropic：`270s=0.78 → 330s=0.45 → 420s=0.20`，若携带 1h 扩展缓存标记则按 1h 曲线拉伸；OpenAI 4800s 仍 `0.15`；默认 $(1+(\Delta t/1200)^{1.35})^{-1}$）。
  - **保护大上下文热会话**：当估算输入 $> 12,000$ tokens 且 $q(\Delta t) \ge 0.25$ 且已绑定 Key 处于 `healthy`/`warm` 且 $p_f \le 0.36$、未满载时，将其置顶（`RouteReason = "session_affinity"`），抑制随机探索切走。
  - **果断破粘止损**：当已绑定 Key 进入冷却/离群/禁用、`risky`/`banned` 档、估计失败率 $p_f > 0.36$、或排队溢出时，必须主动放弃粘性并交回策略排序。
- **`INV-AFFIN-03`（OpenAI `Responses` 强延续）**：响应返回 `resp_*` ID 时写入 `otter/v2`（TTL 1h）；后续携带 `previous_response_id` 的请求优先路由至原 Key（原 Key 不可用且允许回退时才切换并记录在 `AttemptTrail`）。

---

## 6. 正交健康状态机与离群保护（`internal/health`）

- **`INV-HEALTH-01`（`Key × Model` 局部隔离）**：
  触发模型不可用/无权限错误时，仅拉黑 `(KeyID, Model)` **1 小时**；同一 Key 对其他模型的调度资格不受影响，且 `LastResort` 不可绕过单模型拉黑。
- **`INV-HEALTH-02`（100 分时间衰减评分与四档并发联动）**：
  初始 `100` 分，失败按类型扣分并随时间线性恢复（`401/403`: `-50/24h`、`429`: `-22/1h`、`timeout`: `-18/15m`、`5xx`: `-12/15m`、`FailStreak`: `-min(6n, 24)`），映射四档：`healthy (≥85, 并发 L)`、`warm (60..84, 并发 max(1,L/2))`、`risky (<60, 并发 1)`、`banned (冷却中, 并发 0)`。
- **`INV-HEALTH-03`（阶梯冷却与 `Retry-After`）**：
  `401/403` 首犯冷却 `6h`（24h 内复犯 `24h`）；`402` 冷却 `30m`；`429` 按 $\min(300\text{s},\; \max(15\text{s}\cdot 2^{k-1},\; \min(\text{RetryAfter}, 300\text{s})))$ 指数退避，单次成功立即清零退避层级。
- **`INV-HEALTH-04`（Envoy 离群驱逐与池级 10% 防雪崩上限）**：
  连续 5 次 `5xx` 或网关传输故障触发 $\min(30\text{s}\cdot n,\; 300\text{s}) + \text{jitter}(0..1\text{s})$ 离群驱逐。当一个池中处于离群驱逐的 Key 比例超过 `outlier_max_ejection_pct`（默认 10%，且至少允许驱逐 1 把）时，必须按 `ejectedUntil` 升序释放最早到期的 Key；若全池均处于冷却/离群态，启用 `LastResort` 放行最接近恢复的 Key（模型级拉黑除外）。
- **`INV-HEALTH-05`（真实流量反超探活）**：
  冷却/离群 Key 由后台探活器定时用轻量请求探测，探活成功立即清零冷却；若真实业务请求成功时间戳晚于探活失败时间戳，必须立即恢复健康态。
