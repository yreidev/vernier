import type {
  GroupUpstreamBindingInput,
  QueuePolicy,
  RouteGroupView,
  RoutingStrategy,
} from "../../../api/client";
import { parseCsvList } from "../../../lib/format";

export const QUEUE_POLICIES: QueuePolicy[] = ["block", "reject", "drop_oldest"];

export interface ModelFallbackRow {
  source: string;
  targetsText: string;
}

export interface ContextFallbackRow {
  source: string;
  target: string;
}

export interface GroupEditorState {
  slug: string;
  name: string;
  description: string;
  routingStrategy: RoutingStrategy;
  allowCrossProtocol: boolean;
  hedgeEnabled: boolean;
  firstContentTimeoutMs: number;
  maxSwitches: number;
  outlierMaxEjectionPct: number;
  stickyEnabled: boolean;
  modelAllowlist: string[];
  fallbackGroupIds: string[];
  modelFallbackRows: ModelFallbackRow[];
  contextFallbackRows: ContextFallbackRow[];
  queuePolicy: QueuePolicy;
  queueMaxSize: number;
  queueTimeoutMs: number;
  stickyWaitMs: number;
  enabled: boolean;
  bindings: GroupUpstreamBindingInput[];
}

export function groupToEditorState(group: RouteGroupView): GroupEditorState {
  const modelFallbackRows: ModelFallbackRow[] = Object.entries(
    group.modelFallbacks ?? {},
  ).map(([source, targets]) => ({
    source,
    targetsText: (targets ?? []).join(", "),
  }));

  const contextFallbackRows: ContextFallbackRow[] = Object.entries(
    group.contextFallbacks ?? {},
  ).map(([source, target]) => ({
    source,
    target: target ?? "",
  }));

  return {
    slug: group.slug,
    name: group.name,
    description: group.description ?? "",
    routingStrategy: group.routingStrategy,
    allowCrossProtocol: group.allowCrossProtocol,
    hedgeEnabled: group.hedgeEnabled,
    firstContentTimeoutMs: group.firstContentTimeoutMs,
    maxSwitches: group.maxSwitches,
    outlierMaxEjectionPct: group.outlierMaxEjectionPct,
    stickyEnabled: group.stickyEnabled,
    modelAllowlist: group.modelAllowlist ?? [],
    fallbackGroupIds: group.fallbackGroupIds ?? [],
    modelFallbackRows,
    contextFallbackRows,
    queuePolicy: group.queuePolicy ?? "block",
    queueMaxSize: group.queueMaxSize ?? 128,
    queueTimeoutMs: group.queueTimeoutMs ?? 2000,
    stickyWaitMs: group.stickyWaitMs ?? 1500,
    enabled: group.enabled,
    bindings: (group.bindings ?? []).map((b) => ({
      upstreamId: b.upstreamId,
      priorityOverride: b.priorityOverride ?? null,
      weightOverride: b.weightOverride ?? null,
      modelRewrites: b.modelRewrites ?? {},
      paramOverrides: b.paramOverrides,
      paramDeletes: b.paramDeletes,
      headerOverrides: b.headerOverrides,
      headerDeletes: b.headerDeletes,
    })),
  };
}

export function buildModelFallbacksMap(
  rows: ModelFallbackRow[],
): Record<string, string[]> {
  const out: Record<string, string[]> = {};
  for (const row of rows) {
    const key = row.source.trim();
    const targets = parseCsvList(row.targetsText);
    if (key && targets.length > 0) {
      out[key] = targets;
    }
  }
  return out;
}

export function buildContextFallbacksMap(
  rows: ContextFallbackRow[],
): Record<string, string> {
  const out: Record<string, string> = {};
  for (const row of rows) {
    const key = row.source.trim();
    const target = row.target.trim();
    if (key && target) {
      out[key] = target;
    }
  }
  return out;
}
