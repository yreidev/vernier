import type {
  Capability,
  Protocol,
  UpstreamKeyView,
  UpstreamType,
  UpstreamView,
} from "../../../api/client";
import { parseJsonStringMap } from "../../../lib/format";

export const PROTOCOL_OPTIONS: Protocol[] = [
  "anthropic",
  "openai_chat",
  "openai_responses",
  "gemini",
];

export const UPSTREAM_TYPE_OPTIONS: UpstreamType[] = [
  "auto",
  "standard",
  "new_api",
  "sub2api",
  "cchp",
  "cch",
  "litellm",
  "crs",
];

export interface UpstreamFormState {
  name: string;
  protocol: Protocol;
  upstreamType: UpstreamType;
  baseUrl: string;
  proxyUrl: string;
  authHeader: string;
  extraHeadersJson: string;
  costMultiplier: number;
  defaultPriority: number;
  defaultWeight: number;
  supportedModels: string[];
  modelAliasesJson: string;
  probeModel: string;
  paramOverridesJson: string;
  paramDeletesText: string;
  headerOverridesJson: string;
  headerDeletesText: string;
  disabledCapabilities: Capability[];
  mgmtUserId: string;
  mgmtToken: string;
  clearMgmtToken: boolean;
  autoSyncEnabled: boolean;
  intervalMinutes: number;
  excludeAutoGroup: boolean;
  autoCreateGroups: boolean;
  adoptExistingTokens: boolean;
  balAutoCheckEnabled: boolean;
  balIntervalMinutes: number;
  balLowThreshold: number;
  balAutoDisableOnEmpty: boolean;
  balCustomEnabled: boolean;
  balCustomUrl: string;
  balCustomMethod: string;
  balCustomHeadersJson: string;
  balCustomBody: string;
  balCustomJsonPath: string;
  balCustomUsedJsonPath: string;
  balCustomLimitJsonPath: string;
  balCustomDivisor: number;
  balCustomCurrency: string;
  enabled: boolean;
}

export const DEFAULT_UPSTREAM_FORM: UpstreamFormState = {
  name: "",
  protocol: "anthropic",
  upstreamType: "auto",
  baseUrl: "https://api.anthropic.com",
  proxyUrl: "",
  authHeader: "",
  extraHeadersJson: "{}",
  costMultiplier: 1,
  defaultPriority: 100,
  defaultWeight: 100,
  supportedModels: [],
  modelAliasesJson: "{}",
  probeModel: "",
  paramOverridesJson: "{}",
  paramDeletesText: "",
  headerOverridesJson: "{}",
  headerDeletesText: "",
  disabledCapabilities: [],
  mgmtUserId: "",
  mgmtToken: "",
  clearMgmtToken: false,
  autoSyncEnabled: false,
  intervalMinutes: 60,
  excludeAutoGroup: true,
  autoCreateGroups: true,
  adoptExistingTokens: true,
  balAutoCheckEnabled: false,
  balIntervalMinutes: 60,
  balLowThreshold: 5,
  balAutoDisableOnEmpty: false,
  balCustomEnabled: false,
  balCustomUrl: "",
  balCustomMethod: "GET",
  balCustomHeadersJson: "{}",
  balCustomBody: "",
  balCustomJsonPath: "",
  balCustomUsedJsonPath: "",
  balCustomLimitJsonPath: "",
  balCustomDivisor: 1,
  balCustomCurrency: "USD",
  enabled: true,
};

export interface KeyFormState {
  name: string;
  secret: string;
  maxConcurrency: number;
  rpmLimit: number;
  tpmLimit: number;
  priorityOverride: string;
  weightOverride: string;
  groupMultiplier: number;
  modelAllowlist: string[];
  modelSyncExclusions: string[];
  disabledCapabilities: Capability[];
  groupIds: string[];
  upstreamGroup: string;
  enabled: boolean;
}

export const DEFAULT_KEY_FORM: KeyFormState = {
  name: "",
  secret: "",
  maxConcurrency: 10,
  rpmLimit: 0,
  tpmLimit: 0,
  priorityOverride: "",
  weightOverride: "",
  groupMultiplier: 1,
  modelAllowlist: [],
  modelSyncExclusions: [],
  disabledCapabilities: [],
  groupIds: [],
  upstreamGroup: "",
  enabled: true,
};

export function upstreamToFormState(item: UpstreamView): UpstreamFormState {
  const uType = item.upstreamType ?? "auto";
  const bc = item.balanceConfig;
  const custom = bc?.custom ?? null;
  return {
    name: item.name,
    protocol: item.protocol,
    upstreamType: uType,
    baseUrl: item.baseUrl,
    proxyUrl: item.proxyUrl ?? "",
    authHeader: item.authHeader ?? "",
    extraHeadersJson: JSON.stringify(item.extraHeaders ?? {}, null, 2),
    costMultiplier: item.costMultiplier,
    defaultPriority: item.defaultPriority,
    defaultWeight: item.defaultWeight,
    supportedModels: item.supportedModels ?? [],
    modelAliasesJson: JSON.stringify(item.modelAliases ?? {}, null, 2),
    probeModel: item.probeModel ?? "",
    paramOverridesJson: JSON.stringify(item.paramOverrides ?? {}, null, 2),
    paramDeletesText: (item.paramDeletes ?? []).join(", "),
    headerOverridesJson: JSON.stringify(item.headerOverrides ?? {}, null, 2),
    headerDeletesText: (item.headerDeletes ?? []).join(", "),
    disabledCapabilities: item.disabledCapabilities ?? [],
    mgmtUserId: item.mgmtUserId ?? "",
    mgmtToken: "",
    clearMgmtToken: false,
    autoSyncEnabled: item.syncConfig?.autoSyncEnabled ?? false,
    intervalMinutes: item.syncConfig?.intervalMinutes ?? 60,
    excludeAutoGroup: item.syncConfig?.excludeAutoGroup ?? true,
    autoCreateGroups: item.syncConfig?.autoCreateGroups ?? true,
    adoptExistingTokens: item.syncConfig?.adoptExistingTokens ?? true,
    balAutoCheckEnabled: bc?.autoCheckEnabled ?? false,
    balIntervalMinutes: bc?.intervalMinutes ?? 60,
    balLowThreshold: bc?.lowThreshold ?? 5,
    balAutoDisableOnEmpty: bc?.autoDisableOnEmpty ?? false,
    balCustomEnabled: Boolean(custom?.enabled),
    balCustomUrl: custom?.url ?? "",
    balCustomMethod: custom?.method ?? "GET",
    balCustomHeadersJson: JSON.stringify(custom?.headers ?? {}, null, 2),
    balCustomBody: custom?.body ?? "",
    balCustomJsonPath: custom?.jsonPath ?? "",
    balCustomUsedJsonPath: custom?.usedJsonPath ?? "",
    balCustomLimitJsonPath: custom?.limitJsonPath ?? "",
    balCustomDivisor: custom?.divisor && custom.divisor > 0 ? custom.divisor : 1,
    balCustomCurrency: custom?.currency ?? "USD",
    enabled: item.enabled,
  };
}

export function keyToFormState(key: UpstreamKeyView): KeyFormState {
  return {
    name: key.name,
    secret: "",
    maxConcurrency: key.maxConcurrency,
    rpmLimit: key.rpmLimit ?? 0,
    tpmLimit: key.tpmLimit ?? 0,
    priorityOverride: key.priorityOverride != null ? String(key.priorityOverride) : "",
    weightOverride: key.weightOverride != null ? String(key.weightOverride) : "",
    groupMultiplier: key.groupMultiplier > 0 ? key.groupMultiplier : 1,
    modelAllowlist: key.modelAllowlist ?? [],
    modelSyncExclusions: key.modelSyncExclusions ?? [],
    disabledCapabilities: key.disabledCapabilities ?? [],
    groupIds: key.groupIds ?? [],
    upstreamGroup: key.upstreamGroup ?? "",
    enabled: key.enabled,
  };
}

export function parseOptionalInt(raw: string): number | null {
  const t = raw.trim();
  if (!t) return null;
  const n = Number(t);
  return Number.isFinite(n) ? Math.round(n) : null;
}

export function safeParseHeaders(raw: string): Record<string, string> | undefined {
  try {
    const parsed = parseJsonStringMap(raw);
    return Object.keys(parsed).length > 0 ? parsed : undefined;
  } catch {
    return undefined;
  }
}

export function formatRatioSourceLabel(source?: string): string {
  if (!source) return "";
  if (source === "new_api") return "New-API 同步";
  if (source === "cch") return "CCH 用量推导";
  if (source === "cchp") return "CCHP 同步";
  if (source === "sub2api") return "Sub2API 同步";
  if (source === "token_probe" || source === "auto" || source === "synced") return "自动探测";
  if (source === "manual") return "手动设定";
  return "已同步";
}
