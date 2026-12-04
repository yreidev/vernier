import { useCallback, useMemo, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  Alert,
  Button,
  Card,
  Chip,
  ListBox,
  SearchField,
  Select,
  Skeleton,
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
  type FetchModelsPreviewRequest,
  type ProbeKeyResponse,
  type UpstreamKeysBatchRequest,
  type UpstreamKeyCreateRequest,
  type UpstreamKeyUpdateRequest,
  type UpstreamKeyView,
  type UpstreamUpsertRequest,
  type UpstreamView,
} from "../api/client";
import {
  formatDateTime,
  formatGroupDisplayLabel,
  formatMs,
  formatMultiplierCompact,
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
import { ProtocolChip } from "../components/domain/HealthTierChip";
import { BalanceBadge } from "../components/domain/BalanceBadge";
import { ErrorRulesDrawer } from "../components/domain/ErrorRulesDrawer";
import { NewApiGroupSyncDrawer } from "../components/domain/NewApiGroupSyncDrawer";
import {
  DEFAULT_KEY_FORM,
  DEFAULT_UPSTREAM_FORM,
  keyToFormState,
  parseOptionalInt,
  PROTOCOL_OPTIONS,
  safeParseHeaders,
  upstreamToFormState,
  type KeyFormState,
  type UpstreamFormState,
} from "../components/domain/upstreams/upstreamTypes";
import { buildUpstreamKeyColumns } from "../components/domain/upstreams/UpstreamKeyColumns";
import { UpstreamFormDrawer } from "../components/domain/upstreams/UpstreamFormDrawer";
import { UpstreamKeyFormDrawer } from "../components/domain/upstreams/UpstreamKeyFormDrawer";
import {
  UpstreamSyncModals,
  type BatchGroupsModalState,
  type RatioGroupModalState,
} from "../components/domain/upstreams/UpstreamSyncModals";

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

  // Auxiliary Drawers & Modals state
  const [errorRulesOpen, setErrorRulesOpen] = useState(false);
  const [syncModelsModalUpstream, setSyncModelsModalUpstream] = useState<UpstreamView | null>(
    null,
  );
  const [syncModelsSelection, setSyncModelsSelection] = useState<string[]>([]);
  const [newApiSyncUpstream, setNewApiSyncUpstream] = useState<UpstreamView | null>(null);
  const [ratioGroupModalState, setRatioGroupModalState] =
    useState<RatioGroupModalState | null>(null);
  const [batchGroupsModalState, setBatchGroupsModalState] =
    useState<BatchGroupsModalState | null>(null);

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
    const nextForm = upstreamToFormState(item);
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
    const nextForm = keyToFormState(key);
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

  const isUpstreamDirty =
    upstreamDrawerOpen && JSON.stringify(upstreamForm) !== upstreamBaselineJson;
  const isKeyDirty = keyDrawerOpen && JSON.stringify(keyForm) !== keyBaselineJson;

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
  const doesKeyMatchGroup = (
    upstreamId: string,
    key: UpstreamKeyView,
    gid: string,
  ): boolean => {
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

  const buildKeyColumns = (upstream: UpstreamView) =>
    buildUpstreamKeyColumns({
      upstream,
      probeResults,
      groupNameMap,
      onToggleEnabled: (key, enabled) =>
        toggleKeyEnabledMutation.mutate({ key, enabled }),
      isCheckingBalance: (keyId) =>
        checkKeyBalanceMutation.isPending && checkKeyBalanceMutation.variables === keyId,
      onCheckBalance: (keyId) => checkKeyBalanceMutation.mutate(keyId),
      isSyncingRatio: (keyId) =>
        syncSingleKeyRatioMutation.isPending &&
        syncSingleKeyRatioMutation.variables?.keyId === keyId,
      onSyncRatio: (row) =>
        syncSingleKeyRatioMutation.mutate({ keyId: row.id, keyName: row.name }),
      isProbingKey: (keyId) =>
        probeKeyMutation.isPending && probeKeyMutation.variables?.keyId === keyId,
      onProbeKey: (row, model) =>
        probeKeyMutation.mutate({ keyId: row.id, model }),
      isResettingHealth: (keyId) =>
        resetKeyHealthMutation.isPending && resetKeyHealthMutation.variables === keyId,
      onResetHealth: (keyId) => resetKeyHealthMutation.mutate(keyId),
      onEditKey: openEditKey,
      onDeleteKey: (row) =>
        setDeleteTarget({ kind: "key", id: row.id, name: row.name }),
    });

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
      <UpstreamFormDrawer
        isOpen={upstreamDrawerOpen}
        onOpenChange={(open) => {
          if (!open) {
            unsavedGuard.confirmOrRun(() => setUpstreamDrawerOpen(false));
          } else {
            setUpstreamDrawerOpen(true);
          }
        }}
        editingUpstream={editingUpstream}
        form={upstreamForm}
        setForm={setUpstreamForm}
        formError={upstreamFormError}
        isDirty={isUpstreamDirty}
        isPending={saveUpstreamMutation.isPending}
        newApiSectionOpen={newApiSectionOpen}
        onNewApiSectionOpenChange={setNewApiSectionOpen}
        balanceSectionOpen={balanceSectionOpen}
        onBalanceSectionOpenChange={setBalanceSectionOpen}
        advancedOverridesOpen={advancedOverridesOpen}
        onAdvancedOverridesOpenChange={setAdvancedOverridesOpen}
        allConfiguredModels={allConfiguredModels}
        fetchSource={upstreamDrawerFetchSource}
        onDiscard={() => {
          setUpstreamForm(JSON.parse(upstreamBaselineJson) as UpstreamFormState);
          setUpstreamFormError(null);
        }}
        onSaveAsync={handleSubmitUpstreamAsync}
        onSubmit={() => {
          void handleSubmitUpstreamAsync();
        }}
        onCancel={() =>
          unsavedGuard.confirmOrRun(() => setUpstreamDrawerOpen(false))
        }
      />

      {/* Upstream Key Create/Edit Drawer */}
      <UpstreamKeyFormDrawer
        isOpen={keyDrawerOpen}
        onOpenChange={(open) => {
          if (!open) {
            unsavedGuard.confirmOrRun(() => setKeyDrawerOpen(false));
          } else {
            setKeyDrawerOpen(true);
          }
        }}
        targetUpstream={targetUpstreamForKey}
        editingKey={editingKey}
        form={keyForm}
        setForm={setKeyForm}
        formError={keyFormError}
        isDirty={isKeyDirty}
        isPending={saveKeyMutation.isPending}
        groups={groups}
        fetchSource={keyDrawerFetchSource}
        onDiscard={() => {
          setKeyForm(JSON.parse(keyBaselineJson) as KeyFormState);
          setKeyFormError(null);
        }}
        onSaveAsync={handleSubmitKeyAsync}
        onSubmit={() => {
          void handleSubmitKeyAsync();
        }}
        onCancel={() => unsavedGuard.confirmOrRun(() => setKeyDrawerOpen(false))}
      />

      {/* Sync Models / Ratio Group Picker / Batch Groups Modals */}
      <UpstreamSyncModals
        syncModelsUpstream={syncModelsModalUpstream}
        syncModelsSelection={syncModelsSelection}
        onSyncModelsSelectionChange={setSyncModelsSelection}
        onCloseSyncModels={() => setSyncModelsModalUpstream(null)}
        onConfirmSyncModels={handleConfirmSyncModelsModal}
        isSavingUpstream={saveUpstreamMutation.isPending}
        ratioGroupState={ratioGroupModalState}
        onCloseRatioGroup={() => setRatioGroupModalState(null)}
        onSelectRatioGroup={(upstreamGroup) => {
          if (!ratioGroupModalState) return;
          syncSingleKeyRatioMutation.mutate({
            keyId: ratioGroupModalState.keyId,
            keyName: ratioGroupModalState.keyName,
            upstreamGroup,
          });
        }}
        isSyncingRatio={syncSingleKeyRatioMutation.isPending}
        batchGroupsState={batchGroupsModalState}
        groups={groups}
        onBatchGroupIdsChange={(selectedGroupIds) =>
          setBatchGroupsModalState((prev) =>
            prev ? { ...prev, selectedGroupIds } : null,
          )
        }
        onCloseBatchGroups={() => setBatchGroupsModalState(null)}
        onConfirmBatchGroups={async () => {
          if (!batchGroupsModalState) return;
          await batchKeysMutation.mutateAsync({
            keyIds: batchGroupsModalState.keyIds,
            action: "set_groups",
            groupIds: batchGroupsModalState.selectedGroupIds,
          });
          batchGroupsModalState.clearTableSelection();
          setBatchGroupsModalState(null);
        }}
        isApplyingBatch={batchKeysMutation.isPending}
      />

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
