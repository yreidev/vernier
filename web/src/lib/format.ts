import type {
  Capability,
  ErrorRuleAction,
  HealthTier,
  Protocol,
  QueuePolicy,
  RoutingStrategy,
  UpstreamType,
} from "../api/client";

export const CAPABILITY_LIST: Capability[] = [
  "vision",
  "tools",
  "thinking",
  "web_search",
  "json_schema",
  "long_context",
];

export const CAPABILITY_META: Record<
  Capability,
  { label: string; short: string; description: string }
> = {
  vision: {
    label: "图片输入",
    short: "图片输入",
    description: "多模态图像理解与视觉输入",
  },
  tools: {
    label: "工具调用",
    short: "工具调用",
    description: "Function Calling / MCP 工具定义与回调",
  },
  thinking: {
    label: "深度思考",
    short: "深度思考",
    description: "Extended Thinking / Reasoning 思维链输出",
  },
  web_search: {
    label: "联网搜索",
    short: "联网搜索",
    description: "内置实时搜索与引用检索工具",
  },
  json_schema: {
    label: "结构化输出",
    short: "结构化输出",
    description: "严格 JSON Schema / Structured Outputs 约束",
  },
  long_context: {
    label: "超长上下文",
    short: "超长上下文",
    description: "超长 Token 窗口处理能力",
  },
};

export const QUEUE_POLICY_META: Record<
  QueuePolicy,
  { label: string; short: string; description: string }
> = {
  block: {
    label: "排队等待 (block)",
    short: "排队等待",
    description: "并发满载时按到达顺序进入等待队列，直至有空槽或超时",
  },
  reject: {
    label: "立即拒绝 (reject)",
    short: "立即拒绝",
    description: "并发满载时不再排队，直接返回限流/过载状态码",
  },
  drop_oldest: {
    label: "淘汰最旧 (drop_oldest)",
    short: "淘汰最旧",
    description: "队列满时淘汰最早等待的请求，优先保障最新交互流量",
  },
};

export const ERROR_RULE_ACTION_META: Record<
  ErrorRuleAction,
  {
    label: string;
    short: string;
    color: "default" | "accent" | "success" | "warning" | "danger";
    description: string;
  }
> = {
  passthrough_stop: {
    label: "原样透传不重试",
    short: "原样透传",
    color: "default",
    description: "判定为客户端侧或策略拒绝错误，立即原样返回给调用方且不处罚密钥",
  },
  retry_switch: {
    label: "无罚换号",
    short: "无罚换号",
    color: "accent",
    description: "立即切换至下一候选密钥重试，不对当前密钥施加冷却惩罚",
  },
  cooldown_key: {
    label: "冷却密钥",
    short: "冷却密钥",
    color: "warning",
    description: "将命中密钥置入临时冷却隔离，并无感切换至其他可用密钥",
  },
  block_model: {
    label: "局部拉黑模型",
    short: "局部拉黑模型",
    color: "danger",
    description: "仅对该密钥临时屏蔽当前模型，不影响该密钥服务其他模型",
  },
  context_exceeded: {
    label: "触发大窗口兜底",
    short: "大窗口兜底",
    color: "success",
    description: "命中上下文超限时自动按分组大窗口映射切换至更大上下文模型",
  },
};

export const OPERATION_META: Record<string, string> = {
  messages: "Messages 对话",
  chat: "Chat 对话",
  responses: "Responses 响应",
  generate: "Gemini 生成",
  embeddings: "Embeddings 向量",
  rerank: "Rerank 重排",
  images: "Images 图像",
  audio: "Audio 音频",
  realtime: "Realtime 实时",
};

export const ERROR_CLASS_META: Record<string, string> = {
  client_invalid: "客户端参数错误",
  auth_error: "上游鉴权失败",
  payment_error: "上游余额/计费拒绝",
  rate_limit: "上游限流 (429)",
  model_unavailable: "模型不可用",
  context_exceeded: "上下文超限",
  server_or_transport: "上游 5xx / 网络异常",
  fake_200_empty_stream: "伪 200 / 空响应流",
  client_canceled: "客户端取消 (499)",
  stream_aborted: "流式传输中断",
};

export const REJECT_STAGE_META: Record<string, string> = {
  auth: "访问鉴权拦截",
  client_auth: "访问密钥鉴权拦截",
  rate_limit: "下游限速拦截",
  client_rate_limit: "下游 RPM/TPM 限速拦截",
  concurrency: "下游并发上限拦截",
  model_policy: "模型白名单拦截",
  group_policy: "分组访问权限拦截",
  capability_filter: "模型能力不匹配拦截",
  queue_full: "满载队列溢出拦截",
  queue_timeout: "满载排队超时拦截",
  no_candidate: "无可用上游候选拦截",
  upstream: "上游执行阶段异常",
  stream: "流式转发阶段中断",
  client_cancel: "客户端主动断开",
};

export const UPSTREAM_TYPE_META: Record<
  UpstreamType,
  { label: string; short: string }
> = {
  auto: { label: "自动识别", short: "自动识别" },
  standard: { label: "标准官方或兼容站", short: "标准站" },
  new_api: { label: "New-API · One-API · Veloera", short: "New-API" },
  sub2api: { label: "Sub2API", short: "Sub2API" },
  cchp: { label: "CCH-Plus", short: "CCH-Plus" },
  cch: { label: "Claude Code Hub (CCH)", short: "CCH" },
  litellm: { label: "LiteLLM Proxy", short: "LiteLLM" },
  crs: { label: "Claude Relay Service (CRS)", short: "CRS" },
};

export const BALANCE_STATUS_META: Record<
  "unchecked" | "ok" | "unlimited" | "low" | "empty" | "unsupported" | "error",
  {
    label: string;
    color: "success" | "accent" | "warning" | "danger" | "default";
  }
> = {
  unchecked: { label: "未检测", color: "default" },
  ok: { label: "充足", color: "success" },
  unlimited: { label: "不限额", color: "accent" },
  low: { label: "余额偏低", color: "warning" },
  empty: { label: "已耗尽", color: "danger" },
  unsupported: { label: "不支持", color: "default" },
  error: { label: "查询失败", color: "danger" },
};

export function formatBalanceAmount(
  amount?: number | null,
  currency?: string | null,
): string {
  if (amount == null || !Number.isFinite(amount)) return "—";
  const curr = (currency ?? "USD").toUpperCase();
  switch (curr) {
    case "USD":
      return `$${amount.toFixed(Math.abs(amount) < 0.01 && amount !== 0 ? 4 : 2)}`;
    case "CNY":
    case "RMB":
      return `¥${amount.toFixed(Math.abs(amount) < 0.01 && amount !== 0 ? 4 : 2)}`;
    case "PTS":
      return `${Math.round(amount).toLocaleString("zh-CN")} pts`;
    case "TOKENS":
      return `${formatCompactNumber(amount)} tokens`;
    case "PCT":
      return `${Number(amount.toFixed(1))}%`;
    default:
      return `${amount.toFixed(2)} ${curr}`;
  }
}

export function formatTaipeiDateTime(iso?: string | null): string {
  if (!iso) return "—";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toLocaleString("zh-CN", {
    timeZone: "Asia/Taipei",
    year: "numeric",
    month: "2-digit",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
    hour12: false,
  });
}

export const PROTOCOL_META: Record<
  Protocol,
  { label: string; short: string; color: "accent" | "success" | "warning" | "default" }
> = {
  anthropic: { label: "Anthropic Messages", short: "Anthropic", color: "warning" },
  openai_chat: { label: "OpenAI Chat", short: "OpenAI Chat", color: "success" },
  openai_responses: { label: "OpenAI Responses", short: "Responses", color: "accent" },
  gemini: { label: "Google Gemini", short: "Gemini", color: "default" },
};

export const HEALTH_TIER_META: Record<
  HealthTier,
  { label: string; color: "success" | "warning" | "danger" | "default"; isRisky?: boolean }
> = {
  healthy: { label: "健康", color: "success" },
  warm: { label: "亚健康", color: "warning" },
  risky: { label: "高风险", color: "warning", isRisky: true },
  banned: { label: "冷却隔离", color: "danger" },
};

export const STRATEGY_META: Record<
  RoutingStrategy,
  { label: string; short: string; badge?: string; mode: "auto" | "manual"; summary: string }
> = {
  auto_cost: {
    label: "价格优先",
    short: "价格",
    badge: "推荐",
    mode: "auto",
    summary: "基于动态价格预测能力，综合缓存率、成本倍率等因素提供动态路由决策。",
  },
  auto_success: {
    label: "成功率优先",
    short: "可靠",
    mode: "auto",
    summary: "优先使用失败最少的密钥。",
  },
  auto_speed: {
    label: "首字速度优先",
    short: "极速",
    mode: "auto",
    summary: "优先使用响应最快的密钥，同时兼顾可靠性。",
  },
  manual: {
    label: "手动",
    short: "手动",
    mode: "manual",
    summary: "按密钥自己的优先级依次尝试；同一优先级内按权重比例随机挑选。",
  },
};

export function formatGroupDisplayLabel(name: string, slug?: string): string {
  const n = name.trim();
  const s = (slug ?? "").trim();
  if (!n) return s;
  if (!s || n === s) return n;
  return `${n} (${s})`;
}

export function formatMultiplierCompact(value: number): string {
  if (!Number.isFinite(value) || value <= 0) return "1";
  return String(Number(value.toFixed(4)));
}

export function isAutoStrategy(strategy: RoutingStrategy): boolean {
  return strategy !== "manual";
}

export function formatPercent(ratio: number, digits = 1): string {
  if (!Number.isFinite(ratio)) return "0.0%";
  const pct = ratio <= 1 && ratio >= 0 ? ratio * 100 : ratio;
  return `${pct.toFixed(digits)}%`;
}

export function formatRatioPct(ratio: number, digits = 1): string {
  if (!Number.isFinite(ratio)) return "0.0%";
  return `${(ratio * 100).toFixed(digits)}%`;
}

/**
 * Computes per-request prompt cache hit ratio in [0, 1], or null when the request
 * recorded zero prompt tokens (e.g. rejected/failed before completion).
 * Mirrors internal/domain/pricing.go: OpenAI and Gemini include cached tokens inside
 * inputTokens, whereas Anthropic reports uncached inputTokens separately from cache reads/writes.
 */
export function computeLogCacheHitRate(log: {
  inboundProtocol?: string;
  upstreamProtocol?: string;
  inputTokens: number;
  cacheReadTokens: number;
  cacheWriteTokens?: number;
}): number | null {
  const inTok = Math.max(0, log.inputTokens || 0);
  const cacheRead = Math.max(0, log.cacheReadTokens || 0);
  const cacheWrite = Math.max(0, log.cacheWriteTokens || 0);
  const proto = log.upstreamProtocol || log.inboundProtocol || "";

  const totalInput =
    proto === "anthropic" || cacheRead > inTok
      ? inTok + cacheRead + cacheWrite
      : inTok;

  if (totalInput <= 0) return null;
  return Math.min(1, cacheRead / totalInput);
}

export function formatMs(ms: number): string {
  if (!Number.isFinite(ms) || ms < 0) return "0 ms";
  if (ms >= 10000) return `${(ms / 1000).toFixed(1)} s`;
  if (ms >= 1000) return `${(ms / 1000).toFixed(2)} s`;
  return `${Math.round(ms)} ms`;
}

export function formatCompactNumber(num: number): string {
  if (!Number.isFinite(num)) return "0";
  if (Math.abs(num) >= 1_000_000) return `${(num / 1_000_000).toFixed(2)}M`;
  if (Math.abs(num) >= 1_000) return `${(num / 1_000).toFixed(1)}K`;
  return num.toLocaleString("zh-CN");
}

export function formatUsd(amount: number): string {
  if (!Number.isFinite(amount)) return "$0.00";
  if (amount === 0) return "$0.00";
  if (amount < 0.0001) return `$${amount.toFixed(6)}`;
  if (amount < 0.01) return `$${amount.toFixed(4)}`;
  return `$${amount.toFixed(3)}`;
}

export function formatDurationSec(seconds: number): string {
  if (!Number.isFinite(seconds) || seconds <= 0) return "0s";
  const s = Math.round(seconds);
  if (s < 60) return `${s}s`;
  const m = Math.floor(s / 60);
  const remS = s % 60;
  if (m < 60) return remS > 0 ? `${m}m ${remS}s` : `${m}m`;
  const h = Math.floor(m / 60);
  const remM = m % 60;
  return remM > 0 ? `${h}h ${remM}m` : `${h}h`;
}

export function formatDateTime(iso?: string | null): string {
  if (!iso) return "—";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toLocaleString("zh-CN", {
    month: "2-digit",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
    hour12: false,
  });
}

export function formatTimeShort(iso: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toLocaleTimeString("zh-CN", {
    hour: "2-digit",
    minute: "2-digit",
    hour12: false,
  });
}

export function parseCsvList(input: string): string[] {
  return input
    .split(/[,\n]/)
    .map((s) => s.trim())
    .filter(Boolean);
}

export function parseJsonStringMap(input: string): Record<string, string> {
  const trimmed = input.trim();
  if (!trimmed) return {};
  const parsed = JSON.parse(trimmed) as unknown;
  if (typeof parsed !== "object" || parsed === null || Array.isArray(parsed)) {
    throw new Error("必须是 JSON 对象，例如 {\"key\": \"value\"}");
  }
  const result: Record<string, string> = {};
  for (const [k, v] of Object.entries(parsed as Record<string, unknown>)) {
    if (k.trim()) {
      result[k.trim()] = String(v ?? "");
    }
  }
  return result;
}

export function summarizeErrorText(raw: unknown, maxLen = 140): string {
  const text = (raw instanceof Error ? raw.message : String(raw ?? "")).trim();
  if (!text) return "请求失败，请检查上游地址与密钥配置";

  if (text.startsWith("{") || text.startsWith("[")) {
    try {
      const parsed = JSON.parse(text) as Record<string, unknown>;
      const nestedErr =
        typeof parsed.error === "object" && parsed.error !== null
          ? (parsed.error as Record<string, unknown>)
          : null;
      const candidate =
        (typeof nestedErr?.message === "string" && nestedErr.message) ||
        (typeof parsed.message === "string" && parsed.message) ||
        (typeof parsed.msg === "string" && parsed.msg) ||
        (typeof parsed.detail === "string" && parsed.detail) ||
        (typeof parsed.error === "string" && parsed.error) ||
        "";
      if (candidate.trim()) {
        return truncateText(candidate.trim(), maxLen);
      }
      return "上游返回了未识别的 JSON 响应结构";
    } catch {
      if (text.includes('"object":"response"') || text.includes('"error":')) {
        return "上游返回了异常响应内容";
      }
    }
  }

  if (/^<!doctype html|^<html/i.test(text)) {
    const titleMatch = text.match(/<title>([^<]+)<\/title>/i);
    return titleMatch?.[1]?.trim()
      ? truncateText(titleMatch[1].trim(), maxLen)
      : "上游网关返回了 HTML 错误页面";
  }

  return truncateText(text.replace(/\s+/g, " "), maxLen);
}

export function parseJsonObject(input: string): Record<string, unknown> {
  const trimmed = input.trim();
  if (!trimmed) return {};
  const parsed = JSON.parse(trimmed) as unknown;
  if (typeof parsed !== "object" || parsed === null || Array.isArray(parsed)) {
    throw new Error("必须是 JSON 对象，例如 {\"temperature\": 0.7}");
  }
  return parsed as Record<string, unknown>;
}

export function formatBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes < 0) return "0 B";
  if (bytes < 1024) return `${Math.round(bytes)} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  return `${(bytes / (1024 * 1024)).toFixed(2)} MB`;
}

export function formatErrorClassLabel(errorClass?: string): string {
  if (!errorClass) return "";
  return ERROR_CLASS_META[errorClass] ?? errorClass;
}

export function formatOperationLabel(operation?: string): string {
  if (!operation) return "对话";
  return OPERATION_META[operation] ?? operation;
}

export function formatRejectStageLabel(stage?: string): string {
  if (!stage) return "";
  return REJECT_STAGE_META[stage] ?? stage;
}

function indexToAlphaSuffix(index: number): string {
  const letters = "abcdefghijklmnopqrstuvwxyz";
  if (index < letters.length) {
    return letters[index]!;
  }
  const primary = letters[index % letters.length]!;
  const cycle = Math.floor(index / letters.length);
  return `${primary}${cycle}`;
}

export interface PrivacyMasker {
  maskChannel: (name?: string) => string;
  maskKey: (name?: string) => string;
  maskClientKey: (name?: string) => string;
  maskAddress: (addr?: string) => string;
}

export function createPrivacyMasker(enabled: boolean): PrivacyMasker {
  const channelMap = new Map<string, string>();
  const keyMap = new Map<string, string>();
  const clientKeyMap = new Map<string, string>();

  return {
    maskChannel: (name?: string) => {
      const raw = (name ?? "").trim();
      if (!enabled || !raw) return raw;
      const existing = channelMap.get(raw);
      if (existing) return existing;
      const next = `渠道-**${channelMap.size + 1}`;
      channelMap.set(raw, next);
      return next;
    },
    maskKey: (name?: string) => {
      const raw = (name ?? "").trim();
      if (!enabled || !raw) return raw;
      const existing = keyMap.get(raw);
      if (existing) return existing;
      const next = `密钥-**${indexToAlphaSuffix(keyMap.size)}`;
      keyMap.set(raw, next);
      return next;
    },
    maskClientKey: (name?: string) => {
      const raw = (name ?? "").trim();
      if (!enabled || !raw) return raw;
      const existing = clientKeyMap.get(raw);
      if (existing) return existing;
      const next = `访问密钥-**${clientKeyMap.size + 1}`;
      clientKeyMap.set(raw, next);
      return next;
    },
    maskAddress: (addr?: string) => {
      const raw = (addr ?? "").trim();
      if (!enabled || !raw) return raw;
      if (raw.includes("://")) {
        try {
          const parsed = new URL(raw);
          return `${parsed.protocol}//***.***:****`;
        } catch {
          return "***.***.***:****";
        }
      }
      return "***.***.***:****";
    },
  };
}

function truncateText(s: string, maxLen: number): string {
  return s.length <= maxLen ? s : `${s.slice(0, maxLen)}…`;
}
