import { useCallback, useMemo, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { createColumnHelper } from "@tanstack/react-table";
import {
  Alert,
  Button,
  Card,
  Chip,
  Description,
  Disclosure,
  Drawer,
  Input,
  Label,
  ListBox,
  Meter,
  Modal,
  NumberField,
  SearchField,
  Select,
  Skeleton,
  Switch,
  TextArea,
  TextField,
  Tooltip,
  toast,
} from "@heroui/react";
import {
  ArrowsRotateRight,
  ChevronDown,
  ChevronRight,
  CircleDollar,
  Layers,
  Pencil,
  Play,
  Plus,
  Server,
  Shield,
  TrashBin,
  Wallet,
} from "@gravity-ui/icons";
import {
  apiClient,
  unwrapData,
  unwrapVoid,
  type Capability,
  type FetchModelsPreviewRequest,
  type ProbeKeyResponse,
  type Protocol,
  type UpstreamCandidateGroup,
  type UpstreamKeysBatchRequest,
  type UpstreamKeyCreateRequest,
  type UpstreamKeyUpdateRequest,
  type UpstreamKeyView,
  type UpstreamType,
  type UpstreamUpsertRequest,
  type UpstreamView,
} from "../api/client";
import {
  formatCompactNumber,
  formatDateTime,
  formatDurationSec,
  formatGroupDisplayLabel,
  formatMs,
  formatMultiplierCompact,
  formatRatioPct,
  parseCsvList,
  parseJsonObject,
  parseJsonStringMap,
  PROTOCOL_META,
  summarizeErrorText,
  UPSTREAM_TYPE_META,
} from "../lib/format";
import { useUnsavedGuard } from "../lib/useUnsavedGuard";
import { DataTable } from "../components/common/DataTable";
import { SegmentedTabs } from "../components/common/SegmentedTabs";
import { ConfirmDeleteDialog } from "../components/common/ConfirmDeleteDialog";
import { UnsavedChangesBar } from "../components/common/UnsavedChangesBar";
import {
  HealthTierChip,
  ProtocolChip,
} from "../components/domain/HealthTierChip";
import { BalanceBadge } from "../components/domain/BalanceBadge";
import { CapabilityToggleGroup } from "../components/domain/CapabilityToggleGroup";
import { ErrorRulesDrawer } from "../components/domain/ErrorRulesDrawer";
import { GroupMultiSelectField } from "../components/domain/GroupMultiSelectField";
import { ModelPickerField } from "../components/domain/ModelPickerField";
import { NewApiGroupSyncDrawer } from "../components/domain/NewApiGroupSyncDrawer";

const PROTOCOL_OPTIONS: Protocol[] = [
  "anthropic",
  "openai_chat",
  "openai_responses",
  "gemini",
];

const UPSTREAM_TYPE_OPTIONS: UpstreamType[] = [
  "auto",
  "standard",
  "new_api",
  "sub2api",
  "cchp",
  "cch",
  "litellm",
  "crs",
];

interface UpstreamFormState {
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

const DEFAULT_UPSTREAM_FORM: UpstreamFormState = {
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

interface KeyFormState {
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

const DEFAULT_KEY_FORM: KeyFormState = {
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

const keyColumnHelper = createColumnHelper<UpstreamKeyView>();

function parseOptionalInt(raw: string): number | null {
  const t = raw.trim();
  if (!t) return null;
  const n = Number(t);
  return Number.isFinite(n) ? Math.round(n) : null;
}

function safeParseHeaders(raw: string): Record<string, string> | undefined {
  try {
    const parsed = parseJsonStringMap(raw);
    return Object.keys(parsed).length > 0 ? parsed : undefined;
  } catch {
    return undefined;
  }
}

function formatRatioSourceLabel(source?: string): string {
  if (!source) return "";
  if (source === "new_api") return "New-API 同步";
  if (source === "cch") return "CCH 用量推导";
  if (source === "cchp") return "CCHP 同步";
  if (source === "sub2api") return "Sub2API 同步";
  if (source === "token_probe" || source === "auto" || source === "synced") return "自动探测";
  if (source === "manual") return "手动设定";
  return "已同步";
}

export function UpstreamsPage() {
  const queryClient = useQueryClient();
  const [protocolFilter, setProtocolFilter] = useState<string>("all");
  const [groupFilter, setGroupFilter] = useState<string>("all");
  const [search, setSearch] = useState("");
  const [collapsedMap, setCollapsedMap] = useState<Record<string, boolean>>({});
  const [probeResults, setProbeResults] = useState<Record<string, ProbeKeyResponse>>({});

  // Upstream Drawer state
  const [upstreamDrawerOpen, setUpstreamDrawerOpen] = useState(false);
  const [editingUpstream, setEditingUpstream] = useState<UpstreamView | null>(null);
  const [upstreamForm, setUpstreamForm] = useState<UpstreamFormState>(DEFAULT_UPSTREAM_FORM);
  const [upstreamBaselineJson, setUpstreamBaselineJson] = useState<string>(() =>
    JSON.stringify(DEFAULT_UPSTREAM_FORM),
  );
  const [upstreamFormError, setUpstreamFormError] = useState<string | null>(null);
  const [newApiSectionOpen, setNewApiSectionOpen] = useState(false);
  const [balanceSectionOpen, setBalanceSectionOpen] = useState(false);
  const [advancedOverridesOpen, setAdvancedOverridesOpen] = useState(false);

  // Key Drawer state
  const [keyDrawerOpen, setKeyDrawerOpen] = useState(false);
  const [targetUpstreamForKey, setTargetUpstreamForKey] = useState<UpstreamView | null>(null);
  const [editingKey, setEditingKey] = useState<UpstreamKeyView | null>(null);
  const [keyForm, setKeyForm] = useState<KeyFormState>(DEFAULT_KEY_FORM);
  const [keyBaselineJson, setKeyBaselineJson] = useState<string>(() =>
    JSON.stringify(DEFAULT_KEY_FORM),
  );
  const [keyFormError, setKeyFormError] = useState<string | null>(null);

  // Error Rules Drawer state
  const [errorRulesOpen, setErrorRulesOpen] = useState(false);

  // Lightweight Upstream Model Sync Modal state
  const [syncModelsModalUpstream, setSyncModelsModalUpstream] = useState<UpstreamView | null>(
    null,
  );
  const [syncModelsSelection, setSyncModelsSelection] = useState<string[]>([]);

  // New-API Group Sync Drawer state
  const [newApiSyncUpstream, setNewApiSyncUpstream] = useState<UpstreamView | null>(null);

  // Candidate Upstream Group Selection Modal (when sync-ratio returns needs_group_selection)
  const [ratioGroupModalState, setRatioGroupModalState] = useState<{
    keyId: string;
    keyName: string;
    candidates: UpstreamCandidateGroup[];
  } | null>(null);

  // Batch Set Groups Modal state
  const [batchGroupsModalState, setBatchGroupsModalState] = useState<{
    keyIds: string[];
    selectedGroupIds: string[];
    clearTableSelection: () => void;
  } | null>(null);

  // Delete confirmation dialog state
  const [deleteTarget, setDeleteTarget] = useState<
    | { kind: "upstream"; id: string; name: string }
    | { kind: "key"; id: string; name: string }
    | null
  >(null);

  const upstreamsQuery = useQuery({
    queryKey: ["upstreams"],
    queryFn: async () => {
      const res = await apiClient.GET("/upstreams");
      return unwrapData(res);
    },
    refetchInterval: 10_000,
  });

  const groupsQuery = useQuery({
    queryKey: ["groups"],
    queryFn: async () => {
      const res = await apiClient.GET("/groups");
      return unwrapData(res);
    },
  });

  const groups = groupsQuery.data?.items ?? [];
  const upstreams = upstreamsQuery.data?.items ?? [];

  const groupNameMap = useMemo(
    () => new Map(groups.map((g) => [g.id, g.name])),
    [groups],
  );

  // Map upstreamId -> bound groupIds (channel-level bindings)
  const channelBoundGroupsMap = useMemo(() => {
    const map = new Map<string, Set<string>>();
    for (const g of groups) {
      for (const b of g.bindings ?? []) {
        let set = map.get(b.upstreamId);
        if (!set) {
          set = new Set<string>();
          map.set(b.upstreamId, set);
        }
        set.add(g.id);
      }
    }
    return map;
  }, [groups]);

  // Union of all configured models for convenience
  const allConfiguredModels = useMemo(() => {
    const set = new Set<string>();
    for (const u of upstreams) {
      for (const m of u.supportedModels ?? []) {
        if (m.trim()) set.add(m.trim());
      }
    }
    return Array.from(set);
  }, [upstreams]);

  const refreshUpstreamsAndGroups = () => {
    void queryClient.invalidateQueries({ queryKey: ["upstreams"] });
    void queryClient.invalidateQueries({ queryKey: ["groups"] });
    void queryClient.invalidateQueries({ queryKey: ["overview"] });
  };

  const saveUpstreamMutation = useMutation({
    mutationFn: async (payload: { id?: string; body: UpstreamUpsertRequest }) => {
      if (payload.id) {
        const res = await apiClient.PUT("/upstreams/{upstreamId}", {
          params: { path: { upstreamId: payload.id } },
          body: payload.body,
        });
        return unwrapData(res);
      }
      const res = await apiClient.POST("/upstreams", { body: payload.body });
      return unwrapData(res);
    },
    onSuccess: (_, vars) => {
      toast.success(vars.id ? "渠道配置已更新" : "已创建上游渠道");
      setUpstreamDrawerOpen(false);
      setSyncModelsModalUpstream(null);
      refreshUpstreamsAndGroups();
    },
    onError: (err) => {
      setUpstreamFormError((err as Error).message || "保存失败");
    },
  });

  const deleteUpstreamMutation = useMutation({
    mutationFn: async (upstreamId: string) => {
      const res = await apiClient.DELETE("/upstreams/{upstreamId}", {
        params: { path: { upstreamId } },
      });
      unwrapVoid(res);
    },
    onSuccess: () => {
      toast.success("供应商已删除");
      refreshUpstreamsAndGroups();
    },
    onError: (err) => {
      toast.danger(`删除失败：${(err as Error).message}`);
    },
  });

  const syncUpstreamAllRatiosMutation = useMutation({
    mutationFn: async (upstreamId: string) => {
      const res = await apiClient.POST("/upstreams/{upstreamId}/sync-ratios", {
        params: { path: { upstreamId } },
      });
      return unwrapData(res);
    },
    onSuccess: (res) => {
      if (res.syncedCount > 0) {
        toast.success(
          `已同步 ${res.syncedCount}/${res.totalKeys} 把密钥倍率${
            res.skippedCount > 0 ? `（跳过 ${res.skippedCount} 把需手动选分组或不支持的密钥）` : ""
          }`,
        );
      } else {
        toast.warning(
          `已完成探测：共 ${res.totalKeys} 把密钥，暂无可自动更新倍率的密钥（可单行点击「同步倍率」选择分组）`,
        );
      }
      refreshUpstreamsAndGroups();
    },
    onError: (err) => {
      toast.danger("同步全部倍率失败", {
        description: summarizeErrorText(err),
      });
    },
  });

  const checkAllBalancesMutation = useMutation({
    mutationFn: async () => {
      const res = await apiClient.POST("/upstreams/check-balances");
      return unwrapData(res);
    },
    onSuccess: (res) => {
      if (res.errors > 0) {
        toast.warning(
          `余额巡检完成：已检测 ${res.checkedUpstreams} 个渠道 / ${res.checkedKeys} 把密钥（${res.errors} 把异常）`,
        );
      } else {
        toast.success(
          `余额巡检完成：已更新 ${res.checkedUpstreams} 个渠道 / ${res.checkedKeys} 把密钥`,
        );
      }
      refreshUpstreamsAndGroups();
    },
    onError: (err) => {
      toast.danger("全部余额检测失败", {
        description: summarizeErrorText(err),
      });
    },
  });

  const checkUpstreamBalanceMutation = useMutation({
    mutationFn: async (upstreamId: string) => {
      const res = await apiClient.POST("/upstreams/{upstreamId}/check-balance", {
        params: { path: { upstreamId } },
      });
      return unwrapData(res);
    },
    onSuccess: (res) => {
      const autoDisabledCount = res.keys.filter((k) => k.autoDisabled).length;
      if (res.snapshot?.status === "error") {
        toast.warning(`渠道「${res.upstreamName}」部分或全部余额查询异常`, {
          description: res.snapshot.error || undefined,
        });
      } else {
        toast.success(
          `渠道「${res.upstreamName}」余额已更新${autoDisabledCount > 0 ? `（${autoDisabledCount} 把耗尽密钥已自动禁用）` : ""}`,
        );
      }
      refreshUpstreamsAndGroups();
    },
    onError: (err) => {
      toast.danger("检测渠道余额失败", {
        description: summarizeErrorText(err),
      });
    },
  });

  const checkKeyBalanceMutation = useMutation({
    mutationFn: async (keyId: string) => {
      const res = await apiClient.POST("/upstream-keys/{keyId}/check-balance", {
        params: { path: { keyId } },
      });
      return unwrapData(res);
    },
    onSuccess: (res) => {
      if (res.autoDisabled) {
        toast.warning(`密钥「${res.keyName}」余额耗尽，已按配置自动禁用`);
      } else if (res.snapshot?.status === "error") {
        toast.warning(`密钥「${res.keyName}」余额查询失败`, {
          description: res.snapshot.error || undefined,
        });
      } else {
        toast.success(`密钥「${res.keyName}」余额已刷新`);
      }
      refreshUpstreamsAndGroups();
    },
    onError: (err) => {
      toast.danger("检测密钥余额失败", {
        description: summarizeErrorText(err),
      });
    },
  });

  const syncSingleKeyRatioMutation = useMutation({
    mutationFn: async ({
      keyId,
      keyName,
      upstreamGroup,
    }: {
      keyId: string;
      keyName: string;
      upstreamGroup?: string;
    }) => {
      const res = await apiClient.POST("/upstream-keys/{keyId}/sync-ratio", {
        params: { path: { keyId } },
        body: upstreamGroup ? { upstreamGroup } : {},
      });
      return { data: unwrapData(res), keyName };
    },
    onSuccess: ({ data, keyName }) => {
      if (data.status === "needs_group_selection" && (data.candidateGroups ?? []).length > 0) {
        setRatioGroupModalState({
          keyId: data.keyId,
          keyName,
          candidates: data.candidateGroups ?? [],
        });
        return;
      }
      setRatioGroupModalState(null);
      if (data.status === "synced") {
        const multText =
          data.multiplier != null ? `×${data.multiplier.toFixed(2)}` : "最新倍率";
        const grpText = data.upstreamGroup ? ` · ${data.upstreamGroup}` : "";
        toast.success(`密钥「${keyName}」倍率已同步：${multText}${grpText}`);
        refreshUpstreamsAndGroups();
      } else {
        toast.warning(`密钥「${keyName}」暂未更新倍率`, {
          description: summarizeErrorText(
            data.message || "所在上游暂不支持自动探测倍率",
          ),
        });
      }
    },
    onError: (err) => {
      toast.danger("同步密钥倍率失败", {
        description: summarizeErrorText(err),
      });
    },
  });

  const batchKeysMutation = useMutation({
    mutationFn: async (body: UpstreamKeysBatchRequest) => {
      const res = await apiClient.POST("/upstream-keys/batch", { body });
      return unwrapData(res);
    },
    onSuccess: (res) => {
      toast.success(res.message || `已批量处理 ${res.affectedCount} 把密钥`);
      refreshUpstreamsAndGroups();
    },
    onError: (err) => {
      toast.danger("批量操作失败", {
        description: summarizeErrorText(err),
      });
    },
  });

  const saveKeyMutation = useMutation({
    mutationFn: async (payload: {
      upstreamId: string;
      keyId?: string;
      createBody?: UpstreamKeyCreateRequest;
      updateBody?: UpstreamKeyUpdateRequest;
    }) => {
      if (payload.keyId && payload.updateBody) {
        const res = await apiClient.PUT("/upstream-keys/{keyId}", {
          params: { path: { keyId: payload.keyId } },
          body: payload.updateBody,
        });
        return unwrapData(res);
      }
      if (payload.createBody) {
        const res = await apiClient.POST("/upstreams/{upstreamId}/keys", {
          params: { path: { upstreamId: payload.upstreamId } },
          body: payload.createBody,
        });
        return unwrapData(res);
      }
      throw new Error("无效的密钥请求参数");
    },
    onSuccess: (_, vars) => {
      toast.success(vars.keyId ? "上游密钥已更新" : "已添加上游密钥");
      setKeyDrawerOpen(false);
      refreshUpstreamsAndGroups();
    },
    onError: (err) => {
      setKeyFormError((err as Error).message || "保存密钥失败");
    },
  });

  const toggleKeyEnabledMutation = useMutation({
    mutationFn: async ({ key, enabled }: { key: UpstreamKeyView; enabled: boolean }) => {
      const res = await apiClient.PUT("/upstream-keys/{keyId}", {
        params: { path: { keyId: key.id } },
        body: {
          name: key.name,
          maxConcurrency: key.maxConcurrency,
          rpmLimit: key.rpmLimit ?? 0,
          tpmLimit: key.tpmLimit ?? 0,
          priorityOverride: key.priorityOverride ?? null,
          weightOverride: key.weightOverride ?? null,
          groupMultiplier: key.groupMultiplier,
          modelAllowlist: key.modelAllowlist ?? [],
          modelSyncExclusions: key.modelSyncExclusions ?? [],
          disabledCapabilities: key.disabledCapabilities ?? [],
          groupIds: key.groupIds ?? [],
          upstreamGroup: key.upstreamGroup || undefined,
          enabled,
        },
      });
      return unwrapData(res);
    },
    onSuccess: () => {
      refreshUpstreamsAndGroups();
    },
    onError: (err) => {
      toast.danger(`切换状态失败：${(err as Error).message}`);
    },
  });

  const deleteKeyMutation = useMutation({
    mutationFn: async (keyId: string) => {
      const res = await apiClient.DELETE("/upstream-keys/{keyId}", {
        params: { path: { keyId } },
      });
      unwrapVoid(res);
    },
    onSuccess: () => {
      toast.success("上游密钥已删除");
      refreshUpstreamsAndGroups();
    },
    onError: (err) => {
      toast.danger(`删除密钥失败：${(err as Error).message}`);
    },
  });

  const resetKeyHealthMutation = useMutation({
    mutationFn: async (keyId: string) => {
      const res = await apiClient.POST("/upstream-keys/{keyId}/reset-health", {
        params: { path: { keyId } },
      });
      return unwrapData(res);
    },
    onSuccess: (key) => {
      toast.success(`已重置 ${key.name} 的冷却、离群与模型局部隔离状态`);
      refreshUpstreamsAndGroups();
    },
    onError: (err) => {
      toast.danger(`重置健康状态失败：${(err as Error).message}`);
    },
  });

  const probeKeyMutation = useMutation({
    mutationFn: async ({ keyId, model }: { keyId: string; model?: string }) => {
      const res = await apiClient.POST("/upstream-keys/{keyId}/probe", {
        params: { path: { keyId } },
        body: model ? { model } : {},
      });
      return unwrapData(res);
    },
    onSuccess: (result) => {
      setProbeResults((prev) => ({ ...prev, [result.keyId]: result }));
      if (result.ok) {
        toast.success(`拨测通过 · HTTP ${result.statusCode}`, {
          description: `耗时 ${formatMs(result.latencyMs)} · 模型 ${result.model}`,
        });
      } else {
        toast.warning(
          `拨测未通过 · ${result.statusCode ? `HTTP ${result.statusCode}` : "连接失败"}`,
          {
            description: `${summarizeErrorText(result.error || "上游拒绝请求")}（模型 ${result.model}）`,
          },
        );
      }
      refreshUpstreamsAndGroups();
    },
    onError: (err) => {
      toast.danger("拨测请求失败", {
        description: summarizeErrorText(err),
      });
    },
  });

  const openCreateUpstream = () => {
    setEditingUpstream(null);
    setUpstreamForm(DEFAULT_UPSTREAM_FORM);
    setUpstreamBaselineJson(JSON.stringify(DEFAULT_UPSTREAM_FORM));
    setUpstreamFormError(null);
    setNewApiSectionOpen(false);
    setBalanceSectionOpen(false);
    setAdvancedOverridesOpen(false);
    setUpstreamDrawerOpen(true);
  };

  const openEditUpstream = (item: UpstreamView) => {
    const uType = item.upstreamType ?? "auto";
    const bc = item.balanceConfig;
    const custom = bc?.custom ?? null;
    const nextForm: UpstreamFormState = {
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
    setEditingUpstream(item);
    setUpstreamForm(nextForm);
    setUpstreamBaselineJson(JSON.stringify(nextForm));
    setNewApiSectionOpen(
      uType === "new_api" ||
        Boolean(item.hasMgmtToken) ||
        Boolean(item.syncConfig?.autoSyncEnabled),
    );
    setBalanceSectionOpen(
      Boolean(bc?.autoCheckEnabled) ||
        Boolean(bc?.autoDisableOnEmpty) ||
        Boolean(custom?.enabled),
    );
    setAdvancedOverridesOpen(
      Object.keys(item.paramOverrides ?? {}).length > 0 ||
        (item.paramDeletes ?? []).length > 0 ||
        Object.keys(item.headerOverrides ?? {}).length > 0 ||
        (item.headerDeletes ?? []).length > 0 ||
        (item.disabledCapabilities ?? []).length > 0,
    );
    setUpstreamFormError(null);
    setUpstreamDrawerOpen(true);
  };

  const handleSubmitUpstreamAsync = useCallback(async (): Promise<boolean> => {
    setUpstreamFormError(null);
    if (!upstreamForm.name.trim() || !upstreamForm.baseUrl.trim()) {
      setUpstreamFormError("供应商名称与上游地址不能为空");
      return false;
    }
    let extraHeaders: Record<string, string>;
    let modelAliases: Record<string, string>;
    let paramOverrides: Record<string, unknown>;
    let headerOverrides: Record<string, string>;
    let balCustomHeaders: Record<string, string>;
    try {
      extraHeaders = parseJsonStringMap(upstreamForm.extraHeadersJson);
      modelAliases = parseJsonStringMap(upstreamForm.modelAliasesJson);
      paramOverrides = parseJsonObject(upstreamForm.paramOverridesJson);
      headerOverrides = parseJsonStringMap(upstreamForm.headerOverridesJson);
      balCustomHeaders = upstreamForm.balCustomEnabled
        ? parseJsonStringMap(upstreamForm.balCustomHeadersJson)
        : {};
    } catch (e) {
      setUpstreamFormError(`JSON 解析错误：${(e as Error).message}`);
      return false;
    }

    const body: UpstreamUpsertRequest = {
      name: upstreamForm.name.trim(),
      protocol: upstreamForm.protocol,
      baseUrl: upstreamForm.baseUrl.trim(),
      proxyUrl: upstreamForm.proxyUrl.trim() || undefined,
      authHeader: upstreamForm.authHeader.trim() || undefined,
      extraHeaders,
      costMultiplier: upstreamForm.costMultiplier,
      defaultPriority: upstreamForm.defaultPriority,
      defaultWeight: upstreamForm.defaultWeight,
      supportedModels: upstreamForm.supportedModels,
      modelAliases,
      probeModel: upstreamForm.probeModel.trim() || undefined,
      paramOverrides,
      paramDeletes: parseCsvList(upstreamForm.paramDeletesText),
      headerOverrides,
      headerDeletes: parseCsvList(upstreamForm.headerDeletesText),
      disabledCapabilities: upstreamForm.disabledCapabilities,
      upstreamType: upstreamForm.upstreamType,
      mgmtUserId: upstreamForm.mgmtUserId.trim() || undefined,
      mgmtToken: upstreamForm.mgmtToken.trim() || undefined,
      clearMgmtToken: upstreamForm.clearMgmtToken,
      syncConfig: {
        autoSyncEnabled: upstreamForm.autoSyncEnabled,
        intervalMinutes: Math.max(5, upstreamForm.intervalMinutes),
        excludeAutoGroup: upstreamForm.excludeAutoGroup,
        autoCreateGroups: upstreamForm.autoCreateGroups,
        adoptExistingTokens: upstreamForm.adoptExistingTokens,
      },
      balanceConfig: {
        autoCheckEnabled: upstreamForm.balAutoCheckEnabled,
        intervalMinutes: Math.min(1440, Math.max(5, upstreamForm.balIntervalMinutes)),
        lowThreshold: Math.max(0, upstreamForm.balLowThreshold),
        autoDisableOnEmpty: upstreamForm.balAutoDisableOnEmpty,
        custom: upstreamForm.balCustomEnabled
          ? {
              enabled: true,
              url: upstreamForm.balCustomUrl.trim(),
              method: upstreamForm.balCustomMethod.trim() || "GET",
              headers: balCustomHeaders,
              body: upstreamForm.balCustomBody,
              jsonPath: upstreamForm.balCustomJsonPath.trim() || undefined,
              usedJsonPath: upstreamForm.balCustomUsedJsonPath.trim() || undefined,
              limitJsonPath: upstreamForm.balCustomLimitJsonPath.trim() || undefined,
              divisor: upstreamForm.balCustomDivisor > 0 ? upstreamForm.balCustomDivisor : 1,
              currency: upstreamForm.balCustomCurrency.trim() || "USD",
            }
          : { enabled: false },
      },
      enabled: upstreamForm.enabled,
    };

    try {
      await saveUpstreamMutation.mutateAsync({ id: editingUpstream?.id, body });
      setUpstreamBaselineJson(JSON.stringify(upstreamForm));
      return true;
    } catch {
      return false;
    }
  }, [editingUpstream?.id, saveUpstreamMutation, upstreamForm]);

  const handleSubmitUpstream = () => {
    void handleSubmitUpstreamAsync();
  };

  const openSyncModelsModal = (upstream: UpstreamView) => {
    setSyncModelsModalUpstream(upstream);
    setSyncModelsSelection(upstream.supportedModels ?? []);
  };

  const handleConfirmSyncModelsModal = () => {
    if (!syncModelsModalUpstream) return;
    const u = syncModelsModalUpstream;
    const body: UpstreamUpsertRequest = {
      name: u.name,
      protocol: u.protocol,
      baseUrl: u.baseUrl,
      proxyUrl: u.proxyUrl || undefined,
      authHeader: u.authHeader || undefined,
      extraHeaders: u.extraHeaders ?? {},
      costMultiplier: u.costMultiplier,
      defaultPriority: u.defaultPriority,
      defaultWeight: u.defaultWeight,
      supportedModels: syncModelsSelection,
      modelAliases: u.modelAliases ?? {},
      probeModel: u.probeModel || undefined,
      paramOverrides: u.paramOverrides ?? {},
      paramDeletes: u.paramDeletes ?? [],
      headerOverrides: u.headerOverrides ?? {},
      headerDeletes: u.headerDeletes ?? [],
      disabledCapabilities: u.disabledCapabilities ?? [],
      upstreamType: u.upstreamType ?? "auto",
      mgmtUserId: u.mgmtUserId || undefined,
      clearMgmtToken: false,
      syncConfig: u.syncConfig
        ? {
            autoSyncEnabled: u.syncConfig.autoSyncEnabled,
            intervalMinutes: u.syncConfig.intervalMinutes,
            excludeAutoGroup: u.syncConfig.excludeAutoGroup,
            autoCreateGroups: u.syncConfig.autoCreateGroups,
            adoptExistingTokens: u.syncConfig.adoptExistingTokens,
          }
        : undefined,
      enabled: u.enabled,
    };
    saveUpstreamMutation.mutate({ id: u.id, body });
  };

  const openCreateKey = (upstream: UpstreamView) => {
    setTargetUpstreamForKey(upstream);
    setEditingKey(null);
    setKeyForm(DEFAULT_KEY_FORM);
    setKeyBaselineJson(JSON.stringify(DEFAULT_KEY_FORM));
    setKeyFormError(null);
    setKeyDrawerOpen(true);
  };

  const openEditKey = (upstream: UpstreamView, key: UpstreamKeyView) => {
    const nextForm: KeyFormState = {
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
    setTargetUpstreamForKey(upstream);
    setEditingKey(key);
    setKeyForm(nextForm);
    setKeyBaselineJson(JSON.stringify(nextForm));
    setKeyFormError(null);
    setKeyDrawerOpen(true);
  };

  const handleSubmitKeyAsync = useCallback(async (): Promise<boolean> => {
    if (!targetUpstreamForKey) return false;
    setKeyFormError(null);
    if (!keyForm.name.trim()) {
      setKeyFormError("密钥名称不能为空");
      return false;
    }
    if (!editingKey && !keyForm.secret.trim()) {
      setKeyFormError("新建密钥必须提供上游 API 密钥");
      return false;
    }

    const common = {
      name: keyForm.name.trim(),
      maxConcurrency: Math.max(1, keyForm.maxConcurrency),
      rpmLimit: Math.max(0, Math.round(keyForm.rpmLimit)),
      tpmLimit: Math.max(0, Math.round(keyForm.tpmLimit)),
      priorityOverride: parseOptionalInt(keyForm.priorityOverride),
      weightOverride: parseOptionalInt(keyForm.weightOverride),
      groupMultiplier: keyForm.groupMultiplier > 0 ? keyForm.groupMultiplier : 1,
      modelAllowlist: keyForm.modelAllowlist,
      modelSyncExclusions: keyForm.modelSyncExclusions,
      disabledCapabilities: keyForm.disabledCapabilities,
      groupIds: keyForm.groupIds,
      upstreamGroup: keyForm.upstreamGroup.trim() || undefined,
      enabled: keyForm.enabled,
    };

    try {
      if (editingKey) {
        await saveKeyMutation.mutateAsync({
          upstreamId: targetUpstreamForKey.id,
          keyId: editingKey.id,
          updateBody: {
            ...common,
            secret: keyForm.secret.trim() ? keyForm.secret.trim() : undefined,
          },
        });
      } else {
        await saveKeyMutation.mutateAsync({
          upstreamId: targetUpstreamForKey.id,
          createBody: {
            ...common,
            secret: keyForm.secret.trim(),
          },
        });
      }
      setKeyBaselineJson(JSON.stringify(keyForm));
      return true;
    } catch {
      return false;
    }
  }, [editingKey, keyForm, saveKeyMutation, targetUpstreamForKey]);

  const handleSubmitKey = () => {
    void handleSubmitKeyAsync();
  };

  const isUpstreamDirty =
    upstreamDrawerOpen && JSON.stringify(upstreamForm) !== upstreamBaselineJson;
  const isKeyDirty =
    keyDrawerOpen && JSON.stringify(keyForm) !== keyBaselineJson;

  const unsavedGuard = useUnsavedGuard({
    isDirty: isUpstreamDirty || isKeyDirty,
    onSave: async () => {
      if (isUpstreamDirty) return handleSubmitUpstreamAsync();
      if (isKeyDirty) return handleSubmitKeyAsync();
      return true;
    },
    onDiscard: () => {
      if (isUpstreamDirty) {
        setUpstreamForm(JSON.parse(upstreamBaselineJson) as UpstreamFormState);
        setUpstreamFormError(null);
      }
      if (isKeyDirty) {
        setKeyForm(JSON.parse(keyBaselineJson) as KeyFormState);
        setKeyFormError(null);
      }
    },
  });

  // Helper: check whether a key belongs to a given route group id
  const doesKeyMatchGroup = (upstreamId: string, key: UpstreamKeyView, gid: string): boolean => {
    const explicitGroups = key.groupIds ?? [];
    if (explicitGroups.length > 0) {
      return explicitGroups.includes(gid);
    }
    return channelBoundGroupsMap.get(upstreamId)?.has(gid) ?? false;
  };

  const filteredUpstreams = useMemo(() => {
    const q = search.trim().toLowerCase();
    return upstreams.filter((u) => {
      if (protocolFilter !== "all" && u.protocol !== protocolFilter) return false;
      if (groupFilter !== "all") {
        const channelBound = channelBoundGroupsMap.get(u.id)?.has(groupFilter) ?? false;
        const anyKeyBound = (u.keys ?? []).some((k) =>
          doesKeyMatchGroup(u.id, k, groupFilter),
        );
        if (!channelBound && !anyKeyBound) return false;
      }
      if (!q) return true;
      return (
        u.name.toLowerCase().includes(q) ||
        u.baseUrl.toLowerCase().includes(q) ||
        (u.keys ?? []).some(
          (k) =>
            k.name.toLowerCase().includes(q) ||
            (k.upstreamGroup ?? "").toLowerCase().includes(q),
        )
      );
    });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [channelBoundGroupsMap, groupFilter, protocolFilter, search, upstreams]);

  // FetchModelsPreviewRequest for Upstream Drawer
  const upstreamDrawerFetchSource = useMemo<FetchModelsPreviewRequest>(() => {
    return {
      upstreamId: editingUpstream?.id,
      protocol: upstreamForm.protocol,
      baseUrl: upstreamForm.baseUrl.trim() || undefined,
      proxyUrl: upstreamForm.proxyUrl.trim() || undefined,
      authHeader: upstreamForm.authHeader.trim() || undefined,
      extraHeaders: safeParseHeaders(upstreamForm.extraHeadersJson),
    };
  }, [
    editingUpstream?.id,
    upstreamForm.authHeader,
    upstreamForm.baseUrl,
    upstreamForm.extraHeadersJson,
    upstreamForm.protocol,
    upstreamForm.proxyUrl,
  ]);

  // FetchModelsPreviewRequest for Key Drawer
  const keyDrawerFetchSource = useMemo<FetchModelsPreviewRequest | undefined>(() => {
    if (!targetUpstreamForKey) return undefined;
    return {
      upstreamId: targetUpstreamForKey.id,
      keyId: editingKey?.id,
      protocol: targetUpstreamForKey.protocol,
      baseUrl: targetUpstreamForKey.baseUrl,
      secret: keyForm.secret.trim() || undefined,
    };
  }, [editingKey?.id, keyForm.secret, targetUpstreamForKey]);

  const buildKeyColumns = (upstream: UpstreamView) => [
    keyColumnHelper.accessor("name", {
      header: "密钥名称 / 前缀",
      cell: (info) => {
        const row = info.row.original;
        const probe = probeResults[row.id];
        return (
          <div className="flex flex-col gap-0.5">
            <div className="flex items-center gap-1.5">
              <span className="whitespace-nowrap font-medium text-foreground">{row.name}</span>
              {row.managedSource === "new_api" && (
                <Chip size="sm" variant="soft" color="accent">
                  受管
                </Chip>
              )}
            </div>
            <code className="w-fit whitespace-nowrap rounded bg-default/70 px-1.5 py-0.5 font-mono text-[11px] text-muted">
              {row.secretHint}
            </code>
            {probe && (
              <div className="flex items-center gap-1.5 text-[11px]">
                <Chip
                  size="sm"
                  variant="soft"
                  color={probe.ok ? "success" : "danger"}
                >
                  拨测 {probe.ok ? "通过" : `异常 ${probe.statusCode}`} ·{" "}
                  {formatMs(probe.latencyMs)}
                </Chip>
              </div>
            )}
          </div>
        );
      },
    }),
    keyColumnHelper.accessor("enabled", {
      header: "启停",
      enableSorting: false,
      cell: (info) => {
        const row = info.row.original;
        return (
          <Switch
            size="sm"
            aria-label={`启用密钥 ${row.name}`}
            isSelected={row.enabled}
            onChange={(enabled) => toggleKeyEnabledMutation.mutate({ key: row, enabled })}
          >
            <Switch.Control>
              <Switch.Thumb />
            </Switch.Control>
          </Switch>
        );
      },
    }),
    keyColumnHelper.accessor("balanceSnapshot", {
      header: "余额",
      enableSorting: false,
      cell: (info) => {
        const row = info.row.original;
        return (
          <BalanceBadge
            compact
            snapshot={row.balanceSnapshot}
            targetName={row.name}
            isChecking={
              checkKeyBalanceMutation.isPending &&
              checkKeyBalanceMutation.variables === row.id
            }
            onRefresh={() => checkKeyBalanceMutation.mutate(row.id)}
          />
        );
      },
    }),
    keyColumnHelper.accessor("groupIds", {
      header: "所属分组",
      enableSorting: false,
      cell: (info) => {
        const row = info.row.original;
        const explicitGroupIds = row.groupIds ?? [];
        if (explicitGroupIds.length === 0) {
          return (
            <Chip size="sm" variant="soft" color="default">
              跟随渠道
            </Chip>
          );
        }
        return (
          <div className="flex flex-wrap items-center gap-1">
            {explicitGroupIds.map((gid) => (
              <Chip key={gid} size="sm" variant="primary" color="accent">
                {groupNameMap.get(gid) ?? gid}
              </Chip>
            ))}
          </div>
        );
      },
    }),
    keyColumnHelper.accessor("healthScore", {
      header: "健康状态",
      cell: (info) => {
        const row = info.row.original;
        const blocked = row.blockedModels ?? [];
        const pct = Math.max(
          0,
          Math.min(100, row.healthScore <= 1 ? row.healthScore * 100 : row.healthScore),
        );
        return (
          <div className="flex min-w-[92px] flex-col gap-1">
            <div className="flex items-center justify-between gap-1.5">
              <HealthTierChip tier={row.tier} />
              <span className="font-mono text-xs tabular-nums">{pct.toFixed(0)}</span>
            </div>
            <Meter
              aria-label={`${row.name} 健康分`}
              value={pct}
              size="sm"
              color={
                row.tier === "healthy"
                  ? "success"
                  : row.tier === "banned"
                    ? "danger"
                    : "warning"
              }
            >
              <Meter.Track>
                <Meter.Fill />
              </Meter.Track>
            </Meter>
            {(row.cooldownRemainingSec > 0 || row.outlierEjected || blocked.length > 0) && (
              <div className="flex flex-wrap items-center gap-1 pt-0.5">
                {row.cooldownRemainingSec > 0 && (
                  <Chip size="sm" variant="soft" color="warning" className="font-mono">
                    冷却 {formatDurationSec(row.cooldownRemainingSec)}
                  </Chip>
                )}
                {row.outlierEjected && (
                  <Chip size="sm" variant="soft" color="danger">
                    离群隔离
                  </Chip>
                )}
                {blocked.map((m) => (
                  <Chip key={m} size="sm" variant="soft" color="danger">
                    局部×{m}
                  </Chip>
                ))}
              </div>
            )}
          </div>
        );
      },
    }),
    keyColumnHelper.accessor("estTtftMs", {
      header: "延迟 / 失败",
      cell: (info) => {
        const row = info.row.original;
        return (
          <div className="flex flex-col text-xs tabular-nums whitespace-nowrap">
            <span className="font-mono text-foreground">{formatMs(row.estTtftMs)}</span>
            <span className="text-muted">失败 {formatRatioPct(row.estFailureRate, 2)}</span>
          </div>
        );
      },
    }),
    keyColumnHelper.accessor("activeInflight", {
      header: "并发 / 限流",
      cell: (info) => {
        const row = info.row.original;
        const rpm = row.currentRpm ?? 0;
        const tpm = row.currentTpm ?? 0;
        const queued = row.queuedWaiters ?? 0;
        return (
          <div className="flex flex-col gap-0.5 font-mono text-xs tabular-nums whitespace-nowrap">
            <div className="flex items-center gap-1">
              <span className="text-foreground">
                {row.activeInflight}/{row.effectiveLimit}
              </span>
              <span className="text-[11px] text-muted">(限 {row.maxConcurrency})</span>
              {queued > 0 && (
                <Chip size="sm" variant="soft" color="warning">
                  排 {queued}
                </Chip>
              )}
            </div>
            <span className="text-[11px] text-muted">
              RPM {rpm}
              {row.rpmLimit > 0 ? `/${row.rpmLimit}` : ""}
              {(row.tpmLimit > 0 || tpm > 0) && (
                <>
                  {" · TPM "}
                  {formatCompactNumber(tpm)}
                  {row.tpmLimit > 0 ? `/${formatCompactNumber(row.tpmLimit)}` : ""}
                </>
              )}
            </span>
          </div>
        );
      },
    }),
    keyColumnHelper.accessor("effectiveCostMultiplier", {
      header: "有效倍率 / 权重",
      cell: (info) => {
        const row = info.row.original;
        const upstreamCoef = upstream.costMultiplier > 0 ? upstream.costMultiplier : 1;
        const groupMult = row.groupMultiplier > 0 ? row.groupMultiplier : 1;
        const effCost =
          row.effectiveCostMultiplier > 0
            ? row.effectiveCostMultiplier
            : upstreamCoef * groupMult;
        const prio = row.priorityOverride ?? upstream.defaultPriority;
        const weight = row.weightOverride ?? upstream.defaultWeight;
        const ratioSourceText = formatRatioSourceLabel(row.ratioSource);
        return (
          <div className="flex flex-col text-xs tabular-nums whitespace-nowrap">
            <div className="flex items-center gap-1.5">
              <span className="font-mono font-medium text-foreground">
                ×{formatMultiplierCompact(effCost)}
              </span>
              {upstreamCoef !== 1 && (
                <span className="font-mono text-[11px] text-muted">
                  ({formatMultiplierCompact(upstreamCoef)}×{formatMultiplierCompact(groupMult)})
                </span>
              )}
              {row.upstreamGroup && (
                <span className="text-muted">· {row.upstreamGroup}</span>
              )}
            </div>
            <span className="text-muted">
              P{prio} · W{weight}
              {ratioSourceText ? ` · ${ratioSourceText}` : ""}
            </span>
          </div>
        );
      },
    }),
    keyColumnHelper.display({
      id: "actions",
      header: "操作",
      cell: (info) => {
        const row = info.row.original;
        const isSyncingThisKey =
          syncSingleKeyRatioMutation.isPending &&
          syncSingleKeyRatioMutation.variables?.keyId === row.id;
        return (
          <div className="flex items-center gap-0.5">
            <Tooltip delay={250}>
              <Button
                isIconOnly
                size="sm"
                variant="ghost"
                aria-label={`同步倍率 ${row.name}`}
                isPending={isSyncingThisKey}
                onPress={() =>
                  syncSingleKeyRatioMutation.mutate({
                    keyId: row.id,
                    keyName: row.name,
                  })
                }
              >
                <CircleDollar className="size-3.5" />
              </Button>
              <Tooltip.Content>同步倍率</Tooltip.Content>
            </Tooltip>

            <Tooltip delay={250}>
              <Button
                isIconOnly
                size="sm"
                variant="ghost"
                aria-label={`在线拨测 ${row.name}`}
                isPending={
                  probeKeyMutation.isPending &&
                  probeKeyMutation.variables?.keyId === row.id
                }
                onPress={() =>
                  probeKeyMutation.mutate({
                    keyId: row.id,
                    model: upstream.probeModel || undefined,
                  })
                }
              >
                <Play className="size-3.5" />
              </Button>
              <Tooltip.Content>连通性测试</Tooltip.Content>
            </Tooltip>

            <Tooltip delay={250}>
              <Button
                isIconOnly
                size="sm"
                variant="ghost"
                aria-label={`重置 ${row.name} 健康状态`}
                isPending={
                  resetKeyHealthMutation.isPending &&
                  resetKeyHealthMutation.variables === row.id
                }
                onPress={() => resetKeyHealthMutation.mutate(row.id)}
              >
                <ArrowsRotateRight className="size-3.5" />
              </Button>
              <Tooltip.Content>重置冷却状态</Tooltip.Content>
            </Tooltip>

            <Tooltip delay={250}>
              <Button
                isIconOnly
                size="sm"
                variant="ghost"
                aria-label={`编辑密钥 ${row.name}`}
                onPress={() => openEditKey(upstream, row)}
              >
                <Pencil className="size-3.5" />
              </Button>
              <Tooltip.Content>编辑密钥</Tooltip.Content>
            </Tooltip>

            <Tooltip delay={250}>
              <Button
                isIconOnly
                size="sm"
                variant="ghost"
                aria-label={`删除密钥 ${row.name}`}
                onPress={() =>
                  setDeleteTarget({ kind: "key", id: row.id, name: row.name })
                }
              >
                <TrashBin className="size-3.5 text-danger" />
              </Button>
              <Tooltip.Content>删除密钥</Tooltip.Content>
            </Tooltip>
          </div>
        );
      },
    }),
  ];

  return (
    <div className="flex flex-col gap-5">
      {/* Header */}
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h1 className="text-xl font-semibold tracking-tight text-foreground">
            上游渠道
          </h1>
          <p className="mt-0.5 text-sm text-muted">
            管理多协议上游供应商与密钥池，支持单密钥多分组绑定、New-API 分组倍率同步与批量健康治理
          </p>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <Button
            variant="secondary"
            isPending={checkAllBalancesMutation.isPending}
            onPress={() => checkAllBalancesMutation.mutate()}
          >
            <Wallet className="size-4" />
            全部检测余额
          </Button>
          <Button variant="secondary" onPress={() => setErrorRulesOpen(true)}>
            <Shield className="size-4" />
            错误治理规则
          </Button>
          <Button variant="primary" onPress={openCreateUpstream}>
            <Plus className="size-4" />
            添加渠道
          </Button>
        </div>
      </div>

      {/* Filter Bar */}
      <div className="flex flex-wrap items-center justify-between gap-3">
        <SegmentedTabs
          ariaLabel="按协议筛选供应商"
          items={[
            { id: "all", label: "全部协议" },
            ...PROTOCOL_OPTIONS.map((proto) => ({
              id: proto,
              label: PROTOCOL_META[proto].short,
            })),
          ]}
          value={protocolFilter}
          onChange={setProtocolFilter}
        />

        <div className="flex w-full flex-wrap items-center gap-2.5 sm:w-auto">
          <Select
            aria-label="按路由分组筛选"
            className="w-full sm:w-[200px]"
            value={groupFilter}
            onChange={(v) => setGroupFilter(v ? String(v) : "all")}
          >
            <Select.Trigger>
              <Select.Value />
              <Select.Indicator />
            </Select.Trigger>
            <Select.Popover>
              <ListBox className="max-h-72 overflow-y-auto">
                <ListBox.Item id="all" textValue="全部路由分组">
                  全部路由分组
                  <ListBox.ItemIndicator />
                </ListBox.Item>
                {groups.map((g) => {
                  const label = formatGroupDisplayLabel(g.name, g.slug);
                  return (
                    <ListBox.Item key={g.id} id={g.id} textValue={label}>
                      {label}
                      <ListBox.ItemIndicator />
                    </ListBox.Item>
                  );
                })}
              </ListBox>
            </Select.Popover>
          </Select>

          <SearchField
            aria-label="搜索供应商或密钥"
            value={search}
            onChange={setSearch}
            className="w-full sm:w-[260px]"
          >
            <SearchField.Group>
              <SearchField.SearchIcon />
              <SearchField.Input placeholder="按名称、地址或密钥搜索…" />
              <SearchField.ClearButton />
            </SearchField.Group>
          </SearchField>
        </div>
      </div>

      {upstreamsQuery.isError && (
        <Alert status="danger">
          <Alert.Indicator />
          <Alert.Content>
            <Alert.Title>加载供应商列表失败</Alert.Title>
            <Alert.Description>
              {(upstreamsQuery.error as Error).message}
            </Alert.Description>
          </Alert.Content>
        </Alert>
      )}

      {/* Upstream List */}
      {upstreamsQuery.isPending && !upstreamsQuery.data ? (
        <div className="flex flex-col gap-4">
          <Skeleton className="h-[180px] rounded-2xl" />
          <Skeleton className="h-[180px] rounded-2xl" />
        </div>
      ) : filteredUpstreams.length === 0 ? (
        <Card className="flex flex-col items-center justify-center gap-3 border border-dashed border-border bg-surface p-12 text-center">
          <div className="flex size-12 items-center justify-center rounded-2xl bg-default text-muted">
            <Server className="size-6" />
          </div>
          <div className="space-y-1">
            <p className="text-base font-medium text-foreground">暂无匹配的上游供应商</p>
            <p className="text-sm text-muted">
              创建 Anthropic、OpenAI 或 Gemini 供应商并录入上游密钥即可开始智能调度
            </p>
          </div>
          <Button variant="primary" size="sm" onPress={openCreateUpstream}>
            <Plus className="size-4" />
            添加第一个渠道
          </Button>
        </Card>
      ) : (
        <div className="flex flex-col gap-4">
          {filteredUpstreams.map((upstream) => {
            const isCollapsed = Boolean(collapsedMap[upstream.id]);
            const visibleKeys =
              groupFilter === "all"
                ? upstream.keys
                : upstream.keys.filter((k) =>
                    doesKeyMatchGroup(upstream.id, k, groupFilter),
                  );
            const enabledKeys = upstream.keys.filter((k) => k.enabled).length;
            const uType = upstream.upstreamType ?? "auto";

            return (
              <Card
                key={upstream.id}
                className="border border-border/80 bg-surface p-0 shadow-xs"
              >
                <div className="flex flex-wrap items-center justify-between gap-3 border-b border-border/60 px-5 py-4">
                  <div className="flex min-w-0 items-center gap-3">
                    <Button
                      isIconOnly
                      size="sm"
                      variant="ghost"
                      aria-label={isCollapsed ? "展开密钥池" : "折叠密钥池"}
                      onPress={() =>
                        setCollapsedMap((prev) => ({
                          ...prev,
                          [upstream.id]: !prev[upstream.id],
                        }))
                      }
                    >
                      {isCollapsed ? (
                        <ChevronRight className="size-4" />
                      ) : (
                        <ChevronDown className="size-4" />
                      )}
                    </Button>

                    <div className="min-w-0">
                      <div className="flex flex-wrap items-center gap-2">
                        <span className="truncate text-base font-semibold text-foreground">
                          {upstream.name}
                        </span>
                        <ProtocolChip protocol={upstream.protocol} />
                        {uType !== "auto" && (
                          <Chip size="sm" variant="soft" color="accent">
                            {UPSTREAM_TYPE_META[uType]?.short ?? uType}
                          </Chip>
                        )}
                        <Chip size="sm" variant="soft" color="default" className="tabular-nums">
                          {enabledKeys}/{upstream.keys.length} 密钥启用
                        </Chip>
                        <Chip size="sm" variant="soft" color="default" className="tabular-nums">
                          {(upstream.supportedModels ?? []).length} 模型
                        </Chip>
                        <BalanceBadge
                          snapshot={upstream.balanceSnapshot}
                          targetName={upstream.name}
                          isChecking={
                            checkUpstreamBalanceMutation.isPending &&
                            checkUpstreamBalanceMutation.variables === upstream.id
                          }
                          onRefresh={() => checkUpstreamBalanceMutation.mutate(upstream.id)}
                        />
                        {upstream.syncConfig?.autoSyncEnabled && (
                          <Chip size="sm" variant="soft" color="success">
                            定时同步已开启
                          </Chip>
                        )}
                        {!upstream.enabled && (
                          <Chip size="sm" variant="soft" color="warning">
                            已停用
                          </Chip>
                        )}
                      </div>
                      <div className="mt-1 flex flex-wrap items-center gap-x-4 gap-y-1 text-xs text-muted tabular-nums">
                        <span className="font-mono">{upstream.baseUrl}</span>
                        {upstream.costMultiplier !== 1 && (
                          <span className="font-mono font-medium text-accent">
                            渠道系数 ×{formatMultiplierCompact(upstream.costMultiplier)}
                          </span>
                        )}
                        <span>
                          默认 P{upstream.defaultPriority} / W{upstream.defaultWeight}
                        </span>
                        {upstream.probeModel && (
                          <span>拨测模型：{upstream.probeModel}</span>
                        )}
                        {upstream.syncConfig?.lastSyncedAt && (
                          <span>
                            上次同步：{formatDateTime(upstream.syncConfig.lastSyncedAt)}
                          </span>
                        )}
                      </div>
                    </div>
                  </div>

                  <div className="flex flex-wrap items-center gap-2">
                    <Button
                      size="sm"
                      variant="secondary"
                      onPress={() => openSyncModelsModal(upstream)}
                    >
                      <ArrowsRotateRight className="size-3.5" />
                      同步模型
                    </Button>

                    <Button
                      size="sm"
                      variant="secondary"
                      onPress={() => setNewApiSyncUpstream(upstream)}
                    >
                      <Layers className="size-3.5" />
                      同步分组与倍率
                    </Button>

                    <Button
                      size="sm"
                      variant="secondary"
                      isDisabled={upstream.keys.length === 0}
                      isPending={
                        syncUpstreamAllRatiosMutation.isPending &&
                        syncUpstreamAllRatiosMutation.variables === upstream.id
                      }
                      onPress={() => syncUpstreamAllRatiosMutation.mutate(upstream.id)}
                    >
                      <CircleDollar className="size-3.5" />
                      同步全部倍率
                    </Button>

                    <Button
                      size="sm"
                      variant="primary"
                      onPress={() => openCreateKey(upstream)}
                    >
                      <Plus className="size-3.5" />
                      添加密钥
                    </Button>

                    <Tooltip delay={250}>
                      <Button
                        isIconOnly
                        size="sm"
                        variant="ghost"
                        aria-label={`编辑供应商 ${upstream.name}`}
                        onPress={() => openEditUpstream(upstream)}
                      >
                        <Pencil className="size-4" />
                      </Button>
                      <Tooltip.Content>编辑渠道配置</Tooltip.Content>
                    </Tooltip>

                    <Tooltip delay={250}>
                      <Button
                        isIconOnly
                        size="sm"
                        variant="ghost"
                        aria-label={`删除供应商 ${upstream.name}`}
                        onPress={() =>
                          setDeleteTarget({
                            kind: "upstream",
                            id: upstream.id,
                            name: upstream.name,
                          })
                        }
                      >
                        <TrashBin className="size-4 text-danger" />
                      </Button>
                      <Tooltip.Content>删除渠道</Tooltip.Content>
                    </Tooltip>
                  </div>
                </div>

                {!isCollapsed && (
                  <div className="p-4">
                    <DataTable
                      ariaLabel={`${upstream.name} 密钥池`}
                      data={visibleKeys}
                      columns={buildKeyColumns(upstream)}
                      getRowId={(k) => k.id}
                      pageSize={8}
                      variant="secondary"
                      minWidthClassName="w-full"
                      selectable
                      emptyState={
                        groupFilter !== "all"
                          ? "该渠道下暂无归属于当前筛选路由分组的密钥"
                          : "该渠道尚未配置上游密钥，请点击右上角「添加密钥」或「同步分组与倍率」"
                      }
                      renderBatchActions={(selected, clear) => {
                        const selectedIds = selected.map((k) => k.id);
                        return (
                          <div className="flex flex-wrap items-center gap-1.5">
                            <Button
                              size="sm"
                              variant="primary"
                              onPress={() =>
                                setBatchGroupsModalState({
                                  keyIds: selectedIds,
                                  selectedGroupIds: [],
                                  clearTableSelection: clear,
                                })
                              }
                            >
                              <Layers className="size-3.5" />
                              批量设分组
                            </Button>

                            <Button
                              size="sm"
                              variant="secondary"
                              isPending={batchKeysMutation.isPending}
                              onPress={async () => {
                                await batchKeysMutation.mutateAsync({
                                  keyIds: selectedIds,
                                  action: "sync_ratios",
                                });
                                clear();
                              }}
                            >
                              <CircleDollar className="size-3.5" />
                              批量同步倍率
                            </Button>

                            <Button
                              size="sm"
                              variant="secondary"
                              isPending={batchKeysMutation.isPending}
                              onPress={async () => {
                                await batchKeysMutation.mutateAsync({
                                  keyIds: selectedIds,
                                  action: "reset_health",
                                });
                                clear();
                              }}
                            >
                              <ArrowsRotateRight className="size-3.5" />
                              批量重置健康
                            </Button>

                            <Button
                              size="sm"
                              variant="tertiary"
                              isPending={batchKeysMutation.isPending}
                              onPress={async () => {
                                await batchKeysMutation.mutateAsync({
                                  keyIds: selectedIds,
                                  action: "enable",
                                });
                                clear();
                              }}
                            >
                              批量启用
                            </Button>

                            <Button
                              size="sm"
                              variant="tertiary"
                              isPending={batchKeysMutation.isPending}
                              onPress={async () => {
                                await batchKeysMutation.mutateAsync({
                                  keyIds: selectedIds,
                                  action: "disable",
                                });
                                clear();
                              }}
                            >
                              批量停用
                            </Button>
                          </div>
                        );
                      }}
                    />
                  </div>
                )}
              </Card>
            );
          })}
        </div>
      )}

      {/* Upstream Create/Edit Drawer */}
      <Drawer.Backdrop
        isOpen={upstreamDrawerOpen}
        onOpenChange={(open) => {
          if (!open) {
            unsavedGuard.confirmOrRun(() => setUpstreamDrawerOpen(false));
          } else {
            setUpstreamDrawerOpen(true);
          }
        }}
        variant="blur"
      >
        <Drawer.Content placement="right">
          <Drawer.Dialog className="drawer-dialog drawer-dialog--lg">
            <Drawer.CloseTrigger />
            <Drawer.Header>
              <Drawer.Heading>
                {editingUpstream ? `编辑上游渠道 · ${editingUpstream.name}` : "新建上游渠道"}
              </Drawer.Heading>
            </Drawer.Header>
            <Drawer.Body className="flex flex-col gap-4 py-2">
              {upstreamFormError && (
                <Alert status="danger">
                  <Alert.Indicator />
                  <Alert.Content>
                    <Alert.Title>提交校验失败</Alert.Title>
                    <Alert.Description>{upstreamFormError}</Alert.Description>
                  </Alert.Content>
                </Alert>
              )}

              <div className="grid grid-cols-1 gap-4 sm:grid-cols-3">
                <TextField
                  fullWidth
                  isRequired
                  value={upstreamForm.name}
                  onChange={(name) => setUpstreamForm((p) => ({ ...p, name }))}
                >
                  <Label>渠道名称</Label>
                  <Input placeholder="例如：Anthropic 主通道" />
                </TextField>

                <Select
                  fullWidth
                  value={upstreamForm.protocol}
                  onChange={(val) => {
                    if (val) {
                      setUpstreamForm((p) => ({ ...p, protocol: String(val) as Protocol }));
                    }
                  }}
                >
                  <Label>上游协议</Label>
                  <Select.Trigger>
                    <Select.Value />
                    <Select.Indicator />
                  </Select.Trigger>
                  <Select.Popover>
                    <ListBox>
                      {PROTOCOL_OPTIONS.map((proto) => (
                        <ListBox.Item
                          key={proto}
                          id={proto}
                          textValue={PROTOCOL_META[proto].label}
                        >
                          {PROTOCOL_META[proto].label}
                          <ListBox.ItemIndicator />
                        </ListBox.Item>
                      ))}
                    </ListBox>
                  </Select.Popover>
                </Select>

                <Select
                  fullWidth
                  value={upstreamForm.upstreamType}
                  onChange={(val) => {
                    if (val) {
                      const nextType = String(val) as UpstreamType;
                      setUpstreamForm((p) => ({ ...p, upstreamType: nextType }));
                      if (nextType === "new_api") {
                        setNewApiSectionOpen(true);
                      }
                    }
                  }}
                >
                  <Label>站点类型</Label>
                  <Select.Trigger>
                    <Select.Value />
                    <Select.Indicator />
                  </Select.Trigger>
                  <Select.Popover>
                    <ListBox>
                      {UPSTREAM_TYPE_OPTIONS.map((ut) => (
                        <ListBox.Item
                          key={ut}
                          id={ut}
                          textValue={UPSTREAM_TYPE_META[ut].label}
                        >
                          {UPSTREAM_TYPE_META[ut].label}
                          <ListBox.ItemIndicator />
                        </ListBox.Item>
                      ))}
                    </ListBox>
                  </Select.Popover>
                </Select>
              </div>

              <TextField
                fullWidth
                isRequired
                value={upstreamForm.baseUrl}
                onChange={(baseUrl) => setUpstreamForm((p) => ({ ...p, baseUrl }))}
              >
                <Label>上游服务地址 (Base URL)</Label>
                <Input placeholder="https://api.openai.com" />
              </TextField>

              <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
                <TextField
                  fullWidth
                  value={upstreamForm.proxyUrl}
                  onChange={(proxyUrl) => setUpstreamForm((p) => ({ ...p, proxyUrl }))}
                >
                  <Label>代理地址（可选）</Label>
                  <Input placeholder="http://127.0.0.1:7890" />
                </TextField>

                <TextField
                  fullWidth
                  value={upstreamForm.authHeader}
                  onChange={(authHeader) => setUpstreamForm((p) => ({ ...p, authHeader }))}
                >
                  <Label>自定义鉴权头（可选）</Label>
                  <Input placeholder="默认按协议自动选择" />
                </TextField>
              </div>

              <div className="grid grid-cols-1 gap-4 sm:grid-cols-3">
                <NumberField
                  fullWidth
                  minValue={0.0001}
                  maxValue={1000}
                  formatOptions={{ maximumFractionDigits: 6 }}
                  value={upstreamForm.costMultiplier}
                  onChange={(v) =>
                    setUpstreamForm((p) => ({
                      ...p,
                      costMultiplier: v && v > 0 ? v : 1,
                    }))
                  }
                >
                  <Label>渠道成本系数（充值折扣）</Label>
                  <NumberField.Group>
                    <NumberField.DecrementButton />
                    <NumberField.Input />
                    <NumberField.IncrementButton />
                  </NumberField.Group>
                  <Description className="text-xs">
                    渠道级统一系数（5 折填 0.5、0.14 折填 0.14，默认 1.0）；同步倍率不覆盖此项
                  </Description>
                </NumberField>

                <NumberField
                  fullWidth
                  minValue={0}
                  maxValue={10000}
                  step={10}
                  value={upstreamForm.defaultPriority}
                  onChange={(v) =>
                    setUpstreamForm((p) => ({ ...p, defaultPriority: v ?? 100 }))
                  }
                >
                  <Label>默认优先级</Label>
                  <NumberField.Group>
                    <NumberField.DecrementButton />
                    <NumberField.Input />
                    <NumberField.IncrementButton />
                  </NumberField.Group>
                </NumberField>

                <NumberField
                  fullWidth
                  minValue={1}
                  maxValue={10000}
                  step={1}
                  value={upstreamForm.defaultWeight}
                  onChange={(v) =>
                    setUpstreamForm((p) => ({ ...p, defaultWeight: v ?? 100 }))
                  }
                >
                  <Label>默认权重</Label>
                  <NumberField.Group>
                    <NumberField.DecrementButton />
                    <NumberField.Input />
                    <NumberField.IncrementButton />
                  </NumberField.Group>
                </NumberField>
              </div>

              <ModelPickerField
                label="可用模型"
                description="可直接从当前上游服务地址拉取候选模型并批量筛选勾选，绝不会自动覆盖您已勾选的模型"
                value={upstreamForm.supportedModels}
                onChange={(supportedModels) =>
                  setUpstreamForm((p) => ({ ...p, supportedModels }))
                }
                availableModels={
                  editingUpstream
                    ? Array.from(
                        new Set([
                          ...(editingUpstream.supportedModels ?? []),
                          ...allConfiguredModels,
                        ]),
                      )
                    : allConfiguredModels
                }
                fetchSource={upstreamDrawerFetchSource}
                allowProbeSecret={!editingUpstream || editingUpstream.keys.length === 0}
                emptySelectionText="留空表示不限制可用模型（通配全部模型）"
              />

              {/* Collapsible New-API System Token & Auto-Sync Configuration */}
              <Disclosure
                isExpanded={newApiSectionOpen}
                onExpandedChange={setNewApiSectionOpen}
                className="rounded-2xl border border-border/80 bg-surface-secondary/40 px-4 py-3"
              >
                <Disclosure.Heading>
                  <Disclosure.Trigger className="flex w-full items-center justify-between gap-2 text-left text-sm font-semibold text-foreground">
                    <span className="flex flex-wrap items-center gap-2">
                      <span>New-API 系统令牌与自动同步配置（可选）</span>
                      {editingUpstream?.hasMgmtToken && !upstreamForm.clearMgmtToken && (
                        <Chip size="sm" variant="soft" color="success">
                          已存令牌 {editingUpstream.mgmtTokenHint}
                        </Chip>
                      )}
                    </span>
                    <Disclosure.Indicator />
                  </Disclosure.Trigger>
                </Disclosure.Heading>
                <Disclosure.Content>
                  <div className="mt-3 flex flex-col gap-3.5 border-t border-border/60 pt-3">
                    <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                      <TextField
                        fullWidth
                        value={upstreamForm.mgmtUserId}
                        onChange={(mgmtUserId) =>
                          setUpstreamForm((p) => ({ ...p, mgmtUserId }))
                        }
                      >
                        <Label>New-API 用户 ID</Label>
                        <Input placeholder="例如：1024" className="font-mono" />
                      </TextField>

                      <TextField
                        fullWidth
                        value={upstreamForm.mgmtToken}
                        onChange={(mgmtToken) =>
                          setUpstreamForm((p) => ({
                            ...p,
                            mgmtToken,
                            clearMgmtToken: mgmtToken ? false : p.clearMgmtToken,
                          }))
                        }
                      >
                        <Label>系统访问令牌</Label>
                        <Input
                          type="password"
                          placeholder={
                            editingUpstream?.hasMgmtToken && !upstreamForm.clearMgmtToken
                              ? `已保存令牌 (${editingUpstream.mgmtTokenHint || "***"})，留空直接复用`
                              : "输入系统访问令牌"
                          }
                        />
                        {editingUpstream?.hasMgmtToken && (
                          <Description className="text-xs">
                            {upstreamForm.clearMgmtToken
                              ? "保存后将清除已存储的系统访问令牌"
                              : `已保存令牌 (${editingUpstream.mgmtTokenHint || "***"})，留空保留现有令牌`}
                          </Description>
                        )}
                      </TextField>
                    </div>

                    {editingUpstream?.hasMgmtToken && (
                      <Switch
                        size="sm"
                        isSelected={upstreamForm.clearMgmtToken}
                        onChange={(clearMgmtToken) =>
                          setUpstreamForm((p) => ({ ...p, clearMgmtToken }))
                        }
                      >
                        <Switch.Control>
                          <Switch.Thumb />
                        </Switch.Control>
                        <Switch.Content>
                          <Label className="text-xs">清除已保存的系统访问令牌</Label>
                        </Switch.Content>
                      </Switch>
                    )}

                    <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                      <Switch
                        size="sm"
                        isSelected={upstreamForm.autoSyncEnabled}
                        onChange={(autoSyncEnabled) =>
                          setUpstreamForm((p) => ({ ...p, autoSyncEnabled }))
                        }
                      >
                        <Switch.Control>
                          <Switch.Thumb />
                        </Switch.Control>
                        <Switch.Content>
                          <Label className="text-xs">开启定时自动同步</Label>
                          <Description className="text-xs">
                            后台定期同步分组倍率、模型列表与受管密钥
                          </Description>
                        </Switch.Content>
                      </Switch>

                      <NumberField
                        fullWidth
                        minValue={5}
                        maxValue={1440}
                        step={5}
                        isDisabled={!upstreamForm.autoSyncEnabled}
                        value={upstreamForm.intervalMinutes}
                        onChange={(v) =>
                          setUpstreamForm((p) => ({ ...p, intervalMinutes: v ?? 60 }))
                        }
                      >
                        <Label className="text-xs">自动同步周期（分钟）</Label>
                        <NumberField.Group>
                          <NumberField.DecrementButton />
                          <NumberField.Input />
                          <NumberField.IncrementButton />
                        </NumberField.Group>
                      </NumberField>
                    </div>
                  </div>
                </Disclosure.Content>
              </Disclosure>

              <Disclosure
                isExpanded={balanceSectionOpen}
                onExpandedChange={setBalanceSectionOpen}
                className="rounded-2xl border border-border/80 bg-surface-secondary/40 px-4 py-3"
              >
                <Disclosure.Heading>
                  <Disclosure.Trigger className="flex w-full items-center justify-between gap-2 text-left text-sm font-semibold text-foreground">
                    <span className="flex flex-wrap items-center gap-2">
                      <span>余额检测与自动告警（可选）</span>
                      {upstreamForm.balAutoCheckEnabled && (
                        <Chip size="sm" variant="soft" color="accent">
                          每 {upstreamForm.balIntervalMinutes}m 自动巡检
                        </Chip>
                      )}
                      {upstreamForm.balCustomEnabled && (
                        <Chip size="sm" variant="soft" color="success">
                          自定义 HTTP 适配
                        </Chip>
                      )}
                    </span>
                    <Disclosure.Indicator />
                  </Disclosure.Trigger>
                </Disclosure.Heading>
                <Disclosure.Content>
                  <div className="mt-3 flex flex-col gap-3.5 border-t border-border/60 pt-3">
                    <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                      <Switch
                        size="sm"
                        isSelected={upstreamForm.balAutoCheckEnabled}
                        onChange={(balAutoCheckEnabled) =>
                          setUpstreamForm((p) => ({ ...p, balAutoCheckEnabled }))
                        }
                      >
                        <Switch.Control>
                          <Switch.Thumb />
                        </Switch.Control>
                        <Switch.Content>
                          <Label className="text-xs">启用定时余额巡检</Label>
                          <Description className="text-xs">
                            按周期自动刷新渠道与密钥余额并触发告警规则
                          </Description>
                        </Switch.Content>
                      </Switch>

                      <NumberField
                        fullWidth
                        minValue={5}
                        maxValue={1440}
                        step={5}
                        isDisabled={!upstreamForm.balAutoCheckEnabled}
                        value={upstreamForm.balIntervalMinutes}
                        onChange={(v) =>
                          setUpstreamForm((p) => ({
                            ...p,
                            balIntervalMinutes: v ?? 60,
                          }))
                        }
                      >
                        <Label className="text-xs">巡检周期（分钟）</Label>
                        <NumberField.Group>
                          <NumberField.DecrementButton />
                          <NumberField.Input />
                          <NumberField.IncrementButton />
                        </NumberField.Group>
                      </NumberField>
                    </div>

                    <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                      <NumberField
                        fullWidth
                        minValue={0}
                        step={1}
                        formatOptions={{ maximumFractionDigits: 2 }}
                        value={upstreamForm.balLowThreshold}
                        onChange={(v) =>
                          setUpstreamForm((p) => ({
                            ...p,
                            balLowThreshold: v != null && v >= 0 ? v : 5,
                          }))
                        }
                      >
                        <Label className="text-xs">低余额告警阈值（原币种）</Label>
                        <NumberField.Group>
                          <NumberField.DecrementButton />
                          <NumberField.Input />
                          <NumberField.IncrementButton />
                        </NumberField.Group>
                      </NumberField>

                      <Switch
                        size="sm"
                        isSelected={upstreamForm.balAutoDisableOnEmpty}
                        onChange={(balAutoDisableOnEmpty) =>
                          setUpstreamForm((p) => ({ ...p, balAutoDisableOnEmpty }))
                        }
                      >
                        <Switch.Control>
                          <Switch.Thumb />
                        </Switch.Control>
                        <Switch.Content>
                          <Label className="text-xs">耗尽自动禁用密钥</Label>
                          <Description className="text-xs">
                            仅在确认有限额度 &le; 0 时自动禁用，不限额或接口报错绝不会误禁
                          </Description>
                        </Switch.Content>
                      </Switch>
                    </div>

                    <Switch
                      size="sm"
                      isSelected={upstreamForm.balCustomEnabled}
                      onChange={(balCustomEnabled) =>
                        setUpstreamForm((p) => ({ ...p, balCustomEnabled }))
                      }
                    >
                      <Switch.Control>
                        <Switch.Thumb />
                      </Switch.Control>
                      <Switch.Content>
                        <Label className="text-xs">启用自定义 HTTP 余额适配器</Label>
                        <Description className="text-xs">
                          针对非标站点或自有中转（支持 {"{{apiKey}}"} 与 {"{{baseUrl}}"} 占位符）
                        </Description>
                      </Switch.Content>
                    </Switch>

                    {upstreamForm.balCustomEnabled && (
                      <div className="space-y-3 rounded-xl border border-border/60 bg-background/60 p-3">
                        <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
                          <Select
                            fullWidth
                            value={upstreamForm.balCustomMethod}
                            onChange={(v) =>
                              setUpstreamForm((p) => ({
                                ...p,
                                balCustomMethod: v ? String(v) : "GET",
                              }))
                            }
                          >
                            <Label className="text-xs">HTTP 方法</Label>
                            <Select.Trigger>
                              <Select.Value />
                              <Select.Indicator />
                            </Select.Trigger>
                            <Select.Popover>
                              <ListBox>
                                <ListBox.Item id="GET" textValue="GET">
                                  GET
                                  <ListBox.ItemIndicator />
                                </ListBox.Item>
                                <ListBox.Item id="POST" textValue="POST">
                                  POST
                                  <ListBox.ItemIndicator />
                                </ListBox.Item>
                              </ListBox>
                            </Select.Popover>
                          </Select>

                          <TextField
                            fullWidth
                            className="sm:col-span-2"
                            value={upstreamForm.balCustomUrl}
                            onChange={(balCustomUrl) =>
                              setUpstreamForm((p) => ({ ...p, balCustomUrl }))
                            }
                          >
                            <Label className="text-xs">查询 URL</Label>
                            <Input
                              placeholder="https://example.com/api/balance?key={{apiKey}}"
                              className="font-mono text-xs"
                            />
                          </TextField>
                        </div>

                        <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
                          <TextField
                            fullWidth
                            value={upstreamForm.balCustomJsonPath}
                            onChange={(balCustomJsonPath) =>
                              setUpstreamForm((p) => ({ ...p, balCustomJsonPath }))
                            }
                          >
                            <Label className="text-xs">余额 JSONPath</Label>
                            <Input
                              placeholder="data.remaining"
                              className="font-mono text-xs"
                            />
                          </TextField>

                          <NumberField
                            fullWidth
                            minValue={0.0001}
                            step={1}
                            formatOptions={{ maximumFractionDigits: 4 }}
                            value={upstreamForm.balCustomDivisor}
                            onChange={(v) =>
                              setUpstreamForm((p) => ({
                                ...p,
                                balCustomDivisor: v && v > 0 ? v : 1,
                              }))
                            }
                          >
                            <Label className="text-xs">换算除数</Label>
                            <NumberField.Group>
                              <NumberField.DecrementButton />
                              <NumberField.Input />
                              <NumberField.IncrementButton />
                            </NumberField.Group>
                          </NumberField>

                          <TextField
                            fullWidth
                            value={upstreamForm.balCustomCurrency}
                            onChange={(balCustomCurrency) =>
                              setUpstreamForm((p) => ({ ...p, balCustomCurrency }))
                            }
                          >
                            <Label className="text-xs">显示币种 / 单位</Label>
                            <Input placeholder="USD / CNY / PTS" className="font-mono text-xs" />
                          </TextField>
                        </div>

                        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                          <TextField
                            fullWidth
                            value={upstreamForm.balCustomLimitJsonPath}
                            onChange={(balCustomLimitJsonPath) =>
                              setUpstreamForm((p) => ({
                                ...p,
                                balCustomLimitJsonPath,
                              }))
                            }
                          >
                            <Label className="text-xs">总额度路径（可选，无直接余量时用）</Label>
                            <Input
                              placeholder="data.limit"
                              className="font-mono text-xs"
                            />
                          </TextField>

                          <TextField
                            fullWidth
                            value={upstreamForm.balCustomUsedJsonPath}
                            onChange={(balCustomUsedJsonPath) =>
                              setUpstreamForm((p) => ({ ...p, balCustomUsedJsonPath }))
                            }
                          >
                            <Label className="text-xs">已用路径（可选）</Label>
                            <Input
                              placeholder="data.used"
                              className="font-mono text-xs"
                            />
                          </TextField>
                        </div>

                        <TextField
                          fullWidth
                          value={upstreamForm.balCustomHeadersJson}
                          onChange={(balCustomHeadersJson) =>
                            setUpstreamForm((p) => ({ ...p, balCustomHeadersJson }))
                          }
                        >
                          <Label className="text-xs">请求头 JSON</Label>
                          <TextArea
                            rows={2}
                            placeholder='{"Authorization": "Bearer {{apiKey}}"}'
                            className="font-mono text-xs"
                          />
                        </TextField>

                        {upstreamForm.balCustomMethod === "POST" && (
                          <TextField
                            fullWidth
                            value={upstreamForm.balCustomBody}
                            onChange={(balCustomBody) =>
                              setUpstreamForm((p) => ({ ...p, balCustomBody }))
                            }
                          >
                            <Label className="text-xs">POST 请求体</Label>
                            <TextArea
                              rows={2}
                              placeholder='{"key": "{{apiKey}}"}'
                              className="font-mono text-xs"
                            />
                          </TextField>
                        )}
                      </div>
                    )}
                  </div>
                </Disclosure.Content>
              </Disclosure>

              <TextField
                fullWidth
                value={upstreamForm.probeModel}
                onChange={(probeModel) => setUpstreamForm((p) => ({ ...p, probeModel }))}
              >
                <Label>主动拨测模型（可选）</Label>
                <Input placeholder="例如：claude-3-5-haiku-latest 或 gpt-4o-mini" />
              </TextField>

              <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
                <TextField
                  fullWidth
                  value={upstreamForm.modelAliasesJson}
                  onChange={(modelAliasesJson) =>
                    setUpstreamForm((p) => ({ ...p, modelAliasesJson }))
                  }
                >
                  <Label>模型别名映射（JSON）</Label>
                  <TextArea rows={2} className="font-mono text-xs" />
                  <Description>
                    示例：{`{"claude-sonnet-4": "claude-sonnet-4-20250514"}`}
                  </Description>
                </TextField>

                <TextField
                  fullWidth
                  value={upstreamForm.extraHeadersJson}
                  onChange={(extraHeadersJson) =>
                    setUpstreamForm((p) => ({ ...p, extraHeadersJson }))
                  }
                >
                  <Label>附加请求头（JSON）</Label>
                  <TextArea rows={2} className="font-mono text-xs" />
                </TextField>
              </div>

              {/* Collapsible Advanced Overrides & Capability Exclusion */}
              <Disclosure
                isExpanded={advancedOverridesOpen}
                onExpandedChange={setAdvancedOverridesOpen}
                className="rounded-2xl border border-border/80 bg-surface-secondary/40 px-4 py-3"
              >
                <Disclosure.Heading>
                  <Disclosure.Trigger className="flex w-full items-center justify-between gap-2 text-left text-sm font-semibold text-foreground">
                    <span className="flex flex-wrap items-center gap-2">
                      <span>请求参数与请求头覆写 · 不支持的模型特性（高级）</span>
                      {upstreamForm.disabledCapabilities.length > 0 && (
                        <Chip size="sm" variant="soft" color="danger">
                          已屏蔽 {upstreamForm.disabledCapabilities.length} 项特性
                        </Chip>
                      )}
                    </span>
                    <Disclosure.Indicator />
                  </Disclosure.Trigger>
                </Disclosure.Heading>
                <Disclosure.Content>
                  <div className="mt-3 flex flex-col gap-4 border-t border-border/60 pt-3">
                    <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                      <TextField
                        fullWidth
                        value={upstreamForm.paramOverridesJson}
                        onChange={(paramOverridesJson) =>
                          setUpstreamForm((p) => ({ ...p, paramOverridesJson }))
                        }
                      >
                        <Label className="text-xs">请求参数覆写（paramOverrides JSON）</Label>
                        <TextArea rows={3} className="font-mono text-xs" />
                        <Description className="text-[11px]">
                          转发前合并覆盖顶层请求体字段，例如 {`{"temperature": 0.7}`}
                        </Description>
                      </TextField>

                      <TextField
                        fullWidth
                        value={upstreamForm.headerOverridesJson}
                        onChange={(headerOverridesJson) =>
                          setUpstreamForm((p) => ({ ...p, headerOverridesJson }))
                        }
                      >
                        <Label className="text-xs">请求头覆写（headerOverrides JSON）</Label>
                        <TextArea rows={3} className="font-mono text-xs" />
                        <Description className="text-[11px]">
                          强制覆写向上游发送的 HTTP 请求头键值对
                        </Description>
                      </TextField>
                    </div>

                    <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                      <TextField
                        fullWidth
                        value={upstreamForm.paramDeletesText}
                        onChange={(paramDeletesText) =>
                          setUpstreamForm((p) => ({ ...p, paramDeletesText }))
                        }
                      >
                        <Label className="text-xs">删除请求参数键（逗号分隔）</Label>
                        <Input
                          placeholder="例如：user, metadata, service_tier"
                          className="font-mono text-xs"
                        />
                      </TextField>

                      <TextField
                        fullWidth
                        value={upstreamForm.headerDeletesText}
                        onChange={(headerDeletesText) =>
                          setUpstreamForm((p) => ({ ...p, headerDeletesText }))
                        }
                      >
                        <Label className="text-xs">删除请求头（逗号分隔）</Label>
                        <Input
                          placeholder="例如：x-stainless-os, anthropic-beta"
                          className="font-mono text-xs"
                        />
                      </TextField>
                    </div>

                    <CapabilityToggleGroup
                      label="不支持的模型特性"
                      description="勾选该渠道不支持的特性；当请求携带对应特性需求时，调度器将自动避开此渠道"
                      value={upstreamForm.disabledCapabilities}
                      onChange={(disabledCapabilities) =>
                        setUpstreamForm((p) => ({ ...p, disabledCapabilities }))
                      }
                      tone="danger"
                    />
                  </div>
                </Disclosure.Content>
              </Disclosure>

              <Switch
                isSelected={upstreamForm.enabled}
                onChange={(enabled) => setUpstreamForm((p) => ({ ...p, enabled }))}
              >
                <Switch.Control>
                  <Switch.Thumb />
                </Switch.Control>
                <Switch.Content>
                  <Label>启用该渠道</Label>
                  <Description>关闭后旗下所有密钥将不参与在线选路</Description>
                </Switch.Content>
              </Switch>
            </Drawer.Body>
            <Drawer.Footer className="flex-col items-stretch gap-2.5">
              <UnsavedChangesBar
                variant="inline"
                isDirty={isUpstreamDirty}
                isSaving={saveUpstreamMutation.isPending}
                message="当前渠道配置存在未保存修改"
                showActions={false}
                onDiscard={() => {
                  setUpstreamForm(
                    JSON.parse(upstreamBaselineJson) as UpstreamFormState,
                  );
                  setUpstreamFormError(null);
                }}
                onSave={handleSubmitUpstreamAsync}
              />
              <div className="flex justify-end gap-2">
                <Button
                  variant="tertiary"
                  onPress={() =>
                    unsavedGuard.confirmOrRun(() => setUpstreamDrawerOpen(false))
                  }
                >
                  取消
                </Button>
                <Button
                  variant="primary"
                  isPending={saveUpstreamMutation.isPending}
                  onPress={handleSubmitUpstream}
                >
                  {editingUpstream ? "保存修改" : "创建渠道"}
                </Button>
              </div>
            </Drawer.Footer>
          </Drawer.Dialog>
        </Drawer.Content>
      </Drawer.Backdrop>

      {/* Upstream Key Create/Edit Drawer */}
      <Drawer.Backdrop
        isOpen={keyDrawerOpen}
        onOpenChange={(open) => {
          if (!open) {
            unsavedGuard.confirmOrRun(() => setKeyDrawerOpen(false));
          } else {
            setKeyDrawerOpen(true);
          }
        }}
        variant="blur"
      >
        <Drawer.Content placement="right">
          <Drawer.Dialog className="drawer-dialog drawer-dialog--lg">
            <Drawer.CloseTrigger />
            <Drawer.Header>
              <Drawer.Heading>
                {editingKey
                  ? `编辑密钥 · ${editingKey.name}`
                  : `添加密钥 · ${targetUpstreamForKey?.name ?? ""}`}
              </Drawer.Heading>
            </Drawer.Header>
            <Drawer.Body className="flex flex-col gap-4 py-2">
              {keyFormError && (
                <Alert status="danger">
                  <Alert.Indicator />
                  <Alert.Content>
                    <Alert.Title>保存失败</Alert.Title>
                    <Alert.Description>{keyFormError}</Alert.Description>
                  </Alert.Content>
                </Alert>
              )}

              <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
                <TextField
                  fullWidth
                  isRequired
                  value={keyForm.name}
                  onChange={(name) => setKeyForm((p) => ({ ...p, name }))}
                >
                  <Label>密钥名称</Label>
                  <Input placeholder="例如：prod-svip-01" />
                </TextField>

                <TextField
                  fullWidth
                  value={keyForm.upstreamGroup}
                  onChange={(upstreamGroup) =>
                    setKeyForm((p) => ({ ...p, upstreamGroup }))
                  }
                >
                  <Label>上游分组标识（可选）</Label>
                  <Input placeholder="例如：default 或 svip" className="font-mono" />
                </TextField>
              </div>

              <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
                <TextField
                  fullWidth
                  isRequired={!editingKey}
                  value={keyForm.secret}
                  onChange={(secret) => setKeyForm((p) => ({ ...p, secret }))}
                >
                  <Label>上游 API 密钥</Label>
                  <Input
                    type="password"
                    placeholder={
                      editingKey ? "留空则保留现有加密密钥" : "sk-..."
                    }
                  />
                  <Description>使用 AES-256-GCM 静态加密存储，不回传明文</Description>
                </TextField>

                <NumberField
                  fullWidth
                  minValue={1}
                  maxValue={500}
                  step={1}
                  value={keyForm.maxConcurrency}
                  onChange={(v) => setKeyForm((p) => ({ ...p, maxConcurrency: v ?? 10 }))}
                >
                  <Label>最大并发数</Label>
                  <NumberField.Group>
                    <NumberField.DecrementButton />
                    <NumberField.Input />
                    <NumberField.IncrementButton />
                  </NumberField.Group>
                </NumberField>
              </div>

              <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
                <NumberField
                  fullWidth
                  minValue={0}
                  maxValue={100000}
                  step={10}
                  value={keyForm.rpmLimit}
                  onChange={(v) => setKeyForm((p) => ({ ...p, rpmLimit: v ?? 0 }))}
                >
                  <Label>RPM 上限（每分钟请求数，0 不限）</Label>
                  <NumberField.Group>
                    <NumberField.DecrementButton />
                    <NumberField.Input />
                    <NumberField.IncrementButton />
                  </NumberField.Group>
                </NumberField>

                <NumberField
                  fullWidth
                  minValue={0}
                  maxValue={100000000}
                  step={10000}
                  value={keyForm.tpmLimit}
                  onChange={(v) => setKeyForm((p) => ({ ...p, tpmLimit: v ?? 0 }))}
                >
                  <Label>TPM 上限（每分钟 Token 数，0 不限）</Label>
                  <NumberField.Group>
                    <NumberField.DecrementButton />
                    <NumberField.Input />
                    <NumberField.IncrementButton />
                  </NumberField.Group>
                </NumberField>
              </div>

              {/* Key-Level Scalable Multi-Group Selector */}
              {groups.length > 0 && (
                <GroupMultiSelectField
                  groups={groups}
                  value={keyForm.groupIds}
                  onChange={(groupIds) => setKeyForm((p) => ({ ...p, groupIds }))}
                  label="所属路由分组"
                  description="不选表示跟随整渠道绑定；一旦勾选特定分组，该密钥仅在所选分组内参与调度"
                  emptySelectionText="跟随渠道绑定"
                  clearButtonLabel="恢复跟随渠道"
                />
              )}

              <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
                <NumberField
                  fullWidth
                  minValue={0.0001}
                  maxValue={1000}
                  formatOptions={{ maximumFractionDigits: 6 }}
                  value={keyForm.groupMultiplier}
                  onChange={(v) =>
                    setKeyForm((p) => ({
                      ...p,
                      groupMultiplier: v && v > 0 ? v : 1,
                    }))
                  }
                >
                  <Label>上游分组倍率</Label>
                  <NumberField.Group>
                    <NumberField.DecrementButton />
                    <NumberField.Input />
                    <NumberField.IncrementButton />
                  </NumberField.Group>
                  <Description className="text-xs">
                    上游对应分组倍率（默认 1.0）；同步倍率仅更新此项
                  </Description>
                </NumberField>

                <TextField
                  fullWidth
                  value={keyForm.priorityOverride}
                  onChange={(priorityOverride) =>
                    setKeyForm((p) => ({ ...p, priorityOverride }))
                  }
                >
                  <Label>优先级覆盖</Label>
                  <Input placeholder="继承渠道默认" />
                </TextField>

                <TextField
                  fullWidth
                  value={keyForm.weightOverride}
                  onChange={(weightOverride) =>
                    setKeyForm((p) => ({ ...p, weightOverride }))
                  }
                >
                  <Label>权重覆盖</Label>
                  <Input placeholder="继承渠道默认" />
                </TextField>
              </div>

              {(targetUpstreamForKey?.costMultiplier ?? 1) !== 1 && (
                <div
                  className="rounded-xl border border-accent/30 bg-accent/5 px-3 py-2 text-xs text-foreground tabular-nums"
                  data-testid="key-effective-multiplier-preview"
                >
                  实际进货倍率 = 渠道 ×
                  {formatMultiplierCompact(targetUpstreamForKey?.costMultiplier ?? 1)}{" "}
                  × 分组 ×{formatMultiplierCompact(keyForm.groupMultiplier)} ={" "}
                  <span className="font-mono font-semibold text-accent">
                    ×
                    {formatMultiplierCompact(
                      (targetUpstreamForKey?.costMultiplier ?? 1) *
                        keyForm.groupMultiplier,
                    )}
                  </span>
                </div>
              )}

              <ModelPickerField
                label="允许模型"
                description="默认展示所属渠道已配置的模型，支持用当前密钥直接从上游拉取模型，并自动记住取消勾选的排除项"
                value={keyForm.modelAllowlist}
                onChange={(modelAllowlist) =>
                  setKeyForm((p) => ({ ...p, modelAllowlist }))
                }
                availableModels={targetUpstreamForKey?.supportedModels ?? []}
                fetchSource={keyDrawerFetchSource}
                exclusions={keyForm.modelSyncExclusions}
                onExclusionsChange={(modelSyncExclusions) =>
                  setKeyForm((p) => ({ ...p, modelSyncExclusions }))
                }
                emptySelectionText="留空表示继承所属渠道模型"
              />

              <CapabilityToggleGroup
                label="不支持的特性（密钥级）"
                description="若该密钥对特定模型特性受限（如不支持图片或深度思考），勾选后将自动绕过"
                value={keyForm.disabledCapabilities}
                onChange={(disabledCapabilities) =>
                  setKeyForm((p) => ({ ...p, disabledCapabilities }))
                }
                tone="danger"
              />

              <Switch
                isSelected={keyForm.enabled}
                onChange={(enabled) => setKeyForm((p) => ({ ...p, enabled }))}
              >
                <Switch.Control>
                  <Switch.Thumb />
                </Switch.Control>
                <Switch.Content>
                  <Label>启用该密钥</Label>
                </Switch.Content>
              </Switch>
            </Drawer.Body>
            <Drawer.Footer className="flex-col items-stretch gap-2.5">
              <UnsavedChangesBar
                variant="inline"
                isDirty={isKeyDirty}
                isSaving={saveKeyMutation.isPending}
                message="当前密钥配置存在未保存修改"
                showActions={false}
                onDiscard={() => {
                  setKeyForm(JSON.parse(keyBaselineJson) as KeyFormState);
                  setKeyFormError(null);
                }}
                onSave={handleSubmitKeyAsync}
              />
              <div className="flex justify-end gap-2">
                <Button
                  variant="tertiary"
                  onPress={() =>
                    unsavedGuard.confirmOrRun(() => setKeyDrawerOpen(false))
                  }
                >
                  取消
                </Button>
                <Button
                  variant="primary"
                  isPending={saveKeyMutation.isPending}
                  onPress={handleSubmitKey}
                >
                  {editingKey ? "保存密钥" : "确认添加"}
                </Button>
              </div>
            </Drawer.Footer>
          </Drawer.Dialog>
        </Drawer.Content>
      </Drawer.Backdrop>

      {/* Lightweight Upstream Sync Models Modal */}
      <Modal.Backdrop
        isOpen={syncModelsModalUpstream !== null}
        onOpenChange={(open) => {
          if (!open) setSyncModelsModalUpstream(null);
        }}
        variant="blur"
      >
        <Modal.Container placement="center" size="lg">
          <Modal.Dialog>
            <Modal.CloseTrigger />
            <Modal.Header>
              <Modal.Heading>
                同步可用模型 · {syncModelsModalUpstream?.name ?? ""}
              </Modal.Heading>
            </Modal.Header>
            <Modal.Body className="py-2">
              {syncModelsModalUpstream && (
                <ModelPickerField
                  key={syncModelsModalUpstream.id}
                  label="勾选并保存该渠道支持的模型"
                  description="已自动向上游请求最新模型并入候选池，原有已选模型保持不变，请按需筛选增减后确认保存"
                  value={syncModelsSelection}
                  onChange={setSyncModelsSelection}
                  availableModels={syncModelsModalUpstream.supportedModels ?? []}
                  fetchSource={{ upstreamId: syncModelsModalUpstream.id }}
                  autoFetchOnMount
                  allowProbeSecret={syncModelsModalUpstream.keys.length === 0}
                  emptySelectionText="留空表示不限制可用模型（通配全部模型）"
                />
              )}
            </Modal.Body>
            <Modal.Footer>
              <Button
                variant="tertiary"
                onPress={() => setSyncModelsModalUpstream(null)}
              >
                取消
              </Button>
              <Button
                variant="primary"
                isPending={saveUpstreamMutation.isPending}
                onPress={handleConfirmSyncModelsModal}
              >
                确认保存模型
              </Button>
            </Modal.Footer>
          </Modal.Dialog>
        </Modal.Container>
      </Modal.Backdrop>

      {/* Candidate Upstream Group Picker Modal (for needs_group_selection) */}
      <Modal.Backdrop
        isOpen={ratioGroupModalState !== null}
        onOpenChange={(open) => {
          if (!open) setRatioGroupModalState(null);
        }}
        variant="blur"
      >
        <Modal.Container placement="center" size="md">
          <Modal.Dialog>
            <Modal.CloseTrigger />
            <Modal.Header>
              <Modal.Heading>
                选择密钥所属上游分组 · {ratioGroupModalState?.keyName ?? ""}
              </Modal.Heading>
            </Modal.Header>
            <Modal.Body className="flex flex-col gap-3 py-2">
              <p className="text-xs text-muted">
                该密钥可匹配多个上游计费分组，请点选其实际对应的上游分组以完成精准倍率落库：
              </p>
              <div className="flex max-h-72 flex-col gap-2 overflow-y-auto pr-1">
                {(ratioGroupModalState?.candidates ?? []).map((cand) => (
                  <button
                    key={cand.name}
                    type="button"
                    disabled={syncSingleKeyRatioMutation.isPending}
                    onClick={() => {
                      if (!ratioGroupModalState) return;
                      syncSingleKeyRatioMutation.mutate({
                        keyId: ratioGroupModalState.keyId,
                        keyName: ratioGroupModalState.keyName,
                        upstreamGroup: cand.name,
                      });
                    }}
                    className="flex w-full cursor-pointer items-center justify-between gap-3 rounded-xl border border-border/80 bg-surface-secondary/50 px-3.5 py-2.5 text-left transition-colors hover:border-accent hover:bg-accent/5 disabled:opacity-50"
                  >
                    <div className="min-w-0">
                      <div className="flex flex-wrap items-center gap-2">
                        <span className="font-mono text-sm font-semibold text-foreground">
                          {cand.name}
                        </span>
                        <Chip
                          size="sm"
                          variant="soft"
                          color={cand.isAuto ? "warning" : "accent"}
                          className="font-mono tabular-nums"
                        >
                          {cand.isAuto ? "动态 auto" : `×${cand.ratio.toFixed(2)}`}
                        </Chip>
                        {cand.modelCount > 0 && (
                          <span className="text-xs text-muted tabular-nums">
                            {cand.modelCount} 模型
                          </span>
                        )}
                      </div>
                      {cand.description && (
                        <p className="mt-0.5 text-xs text-muted">{cand.description}</p>
                      )}
                    </div>
                    <span className="shrink-0 text-xs font-medium text-accent whitespace-nowrap">
                      选用此倍率
                    </span>
                  </button>
                ))}
              </div>
            </Modal.Body>
            <Modal.Footer>
              <Button
                variant="tertiary"
                onPress={() => setRatioGroupModalState(null)}
              >
                取消
              </Button>
            </Modal.Footer>
          </Modal.Dialog>
        </Modal.Container>
      </Modal.Backdrop>

      {/* Batch Set Groups Modal */}
      <Modal.Backdrop
        isOpen={batchGroupsModalState !== null}
        onOpenChange={(open) => {
          if (!open) setBatchGroupsModalState(null);
        }}
        variant="blur"
      >
        <Modal.Container placement="center" size="md">
          <Modal.Dialog>
            <Modal.CloseTrigger />
            <Modal.Header>
              <Modal.Heading>
                批量设置所属路由分组（共 {batchGroupsModalState?.keyIds.length ?? 0} 把密钥）
              </Modal.Heading>
            </Modal.Header>
            <Modal.Body className="flex flex-col gap-3 py-2">
              <GroupMultiSelectField
                groups={groups}
                value={batchGroupsModalState?.selectedGroupIds ?? []}
                onChange={(selectedGroupIds) =>
                  setBatchGroupsModalState((prev) =>
                    prev ? { ...prev, selectedGroupIds } : null,
                  )
                }
                label="目标路由分组"
                description="勾选目标路由分组后，所选密钥将仅在这些分组内参与调度；全不选并确认则恢复为「跟随渠道」。"
                emptySelectionText="恢复跟随渠道"
                clearButtonLabel="全不选（恢复跟随渠道）"
              />
            </Modal.Body>
            <Modal.Footer>
              <Button
                variant="tertiary"
                onPress={() => setBatchGroupsModalState(null)}
              >
                取消
              </Button>
              <Button
                variant="primary"
                isPending={batchKeysMutation.isPending}
                onPress={async () => {
                  if (!batchGroupsModalState) return;
                  await batchKeysMutation.mutateAsync({
                    keyIds: batchGroupsModalState.keyIds,
                    action: "set_groups",
                    groupIds: batchGroupsModalState.selectedGroupIds,
                  });
                  batchGroupsModalState.clearTableSelection();
                  setBatchGroupsModalState(null);
                }}
              >
                确认应用分组
              </Button>
            </Modal.Footer>
          </Modal.Dialog>
        </Modal.Container>
      </Modal.Backdrop>

      {/* Error Governance Rules Drawer */}
      <ErrorRulesDrawer
        isOpen={errorRulesOpen}
        onOpenChange={setErrorRulesOpen}
        upstreams={upstreams}
      />

      {/* New-API Group Sync Drawer */}
      <NewApiGroupSyncDrawer
        upstream={newApiSyncUpstream}
        groups={groups}
        isOpen={newApiSyncUpstream !== null}
        onOpenChange={(open) => {
          if (!open) setNewApiSyncUpstream(null);
        }}
      />

      {/* Delete Confirmation */}
      <ConfirmDeleteDialog
        isOpen={deleteTarget !== null}
        onOpenChange={(open) => {
          if (!open) setDeleteTarget(null);
        }}
        title={
          deleteTarget?.kind === "upstream"
            ? `删除渠道「${deleteTarget.name}」？`
            : `删除上游密钥「${deleteTarget?.name ?? ""}」？`
        }
        description={
          deleteTarget?.kind === "upstream"
            ? "删除后该渠道及其名下全部上游密钥与分组绑定都将被永久移除，此操作不可撤销。"
            : "删除后该密钥将立即从路由池中摘除并清理相关健康统计，此操作不可撤销。"
        }
        isPending={deleteUpstreamMutation.isPending || deleteKeyMutation.isPending}
        onConfirm={async () => {
          if (!deleteTarget) return;
          if (deleteTarget.kind === "upstream") {
            await deleteUpstreamMutation.mutateAsync(deleteTarget.id);
          } else {
            await deleteKeyMutation.mutateAsync(deleteTarget.id);
          }
        }}
      />

      {unsavedGuard.guardDialog}
    </div>
  );
}
