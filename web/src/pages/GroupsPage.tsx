import { useCallback, useEffect, useMemo, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  Alert,
  Button,
  Card,
  Chip,
  Description,
  Drawer,
  Input,
  Label,
  ListBox,
  NumberField,
  SearchField,
  Select,
  Skeleton,
  Switch,
  TextField,
  toast,
} from "@heroui/react";
import {
  ArrowDown,
  ArrowUp,
  Check,
  CircleDollar,
  Key,
  Layers,
  Plus,
  Sliders,
  TrashBin,
  Xmark,
} from "@gravity-ui/icons";
import {
  apiClient,
  unwrapData,
  unwrapVoid,
  type GroupUpstreamBindingInput,
  type QueuePolicy,
  type RouteGroupUpsertRequest,
  type RouteGroupView,
  type RoutingStrategy,
  type UpstreamKeyView,
  type UpstreamView,
} from "../api/client";
import {
  formatGroupDisplayLabel,
  formatMultiplierCompact,
  isAutoStrategy,
  parseCsvList,
  QUEUE_POLICY_META,
  STRATEGY_META,
} from "../lib/format";
import { useUnsavedGuard } from "../lib/useUnsavedGuard";
import { RoutingStrategyPicker } from "../components/domain/RoutingStrategyPicker";
import { RouteSimulatorPanel } from "../components/domain/RouteSimulatorPanel";
import { ModelPricesDrawer } from "../components/domain/ModelPricesDrawer";
import { ModelPickerField } from "../components/domain/ModelPickerField";
import { HealthTierChip, ProtocolChip } from "../components/domain/HealthTierChip";
import { ConfirmDeleteDialog } from "../components/common/ConfirmDeleteDialog";
import { UnsavedChangesBar } from "../components/common/UnsavedChangesBar";

const QUEUE_POLICIES: QueuePolicy[] = ["block", "reject", "drop_oldest"];

interface ModelFallbackRow {
  source: string;
  targetsText: string;
}

interface ContextFallbackRow {
  source: string;
  target: string;
}

interface GroupEditorState {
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

function groupToEditorState(group: RouteGroupView): GroupEditorState {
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

function buildModelFallbacksMap(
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

function buildContextFallbacksMap(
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

export interface GroupsPageProps {
  initialGroupSlug?: string;
  onSelectedGroupSlugChange?: (slug: string) => void;
}

export function GroupsPage({
  initialGroupSlug,
  onSelectedGroupSlugChange,
}: GroupsPageProps = {}) {
  const queryClient = useQueryClient();
  const [selectedGroupId, setSelectedGroupId] = useState<string | null>(null);
  const [editor, setEditor] = useState<GroupEditorState | null>(null);
  const [dirty, setDirty] = useState(false);

  // Scalable multi-group directory filters
  const [directorySearch, setDirectorySearch] = useState("");
  const [directoryStrategyFilter, setDirectoryStrategyFilter] = useState<
    "all" | "auto" | "manual"
  >("all");
  const [fallbackSearch, setFallbackSearch] = useState("");

  // Create group drawer
  const [createOpen, setCreateOpen] = useState(false);
  const [newSlug, setNewSlug] = useState("");
  const [newName, setNewName] = useState("");
  const [newDesc, setNewDesc] = useState("");
  const [newStrategy, setNewStrategy] = useState<RoutingStrategy>("auto_cost");

  // Add binding select
  const [addUpstreamId, setAddUpstreamId] = useState<string>("");
  const [addFallbackGroupId, setAddFallbackGroupId] = useState<string>("");

  // Model prices drawer
  const [pricesOpen, setPricesOpen] = useState(false);

  // Delete confirmation
  const [deleteTarget, setDeleteTarget] = useState<RouteGroupView | null>(null);

  const groupsQuery = useQuery({
    queryKey: ["groups"],
    queryFn: async () => {
      const res = await apiClient.GET("/groups");
      return unwrapData(res);
    },
  });

  const upstreamsQuery = useQuery({
    queryKey: ["upstreams"],
    queryFn: async () => {
      const res = await apiClient.GET("/upstreams");
      return unwrapData(res);
    },
  });

  const groups = groupsQuery.data?.items ?? [];
  const upstreams = upstreamsQuery.data?.items ?? [];

  const upstreamById = useMemo(
    () => new Map(upstreams.map((u) => [u.id, u])),
    [upstreams],
  );

  // Union of all supported models across configured upstreams
  const allUpstreamModels = useMemo(() => {
    const set = new Set<string>();
    for (const u of upstreams) {
      for (const m of u.supportedModels ?? []) {
        if (m.trim()) set.add(m.trim());
      }
      for (const k of u.keys ?? []) {
        for (const m of k.modelAllowlist ?? []) {
          if (m.trim()) set.add(m.trim());
        }
      }
    }
    return Array.from(set);
  }, [upstreams]);

  const activeGroup = useMemo(() => {
    if (groups.length === 0) return null;
    return groups.find((g) => g.id === selectedGroupId) ?? groups[0];
  }, [groups, selectedGroupId]);

  // Resolve directly-bound single keys (keyBindings + keys whose groupIds include activeGroup.id)
  const directBoundKeys = useMemo(() => {
    if (!activeGroup) return [];
    const keyMap = new Map<
      string,
      {
        key: UpstreamKeyView;
        upstream: UpstreamView;
      }
    >();

    const keyLookup = new Map<string, { key: UpstreamKeyView; upstream: UpstreamView }>();
    for (const u of upstreams) {
      for (const k of u.keys ?? []) {
        keyLookup.set(k.id, { key: k, upstream: u });
        if ((k.groupIds ?? []).includes(activeGroup.id)) {
          keyMap.set(k.id, { key: k, upstream: u });
        }
      }
    }

    for (const kb of activeGroup.keyBindings ?? []) {
      const found = keyLookup.get(kb.upstreamKeyId);
      if (found) {
        keyMap.set(found.key.id, found);
      }
    }

    return Array.from(keyMap.values());
  }, [activeGroup, upstreams]);

  useEffect(() => {
    if (!initialGroupSlug || groups.length === 0 || dirty) return;
    const matched = groups.find((g) => g.slug === initialGroupSlug);
    if (matched && matched.id !== selectedGroupId) {
      setSelectedGroupId(matched.id);
    }
  }, [dirty, groups, initialGroupSlug, selectedGroupId]);

  useEffect(() => {
    if (activeGroup && activeGroup.id !== selectedGroupId) {
      setSelectedGroupId(activeGroup.id);
    }
  }, [activeGroup, selectedGroupId]);

  useEffect(() => {
    if (activeGroup) {
      setEditor(groupToEditorState(activeGroup));
      setDirty(false);
    }
  }, [activeGroup?.id, activeGroup?.updatedAt]);

  const updateEditor = (updater: (prev: GroupEditorState) => GroupEditorState) => {
    setEditor((prev) => (prev ? updater(prev) : prev));
    setDirty(true);
  };

  const saveGroupMutation = useMutation({
    mutationFn: async (payload: { id: string; body: RouteGroupUpsertRequest }) => {
      const res = await apiClient.PUT("/groups/{groupId}", {
        params: { path: { groupId: payload.id } },
        body: payload.body,
      });
      return unwrapData(res);
    },
    onSuccess: (updated) => {
      toast.success(`分组「${updated.name}」配置已保存`);
      setDirty(false);
      void queryClient.invalidateQueries({ queryKey: ["groups"] });
    },
    onError: (err) => {
      toast.danger(`保存分组失败：${(err as Error).message}`);
    },
  });

  const createGroupMutation = useMutation({
    mutationFn: async (body: RouteGroupUpsertRequest) => {
      const res = await apiClient.POST("/groups", { body });
      return unwrapData(res);
    },
    onSuccess: (created) => {
      toast.success(`已创建路由分组「${created.name}」`);
      setCreateOpen(false);
      setNewSlug("");
      setNewName("");
      setNewDesc("");
      setSelectedGroupId(created.id);
      void queryClient.invalidateQueries({ queryKey: ["groups"] });
    },
    onError: (err) => {
      toast.danger(`创建分组失败：${(err as Error).message}`);
    },
  });

  const deleteGroupMutation = useMutation({
    mutationFn: async (groupId: string) => {
      const res = await apiClient.DELETE("/groups/{groupId}", {
        params: { path: { groupId } },
      });
      unwrapVoid(res);
    },
    onSuccess: () => {
      toast.success("路由分组已删除");
      setSelectedGroupId(null);
      void queryClient.invalidateQueries({ queryKey: ["groups"] });
    },
    onError: (err) => {
      toast.danger(`删除分组失败：${(err as Error).message}`);
    },
  });

  const handleSaveAsync = useCallback(async (): Promise<boolean> => {
    if (!activeGroup || !editor) return false;
    if (!editor.name.trim() || !editor.slug.trim()) {
      toast.warning("分组名称与分组标识不能为空");
      return false;
    }
    try {
      // IMPORTANT: Omit `keyBindings` so key-level bindings configured on UpstreamsPage are preserved
      await saveGroupMutation.mutateAsync({
        id: activeGroup.id,
        body: {
          slug: editor.slug.trim(),
          name: editor.name.trim(),
          description: editor.description.trim() || undefined,
          routingStrategy: editor.routingStrategy,
          allowCrossProtocol: editor.allowCrossProtocol,
          hedgeEnabled: editor.hedgeEnabled,
          firstContentTimeoutMs: editor.firstContentTimeoutMs,
          maxSwitches: editor.maxSwitches,
          outlierMaxEjectionPct: editor.outlierMaxEjectionPct,
          stickyEnabled: editor.stickyEnabled,
          modelAllowlist: editor.modelAllowlist,
          fallbackGroupIds: editor.fallbackGroupIds,
          modelFallbacks: buildModelFallbacksMap(editor.modelFallbackRows),
          contextFallbacks: buildContextFallbacksMap(editor.contextFallbackRows),
          queuePolicy: editor.queuePolicy,
          queueMaxSize: Math.max(0, Math.round(editor.queueMaxSize)),
          queueTimeoutMs: Math.max(0, Math.round(editor.queueTimeoutMs)),
          stickyWaitMs: Math.max(0, Math.round(editor.stickyWaitMs)),
          enabled: editor.enabled,
          bindings: editor.bindings,
        },
      });
      return true;
    } catch {
      return false;
    }
  }, [activeGroup, editor, saveGroupMutation]);

  const handleSave = () => {
    void handleSaveAsync();
  };

  const handleDiscard = useCallback(() => {
    if (activeGroup) {
      setEditor(groupToEditorState(activeGroup));
      setDirty(false);
    }
  }, [activeGroup]);

  const unsavedGuard = useUnsavedGuard({
    isDirty: dirty,
    onSave: handleSaveAsync,
    onDiscard: handleDiscard,
  });

  const handleCreateGroup = () => {
    if (!newSlug.trim() || !newName.trim()) {
      toast.warning("请填写分组名称与分组标识");
      return;
    }
    createGroupMutation.mutate({
      slug: newSlug.trim(),
      name: newName.trim(),
      description: newDesc.trim() || undefined,
      routingStrategy: newStrategy,
      allowCrossProtocol: true,
      hedgeEnabled: false,
      firstContentTimeoutMs: 15000,
      maxSwitches: 3,
      outlierMaxEjectionPct: 10,
      stickyEnabled: true,
      modelAllowlist: [],
      fallbackGroupIds: [],
      modelFallbacks: {},
      contextFallbacks: {},
      queuePolicy: "block",
      queueMaxSize: 128,
      queueTimeoutMs: 2000,
      stickyWaitMs: 1500,
      enabled: true,
      bindings: [],
    });
  };

  const groupById = useMemo(
    () => new Map(groups.map((g) => [g.id, g])),
    [groups],
  );

  const availableFallbackGroups = useMemo(() => {
    if (!activeGroup || !editor) return [];
    const chosen = new Set(editor.fallbackGroupIds);
    const q = fallbackSearch.trim().toLowerCase();
    return groups.filter((g) => {
      if (g.id === activeGroup.id || chosen.has(g.id)) return false;
      if (!q) return true;
      return `${g.name} ${g.slug}`.toLowerCase().includes(q);
    });
  }, [activeGroup, editor, fallbackSearch, groups]);

  const filteredDirectoryGroups = useMemo(() => {
    const q = directorySearch.trim().toLowerCase();
    return groups.filter((g) => {
      if (directoryStrategyFilter === "auto" && !isAutoStrategy(g.routingStrategy)) {
        return false;
      }
      if (directoryStrategyFilter === "manual" && isAutoStrategy(g.routingStrategy)) {
        return false;
      }
      if (!q) return true;
      const hay = `${g.name} ${g.slug} ${g.description ?? ""}`.toLowerCase();
      return hay.includes(q);
    });
  }, [directorySearch, directoryStrategyFilter, groups]);

  const selectGroup = useCallback(
    (target: RouteGroupView) => {
      if (target.id === activeGroup?.id) return;
      unsavedGuard.confirmOrRun(() => {
        setSelectedGroupId(target.id);
        setFallbackSearch("");
        onSelectedGroupSlugChange?.(target.slug);
      });
    },
    [activeGroup?.id, onSelectedGroupSlugChange, unsavedGuard],
  );

  const availableUpstreams = useMemo(() => {
    if (!editor) return upstreams;
    const bound = new Set(editor.bindings.map((b) => b.upstreamId));
    return upstreams.filter((u) => !bound.has(u.id));
  }, [editor, upstreams]);

  const suggestedModels = useMemo(() => {
    if (!editor) return [];
    const set = new Set<string>();
    for (const b of editor.bindings) {
      const u = upstreamById.get(b.upstreamId);
      for (const m of u?.supportedModels ?? []) {
        set.add(m);
      }
    }
    for (const item of directBoundKeys) {
      const models =
        (item.key.modelAllowlist ?? []).length > 0
          ? item.key.modelAllowlist
          : item.upstream.supportedModels ?? [];
      for (const m of models) {
        set.add(m);
      }
    }
    return Array.from(set);
  }, [directBoundKeys, editor, upstreamById]);

  const isAuto = editor ? isAutoStrategy(editor.routingStrategy) : true;

  return (
    <div className="flex flex-col gap-5">
      {/* Header */}
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h1 className="text-xl font-semibold tracking-tight text-foreground">
            路由分组
          </h1>
          <p className="mt-0.5 text-sm text-muted">
            按分组管理自动或手动路由策略、可调度模型规则与渠道密钥绑定
          </p>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <Button variant="secondary" onPress={() => setPricesOpen(true)}>
            <CircleDollar className="size-4" />
            模型价格表
          </Button>
          <Button variant="primary" onPress={() => setCreateOpen(true)}>
            <Plus className="size-4" />
            新建分组
          </Button>
        </div>
      </div>

      {/* Group Selector Tabs */}
      {groupsQuery.isPending && groups.length === 0 ? (
        <Skeleton className="h-[360px] rounded-2xl" />
      ) : groups.length === 0 ? (
        <Card className="flex flex-col items-center justify-center gap-3 border border-dashed border-border bg-surface p-12 text-center">
          <Layers className="size-8 text-muted" />
          <p className="text-base font-medium">暂无路由分组</p>
          <Button variant="primary" size="sm" onPress={() => setCreateOpen(true)}>
            <Plus className="size-4" />
            新建第一个分组
          </Button>
        </Card>
      ) : (
        <div className="flex flex-col gap-5 lg:flex-row lg:items-start">
          {/* Desktop Left Searchable Group Directory */}
          <aside
            className="hidden lg:flex lg:w-[272px] shrink-0 flex-col gap-3 rounded-2xl border border-border/80 bg-surface p-3 shadow-xs lg:sticky lg:top-4"
            aria-label="路由分组导航目录"
            data-testid="groups-directory-sidebar"
          >
            <div className="flex items-center justify-between gap-2 px-1">
              <span className="text-xs font-semibold tracking-wide text-muted">
                分组目录
              </span>
              <span className="rounded bg-default/70 px-1.5 py-0.5 font-mono text-[11px] text-muted tabular-nums">
                {filteredDirectoryGroups.length}/{groups.length}
              </span>
            </div>

            <SearchField
              aria-label="搜索分组"
              fullWidth
              variant="secondary"
              value={directorySearch}
              onChange={setDirectorySearch}
            >
              <SearchField.Group>
                <SearchField.SearchIcon />
                <SearchField.Input placeholder="搜索分组名称 / slug…" />
                <SearchField.ClearButton />
              </SearchField.Group>
            </SearchField>

            <div
              className="grid grid-cols-3 gap-1 rounded-xl bg-default/55 p-1"
              role="group"
              aria-label="按路由模式筛选分组"
            >
              {(
                [
                  { id: "all", label: "全部" },
                  { id: "auto", label: "自动" },
                  { id: "manual", label: "手动" },
                ] as const
              ).map((tab) => {
                const active = directoryStrategyFilter === tab.id;
                return (
                  <button
                    key={tab.id}
                    type="button"
                    onClick={() => setDirectoryStrategyFilter(tab.id)}
                    className={`cursor-pointer rounded-lg px-2 py-1 text-xs font-medium transition-colors ${
                      active
                        ? "bg-surface text-foreground shadow-2xs"
                        : "text-muted hover:text-foreground"
                    }`}
                  >
                    {tab.label}
                  </button>
                );
              })}
            </div>

            {filteredDirectoryGroups.length === 0 ? (
              <div className="rounded-xl border border-dashed border-border/70 px-3 py-6 text-center text-xs text-muted">
                未找到匹配的分组
              </div>
            ) : (
              <div
                className="flex max-h-[calc(100vh-16rem)] flex-col gap-1 overflow-y-auto pr-1"
                data-testid="groups-directory-list"
              >
                {filteredDirectoryGroups.map((g) => {
                  const isSelected = g.id === activeGroup?.id;
                  const stratMeta = STRATEGY_META[g.routingStrategy];
                  const showDistinctSlug =
                    Boolean(g.slug.trim()) && g.slug.trim() !== g.name.trim();
                  return (
                    <button
                      key={g.id}
                      type="button"
                      data-testid={`group-nav-item-${g.slug}`}
                      aria-current={isSelected ? "true" : undefined}
                      onClick={() => selectGroup(g)}
                      className={`group flex w-full cursor-pointer flex-col gap-1 rounded-xl border px-3 py-2 text-left transition-colors ${
                        isSelected
                          ? "border-accent/45 bg-accent/10 text-foreground shadow-2xs"
                          : "border-transparent bg-transparent text-foreground hover:border-border/60 hover:bg-default/50"
                      }`}
                    >
                      <div className="flex items-center justify-between gap-2">
                        <span
                          className={`truncate text-sm font-medium ${
                            isSelected ? "text-accent" : "text-foreground"
                          }`}
                        >
                          {g.name}
                        </span>
                        <span className="shrink-0 rounded bg-default/70 px-1.5 py-0.5 text-[11px] text-muted tabular-nums">
                          {g.effectiveKeyCount ?? 0}
                        </span>
                      </div>
                      <div className="flex items-center justify-between gap-2 text-[11px] text-muted">
                        {showDistinctSlug ? (
                          <span className="truncate font-mono">{g.slug}</span>
                        ) : (
                          <span />
                        )}
                        <div className="flex shrink-0 items-center gap-1">
                          {!g.enabled && (
                            <span className="rounded bg-warning/15 px-1 py-0.2 text-[10px] text-warning">
                              停用
                            </span>
                          )}
                          <span
                            className={`rounded px-1.5 py-0.2 text-[10px] ${
                              stratMeta?.mode === "manual"
                                ? "bg-warning/15 text-warning"
                                : "bg-accent/12 text-accent"
                            }`}
                          >
                            {stratMeta?.short ?? g.routingStrategy}
                          </span>
                        </div>
                      </div>
                    </button>
                  );
                })}
              </div>
            )}
          </aside>

          {/* Right Detail Workspace */}
          <div className="flex min-w-0 flex-1 flex-col gap-5">
            {/* Mobile / Narrow Switcher */}
            <div className="flex flex-col gap-2 lg:hidden">
              {groups.length > 6 && (
                <SearchField
                  aria-label="筛选路由分组"
                  fullWidth
                  variant="secondary"
                  value={directorySearch}
                  onChange={setDirectorySearch}
                >
                  <SearchField.Group>
                    <SearchField.SearchIcon />
                    <SearchField.Input placeholder="快速过滤分组名或标识…" />
                    <SearchField.ClearButton />
                  </SearchField.Group>
                </SearchField>
              )}
              <Select
                aria-label="选择路由分组"
                fullWidth
                value={activeGroup?.id ?? null}
                onChange={(v) => {
                  if (!v) return;
                  const next = groups.find((item) => item.id === String(v));
                  if (next) selectGroup(next);
                }}
              >
                <Select.Trigger>
                  <Select.Value />
                  <Select.Indicator />
                </Select.Trigger>
                <Select.Popover>
                  <ListBox className="max-h-72 overflow-y-auto">
                    {(filteredDirectoryGroups.length > 0
                      ? filteredDirectoryGroups
                      : groups
                    ).map((g) => {
                      const label = formatGroupDisplayLabel(g.name, g.slug);
                      return (
                        <ListBox.Item key={g.id} id={g.id} textValue={label}>
                          {label} · {g.effectiveKeyCount ?? 0} 密钥
                          <ListBox.ItemIndicator />
                        </ListBox.Item>
                      );
                    })}
                  </ListBox>
                </Select.Popover>
              </Select>
            </div>

            {activeGroup && editor && (
              <>
                <div className="flex flex-wrap items-center justify-between gap-3 rounded-2xl border border-border/80 bg-surface px-4 py-3 shadow-2xs">
                  <div className="flex min-w-0 flex-wrap items-center gap-2">
                    <h2
                      className="truncate text-base font-semibold text-foreground"
                      data-testid="active-group-title"
                    >
                      {formatGroupDisplayLabel(activeGroup.name, activeGroup.slug)}
                    </h2>
                    <Chip size="sm" variant="soft" color="default" className="tabular-nums">
                      {activeGroup.effectiveKeyCount ?? 0} 密钥
                    </Chip>
                    {!activeGroup.enabled && (
                      <Chip size="sm" variant="soft" color="warning">
                        已停用
                      </Chip>
                    )}
                  </div>

                  <div className="flex items-center gap-2 shrink-0">
                    {activeGroup.slug !== "default" && (
                      <Button
                        size="sm"
                        variant="danger-soft"
                        onPress={() => setDeleteTarget(activeGroup)}
                      >
                        <TrashBin className="size-3.5" />
                        删除分组
                      </Button>
                    )}
                    <Button
                      size="sm"
                      variant="primary"
                      isDisabled={!dirty}
                      isPending={saveGroupMutation.isPending}
                      onPress={handleSave}
                    >
                      <Check className="size-3.5" />
                      {dirty ? "保存分组配置" : "已同步"}
                    </Button>
                  </div>
                </div>

                <div className="flex flex-col gap-5">
                  {/* Basic Metadata + Strategy Selector */}
                  <Card className="border border-border/80 bg-surface p-5 shadow-xs">
                    <div className="mb-5 grid grid-cols-1 gap-4 md:grid-cols-12">
                      <div className="md:col-span-3">
                        <TextField
                          fullWidth
                          value={editor.name}
                          onChange={(name) => updateEditor((p) => ({ ...p, name }))}
                        >
                          <Label>分组名称</Label>
                          <Input />
                        </TextField>
                      </div>
                      <div className="md:col-span-3">
                        <TextField
                          fullWidth
                          isReadOnly={activeGroup.slug === "default"}
                          value={editor.slug}
                          onChange={(slug) => updateEditor((p) => ({ ...p, slug }))}
                        >
                          <Label>分组标识 (Slug)</Label>
                          <Input className="font-mono" />
                        </TextField>
                      </div>
                      <div className="md:col-span-4">
                        <TextField
                          fullWidth
                          value={editor.description}
                          onChange={(description) =>
                            updateEditor((p) => ({ ...p, description }))
                          }
                        >
                          <Label>说明</Label>
                          <Input placeholder="面向生产流量或特定团队的路由策略说明" />
                        </TextField>
                      </div>
                      <div className="flex items-end md:col-span-2">
                        <Switch
                          isSelected={editor.enabled}
                          onChange={(enabled) => updateEditor((p) => ({ ...p, enabled }))}
                        >
                          <Switch.Control>
                            <Switch.Thumb />
                          </Switch.Control>
                          <Switch.Content>
                            <Label>启用分组</Label>
                          </Switch.Content>
                        </Switch>
                      </div>
                    </div>

                    <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
                      <div>
                        <h2 className="text-sm font-semibold text-foreground">路由策略</h2>
                        <p className="text-xs text-muted">
                          在自动概率最优调度（默认）与手动优先级权重之间一键切换
                        </p>
                      </div>
                      <div className="flex items-center gap-1.5">
                        <Chip size="sm" variant="soft" color="default" className="tabular-nums">
                          当前可用密钥：{activeGroup.effectiveKeyCount ?? 0} 把
                        </Chip>
                      </div>
                    </div>

                <RoutingStrategyPicker
                  value={editor.routingStrategy}
                  onChange={(routingStrategy) =>
                    updateEditor((p) => ({ ...p, routingStrategy }))
                  }
                />

                {/* Group Schedulable Model Rules */}
                <div className="mt-5 border-t border-border/60 pt-5">
                  <ModelPickerField
                    label="分组可调度模型规则"
                    description="限制该分组允许调度的模型范围，支持从全部已配置渠道候选池勾选或手动添加通配规则"
                    value={editor.modelAllowlist}
                    onChange={(modelAllowlist) =>
                      updateEditor((p) => ({ ...p, modelAllowlist }))
                    }
                    availableModels={allUpstreamModels}
                    emptySelectionText="留空表示不限制模型（允许调度绑定渠道与密钥支持的全部模型）"
                  />
                </div>
              </Card>

              {/* Advanced Execution Parameters */}
              <Card className="border border-border/80 bg-surface p-5 shadow-xs">
                <div className="mb-4 flex items-center gap-2.5">
                  <div className="metric-card__icon metric-card__icon--warning">
                    <Sliders className="size-4" />
                  </div>
                  <div>
                    <h2 className="text-base font-semibold text-foreground">
                      故障转移与高可用策略
                    </h2>
                    <p className="text-xs text-muted">
                      配置跨协议自动转换、会话缓存粘性、慢请求并发对冲与异常密钥隔离阈值
                    </p>
                  </div>
                </div>

                <div className="grid grid-cols-1 gap-4 md:grid-cols-2 xl:grid-cols-3">
                  <div className="flex flex-col gap-3 rounded-xl border border-border/70 bg-surface-secondary/50 p-3.5">
                    <Switch
                      isSelected={editor.allowCrossProtocol}
                      onChange={(allowCrossProtocol) =>
                        updateEditor((p) => ({ ...p, allowCrossProtocol }))
                      }
                    >
                      <Switch.Control>
                        <Switch.Thumb />
                      </Switch.Control>
                      <Switch.Content>
                        <Label>允许跨协议转换兜底</Label>
                        <Description>
                          同协议渠道不可用时，自动转换为其他协议格式转发
                        </Description>
                      </Switch.Content>
                    </Switch>

                    <Switch
                      isSelected={editor.stickyEnabled}
                      onChange={(stickyEnabled) =>
                        updateEditor((p) => ({ ...p, stickyEnabled }))
                      }
                    >
                      <Switch.Control>
                        <Switch.Thumb />
                      </Switch.Control>
                      <Switch.Content>
                        <Label>启用会话缓存粘性</Label>
                        <Description>
                          优先复用同一对话上次命中的密钥，提升上下文缓存命中率
                        </Description>
                      </Switch.Content>
                    </Switch>
                  </div>

                  <div className="flex flex-col gap-3 rounded-xl border border-border/70 bg-surface-secondary/50 p-3.5">
                    <Switch
                      isSelected={editor.hedgeEnabled}
                      onChange={(hedgeEnabled) =>
                        updateEditor((p) => ({ ...p, hedgeEnabled }))
                      }
                    >
                      <Switch.Control>
                        <Switch.Thumb />
                      </Switch.Control>
                      <Switch.Content>
                        <Label>开启慢请求并发对冲</Label>
                        <Description>
                          首字超时未返回时并发请求备选密钥，取最快响应返回
                        </Description>
                      </Switch.Content>
                    </Switch>

                    <NumberField
                      fullWidth
                      minValue={500}
                      maxValue={120000}
                      step={500}
                      value={editor.firstContentTimeoutMs}
                      onChange={(v) =>
                        updateEditor((p) => ({
                          ...p,
                          firstContentTimeoutMs: v ?? 15000,
                        }))
                      }
                    >
                      <Label>首字超时阈值 (ms)</Label>
                      <NumberField.Group>
                        <NumberField.DecrementButton />
                        <NumberField.Input />
                        <NumberField.IncrementButton />
                      </NumberField.Group>
                    </NumberField>
                  </div>

                  <div className="flex flex-col gap-3 rounded-xl border border-border/70 bg-surface-secondary/50 p-3.5">
                    <NumberField
                      fullWidth
                      minValue={0}
                      maxValue={10}
                      step={1}
                      value={editor.maxSwitches}
                      onChange={(v) =>
                        updateEditor((p) => ({ ...p, maxSwitches: v ?? 3 }))
                      }
                    >
                      <Label>最大故障切换次数</Label>
                      <NumberField.Group>
                        <NumberField.DecrementButton />
                        <NumberField.Input />
                        <NumberField.IncrementButton />
                      </NumberField.Group>
                    </NumberField>

                    <NumberField
                      fullWidth
                      minValue={0}
                      maxValue={50}
                      step={1}
                      value={editor.outlierMaxEjectionPct}
                      onChange={(v) =>
                        updateEditor((p) => ({
                          ...p,
                          outlierMaxEjectionPct: v ?? 10,
                        }))
                      }
                    >
                      <Label>异常密钥最大隔离比例 (%)</Label>
                      <NumberField.Group>
                        <NumberField.DecrementButton />
                        <NumberField.Input />
                        <NumberField.IncrementButton />
                      </NumberField.Group>
                    </NumberField>
                  </div>
                </div>

                {/* Queue Policy & Multi-level Overflow/Fallback Scheduling */}
                <div className="mt-5 flex flex-col gap-5 border-t border-border/60 pt-5">
                  <div>
                    <h3 className="text-sm font-semibold text-foreground">
                      满载排队策略与粘性等待
                    </h3>
                    <p className="text-xs text-muted">
                      控制上游并发槽位全部占满时的排队队列行为、超时上限以及会话粘性密钥的短暂等待时间
                    </p>
                  </div>

                  <div className="grid grid-cols-1 gap-3 md:grid-cols-2 xl:grid-cols-4">
                    <Select
                      fullWidth
                      value={editor.queuePolicy}
                      onChange={(val) => {
                        if (val) {
                          updateEditor((p) => ({
                            ...p,
                            queuePolicy: String(val) as QueuePolicy,
                          }));
                        }
                      }}
                    >
                      <Label>满载排队策略</Label>
                      <Select.Trigger>
                        <Select.Value />
                        <Select.Indicator />
                      </Select.Trigger>
                      <Select.Popover>
                        <ListBox>
                          {QUEUE_POLICIES.map((qp) => (
                            <ListBox.Item
                              key={qp}
                              id={qp}
                              textValue={QUEUE_POLICY_META[qp].label}
                            >
                              {QUEUE_POLICY_META[qp].label}
                              <ListBox.ItemIndicator />
                            </ListBox.Item>
                          ))}
                        </ListBox>
                      </Select.Popover>
                    </Select>

                    <NumberField
                      fullWidth
                      minValue={0}
                      maxValue={10000}
                      step={16}
                      isDisabled={editor.queuePolicy === "reject"}
                      value={editor.queueMaxSize}
                      onChange={(v) =>
                        updateEditor((p) => ({ ...p, queueMaxSize: v ?? 128 }))
                      }
                    >
                      <Label>最大队列长度</Label>
                      <NumberField.Group>
                        <NumberField.DecrementButton />
                        <NumberField.Input />
                        <NumberField.IncrementButton />
                      </NumberField.Group>
                    </NumberField>

                    <NumberField
                      fullWidth
                      minValue={0}
                      maxValue={120000}
                      step={500}
                      isDisabled={editor.queuePolicy === "reject"}
                      value={editor.queueTimeoutMs}
                      onChange={(v) =>
                        updateEditor((p) => ({ ...p, queueTimeoutMs: v ?? 2000 }))
                      }
                    >
                      <Label>排队超时 (ms)</Label>
                      <NumberField.Group>
                        <NumberField.DecrementButton />
                        <NumberField.Input />
                        <NumberField.IncrementButton />
                      </NumberField.Group>
                    </NumberField>

                    <NumberField
                      fullWidth
                      minValue={0}
                      maxValue={30000}
                      step={250}
                      isDisabled={!editor.stickyEnabled}
                      value={editor.stickyWaitMs}
                      onChange={(v) =>
                        updateEditor((p) => ({ ...p, stickyWaitMs: v ?? 1500 }))
                      }
                    >
                      <Label>粘性等待 (ms)</Label>
                      <NumberField.Group>
                        <NumberField.DecrementButton />
                        <NumberField.Input />
                        <NumberField.IncrementButton />
                      </NumberField.Group>
                    </NumberField>
                  </div>

                  {/* Cross-group Overflow Chain */}
                  <div className="flex flex-col gap-2.5 rounded-xl border border-border/70 bg-surface-secondary/40 p-4">
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <div>
                        <h4 className="text-sm font-semibold text-foreground">
                          跨分组溢出链 ({editor.fallbackGroupIds.length})
                        </h4>
                        <p className="text-xs text-muted">
                          当本分组无可用密钥或全部冷却时，按顺序依次溢出至下方主备兜底分组
                        </p>
                      </div>

                      {(availableFallbackGroups.length > 0 || fallbackSearch.trim() !== "") && (
                        <div className="flex flex-wrap items-center gap-2">
                          {groups.length > 8 && (
                            <SearchField
                              aria-label="筛选兜底分组"
                              variant="secondary"
                              className="w-[160px]"
                              value={fallbackSearch}
                              onChange={setFallbackSearch}
                            >
                              <SearchField.Group>
                                <SearchField.SearchIcon />
                                <SearchField.Input placeholder="筛选兜底…" />
                                <SearchField.ClearButton />
                              </SearchField.Group>
                            </SearchField>
                          )}
                          <Select
                            aria-label="选择要添加的溢出兜底分组"
                            placeholder="添加兜底分组…"
                            className="w-[210px]"
                            value={addFallbackGroupId || null}
                            onChange={(v) => setAddFallbackGroupId(v ? String(v) : "")}
                          >
                            <Select.Trigger>
                              <Select.Value />
                              <Select.Indicator />
                            </Select.Trigger>
                            <Select.Popover>
                              <ListBox className="max-h-64 overflow-y-auto">
                                {availableFallbackGroups.map((g) => {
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
                          <Button
                            size="sm"
                            variant="secondary"
                            isDisabled={!addFallbackGroupId}
                            onPress={() => {
                              if (!addFallbackGroupId) return;
                              updateEditor((p) => ({
                                ...p,
                                fallbackGroupIds: [
                                  ...p.fallbackGroupIds,
                                  addFallbackGroupId,
                                ],
                              }));
                              setAddFallbackGroupId("");
                              setFallbackSearch("");
                            }}
                          >
                            <Plus className="size-3.5" />
                            加入溢出链
                          </Button>
                        </div>
                      )}
                    </div>

                    {editor.fallbackGroupIds.length === 0 ? (
                      <div className="rounded-lg border border-dashed border-border/70 px-3 py-2.5 text-xs text-muted">
                        未配置跨分组溢出链（本分组无可用密钥时直接返回失败）
                      </div>
                    ) : (
                      <div className="flex flex-wrap items-center gap-2">
                        {editor.fallbackGroupIds.map((gid, idx) => {
                          const target = groupById.get(gid);
                          const showDistinctSlug =
                            target && target.slug.trim() !== target.name.trim();
                          return (
                            <div
                              key={gid}
                              className="inline-flex items-center gap-1.5 rounded-xl border border-accent/35 bg-surface px-2.5 py-1.5 text-xs shadow-2xs"
                            >
                              <Chip size="sm" variant="soft" color="accent" className="font-mono">
                                #{idx + 1}
                              </Chip>
                              <span className="font-medium text-foreground">
                                {target?.name ?? gid}
                              </span>
                              {showDistinctSlug && (
                                <span className="font-mono text-[11px] text-muted">
                                  ({target.slug})
                                </span>
                              )}
                              <div className="ml-1 flex items-center gap-0.5">
                                <Button
                                  isIconOnly
                                  size="sm"
                                  variant="ghost"
                                  className="size-6 min-w-6"
                                  isDisabled={idx === 0}
                                  aria-label={`上移溢出分组 ${target?.name ?? gid}`}
                                  onPress={() =>
                                    updateEditor((p) => {
                                      const next = [...p.fallbackGroupIds];
                                      const [moved] = next.splice(idx, 1);
                                      next.splice(idx - 1, 0, moved!);
                                      return { ...p, fallbackGroupIds: next };
                                    })
                                  }
                                >
                                  <ArrowUp className="size-3" />
                                </Button>
                                <Button
                                  isIconOnly
                                  size="sm"
                                  variant="ghost"
                                  className="size-6 min-w-6"
                                  isDisabled={idx === editor.fallbackGroupIds.length - 1}
                                  aria-label={`下移溢出分组 ${target?.name ?? gid}`}
                                  onPress={() =>
                                    updateEditor((p) => {
                                      const next = [...p.fallbackGroupIds];
                                      const [moved] = next.splice(idx, 1);
                                      next.splice(idx + 1, 0, moved!);
                                      return { ...p, fallbackGroupIds: next };
                                    })
                                  }
                                >
                                  <ArrowDown className="size-3" />
                                </Button>
                                <Button
                                  isIconOnly
                                  size="sm"
                                  variant="ghost"
                                  className="size-6 min-w-6"
                                  aria-label={`移除溢出分组 ${target?.name ?? gid}`}
                                  onPress={() =>
                                    updateEditor((p) => ({
                                      ...p,
                                      fallbackGroupIds: p.fallbackGroupIds.filter(
                                        (id) => id !== gid,
                                      ),
                                    }))
                                  }
                                >
                                  <Xmark className="size-3 text-danger" />
                                </Button>
                              </div>
                            </div>
                          );
                        })}
                      </div>
                    )}
                  </div>

                  {/* Model Fallbacks & Context Fallbacks Key-Value Editors */}
                  <div className="grid grid-cols-1 gap-4 xl:grid-cols-2">
                    {/* Cross-Model Fallback Chain */}
                    <div className="flex flex-col gap-3 rounded-xl border border-border/70 bg-surface-secondary/40 p-4">
                      <div className="flex items-center justify-between gap-2">
                        <div>
                          <h4 className="text-sm font-semibold text-foreground">
                            跨模型降级链
                          </h4>
                          <p className="text-xs text-muted">
                            原模型无可用候选时，按顺序尝试逗号分隔的备选降级模型
                          </p>
                        </div>
                        <Button
                          size="sm"
                          variant="secondary"
                          onPress={() =>
                            updateEditor((p) => ({
                              ...p,
                              modelFallbackRows: [
                                ...p.modelFallbackRows,
                                { source: "", targetsText: "" },
                              ],
                            }))
                          }
                        >
                          <Plus className="size-3.5" />
                          添加降级
                        </Button>
                      </div>

                      {editor.modelFallbackRows.length === 0 ? (
                        <div className="rounded-lg border border-dashed border-border/70 px-3 py-2.5 text-xs text-muted">
                          暂无跨模型降级规则，例如将 claude-opus-4-1 降级为 claude-sonnet-4-20250514
                        </div>
                      ) : (
                        <div className="flex flex-col gap-2">
                          {editor.modelFallbackRows.map((row, idx) => (
                            <div
                              key={idx}
                              className="grid grid-cols-1 items-center gap-2 sm:grid-cols-12"
                            >
                              <div className="sm:col-span-5">
                                <TextField
                                  fullWidth
                                  aria-label={`跨模型降级原模型 ${idx + 1}`}
                                  value={row.source}
                                  onChange={(source) =>
                                    updateEditor((p) => ({
                                      ...p,
                                      modelFallbackRows: p.modelFallbackRows.map(
                                        (item, i) =>
                                          i === idx ? { ...item, source } : item,
                                      ),
                                    }))
                                  }
                                >
                                  <Input
                                    placeholder="原模型（如 claude-opus-4-1）"
                                    className="font-mono text-xs"
                                  />
                                </TextField>
                              </div>
                              <div className="sm:col-span-6">
                                <TextField
                                  fullWidth
                                  aria-label={`跨模型降级目标链 ${idx + 1}`}
                                  value={row.targetsText}
                                  onChange={(targetsText) =>
                                    updateEditor((p) => ({
                                      ...p,
                                      modelFallbackRows: p.modelFallbackRows.map(
                                        (item, i) =>
                                          i === idx
                                            ? { ...item, targetsText }
                                            : item,
                                      ),
                                    }))
                                  }
                                >
                                  <Input
                                    placeholder="降级目标链（逗号分隔）"
                                    className="font-mono text-xs"
                                  />
                                </TextField>
                              </div>
                              <div className="flex justify-end sm:col-span-1">
                                <Button
                                  isIconOnly
                                  size="sm"
                                  variant="ghost"
                                  aria-label={`删除降级规则 ${idx + 1}`}
                                  onPress={() =>
                                    updateEditor((p) => ({
                                      ...p,
                                      modelFallbackRows: p.modelFallbackRows.filter(
                                        (_, i) => i !== idx,
                                      ),
                                    }))
                                  }
                                >
                                  <TrashBin className="size-3.5 text-danger" />
                                </Button>
                              </div>
                            </div>
                          ))}
                        </div>
                      )}
                    </div>

                    {/* Context Exceeded Large-Window Mapping */}
                    <div className="flex flex-col gap-3 rounded-xl border border-border/70 bg-surface-secondary/40 p-4">
                      <div className="flex items-center justify-between gap-2">
                        <div>
                          <h4 className="text-sm font-semibold text-foreground">
                            上下文超限大窗口映射
                          </h4>
                          <p className="text-xs text-muted">
                            上游返回上下文超限时，自动重写为更大上下文窗口的目标模型重试
                          </p>
                        </div>
                        <Button
                          size="sm"
                          variant="secondary"
                          onPress={() =>
                            updateEditor((p) => ({
                              ...p,
                              contextFallbackRows: [
                                ...p.contextFallbackRows,
                                { source: "", target: "" },
                              ],
                            }))
                          }
                        >
                          <Plus className="size-3.5" />
                          添加映射
                        </Button>
                      </div>

                      {editor.contextFallbackRows.length === 0 ? (
                        <div className="rounded-lg border border-dashed border-border/70 px-3 py-2.5 text-xs text-muted">
                          暂无大窗口兜底映射，例如将 gpt-4o 映射至 gemini-2.5-pro
                        </div>
                      ) : (
                        <div className="flex flex-col gap-2">
                          {editor.contextFallbackRows.map((row, idx) => (
                            <div
                              key={idx}
                              className="grid grid-cols-1 items-center gap-2 sm:grid-cols-12"
                            >
                              <div className="sm:col-span-5">
                                <TextField
                                  fullWidth
                                  aria-label={`上下文超限源模型 ${idx + 1}`}
                                  value={row.source}
                                  onChange={(source) =>
                                    updateEditor((p) => ({
                                      ...p,
                                      contextFallbackRows:
                                        p.contextFallbackRows.map((item, i) =>
                                          i === idx ? { ...item, source } : item,
                                        ),
                                    }))
                                  }
                                >
                                  <Input
                                    placeholder="触发模型（如 gpt-4o）"
                                    className="font-mono text-xs"
                                  />
                                </TextField>
                              </div>
                              <div className="sm:col-span-6">
                                <TextField
                                  fullWidth
                                  aria-label={`大窗口目标模型 ${idx + 1}`}
                                  value={row.target}
                                  onChange={(target) =>
                                    updateEditor((p) => ({
                                      ...p,
                                      contextFallbackRows:
                                        p.contextFallbackRows.map((item, i) =>
                                          i === idx ? { ...item, target } : item,
                                        ),
                                    }))
                                  }
                                >
                                  <Input
                                    placeholder="大窗口模型（如 gemini-2.5-pro）"
                                    className="font-mono text-xs"
                                  />
                                </TextField>
                              </div>
                              <div className="flex justify-end sm:col-span-1">
                                <Button
                                  isIconOnly
                                  size="sm"
                                  variant="ghost"
                                  aria-label={`删除大窗口映射 ${idx + 1}`}
                                  onPress={() =>
                                    updateEditor((p) => ({
                                      ...p,
                                      contextFallbackRows:
                                        p.contextFallbackRows.filter(
                                          (_, i) => i !== idx,
                                        ),
                                    }))
                                  }
                                >
                                  <TrashBin className="size-3.5 text-danger" />
                                </Button>
                              </div>
                            </div>
                          ))}
                        </div>
                      )}
                    </div>
                  </div>
                </div>
              </Card>

              {/* Upstream Bindings Card with Auto/Manual Strategy Linkage + Direct Key Bindings Summary */}
              <Card className="border border-border/80 bg-surface p-5 shadow-xs">
                <div className="mb-4 flex flex-wrap items-center justify-between gap-3">
                  <div>
                    <h2 className="text-base font-semibold text-foreground">
                      绑定上游供应商 ({editor.bindings.length})
                    </h2>
                    <p className="text-xs text-muted">
                      配置整渠道绑定与手动模式下的优先级/权重；支持与单密钥直接绑定组合调度
                    </p>
                  </div>

                  {availableUpstreams.length > 0 && (
                    <div className="flex items-center gap-2">
                      <Select
                        aria-label="选择要绑定的上游供应商"
                        placeholder="选择上游添加绑定"
                        className="w-[220px]"
                        value={addUpstreamId || null}
                        onChange={(v) => setAddUpstreamId(v ? String(v) : "")}
                      >
                        <Select.Trigger>
                          <Select.Value />
                          <Select.Indicator />
                        </Select.Trigger>
                        <Select.Popover>
                          <ListBox>
                            {availableUpstreams.map((u) => (
                              <ListBox.Item key={u.id} id={u.id} textValue={u.name}>
                                {u.name}
                                <ListBox.ItemIndicator />
                              </ListBox.Item>
                            ))}
                          </ListBox>
                        </Select.Popover>
                      </Select>

                      <Button
                        size="sm"
                        variant="secondary"
                        isDisabled={!addUpstreamId}
                        onPress={() => {
                          if (!addUpstreamId) return;
                          updateEditor((p) => ({
                            ...p,
                            bindings: [
                              ...p.bindings,
                              {
                                upstreamId: addUpstreamId,
                                priorityOverride: null,
                                weightOverride: null,
                                modelRewrites: {},
                              },
                            ],
                          }));
                          setAddUpstreamId("");
                        }}
                      >
                        <Plus className="size-3.5" />
                        绑定上游
                      </Button>
                    </div>
                  )}
                </div>

                {/* Live Linkage Banner */}
                <Alert
                  status={isAuto ? "accent" : "success"}
                  className="mb-4"
                  data-testid="strategy-binding-linkage-banner"
                >
                  <Alert.Indicator />
                  <Alert.Content>
                    <Alert.Title>
                      {isAuto
                        ? "当前自动策略下忽略静态优先级与权重"
                        : "当前手动策略已启用静态优先级与权重"}
                    </Alert.Title>
                    <Alert.Description>
                      {isAuto
                        ? "上方已选择「自动」路由目标，下方优先级与权重字段自动弱化不生效；切换至右侧「手动」卡片即可恢复编辑生效。"
                        : "系统将按优先级数字升序依次尝试各上游，并在同一优先级内按权重比例加权随机挑选。"}
                    </Alert.Description>
                  </Alert.Content>
                </Alert>

                {editor.bindings.length === 0 ? (
                  <div className="rounded-xl border border-dashed border-border p-6 text-center text-sm text-muted">
                    当前分组尚未整渠道绑定上游供应商，可从右上角选择绑定，或在「上游渠道」页将单把密钥直接归入本分组。
                  </div>
                ) : (
                  <div className="flex flex-col gap-3">
                    {editor.bindings.map((binding, idx) => {
                      const upstream = upstreamById.get(binding.upstreamId);
                      return (
                        <div
                          key={binding.upstreamId}
                          className="grid grid-cols-1 items-center gap-3 rounded-xl border border-border/70 bg-surface-secondary/40 p-3.5 lg:grid-cols-12"
                        >
                          <div className="flex flex-col gap-1 lg:col-span-4">
                            <div className="flex items-center gap-2">
                              <span className="font-medium text-foreground">
                                {upstream?.name ?? binding.upstreamId}
                              </span>
                              {upstream && <ProtocolChip protocol={upstream.protocol} />}
                            </div>
                            <span className="text-xs text-muted">
                              {upstream
                                ? `${upstream.keys.length} 把密钥${
                                    upstream.costMultiplier !== 1
                                      ? ` · 渠道系数 ×${formatMultiplierCompact(upstream.costMultiplier)}`
                                      : ""
                                  }`
                                : "上游详情加载中"}
                            </span>
                          </div>

                          <div
                            className={`transition-opacity lg:col-span-3 ${
                              isAuto ? "opacity-45" : "opacity-100"
                            }`}
                            data-testid={`binding-priority-field-${idx}`}
                            data-dimmed={isAuto ? "true" : "false"}
                          >
                            <TextField
                              fullWidth
                              isDisabled={isAuto}
                              value={
                                binding.priorityOverride != null
                                  ? String(binding.priorityOverride)
                                  : ""
                              }
                              onChange={(val) => {
                                const n = val.trim() ? Number(val) : null;
                                updateEditor((p) => ({
                                  ...p,
                                  bindings: p.bindings.map((item, i) =>
                                    i === idx
                                      ? {
                                          ...item,
                                          priorityOverride:
                                            n !== null && Number.isFinite(n)
                                              ? Math.round(n)
                                              : null,
                                        }
                                      : item,
                                  ),
                                }));
                              }}
                            >
                              <Label className="text-xs">
                                优先级 {isAuto ? "(自动忽略)" : "(生效)"}
                              </Label>
                              <Input
                                placeholder={
                                  upstream
                                    ? `继承 P${upstream.defaultPriority}`
                                    : "继承"
                                }
                              />
                            </TextField>
                          </div>

                          <div
                            className={`transition-opacity lg:col-span-3 ${
                              isAuto ? "opacity-45" : "opacity-100"
                            }`}
                            data-testid={`binding-weight-field-${idx}`}
                            data-dimmed={isAuto ? "true" : "false"}
                          >
                            <TextField
                              fullWidth
                              isDisabled={isAuto}
                              value={
                                binding.weightOverride != null
                                  ? String(binding.weightOverride)
                                  : ""
                              }
                              onChange={(val) => {
                                const n = val.trim() ? Number(val) : null;
                                updateEditor((p) => ({
                                  ...p,
                                  bindings: p.bindings.map((item, i) =>
                                    i === idx
                                      ? {
                                          ...item,
                                          weightOverride:
                                            n !== null && Number.isFinite(n)
                                              ? Math.round(n)
                                              : null,
                                        }
                                      : item,
                                  ),
                                }));
                              }}
                            >
                              <Label className="text-xs">
                                权重 {isAuto ? "(自动忽略)" : "(生效)"}
                              </Label>
                              <Input
                                placeholder={
                                  upstream
                                    ? `继承 W${upstream.defaultWeight}`
                                    : "继承"
                                }
                              />
                            </TextField>
                          </div>

                          <div className="flex items-center justify-end gap-2 lg:col-span-2">
                            {isAuto ? (
                              <Chip size="sm" variant="soft" color="default">
                                自动调度
                              </Chip>
                            ) : (
                              <Chip size="sm" variant="soft" color="accent">
                                手动权重
                              </Chip>
                            )}
                            <Button
                              isIconOnly
                              size="sm"
                              variant="ghost"
                              aria-label={`解绑 ${upstream?.name ?? binding.upstreamId}`}
                              onPress={() =>
                                updateEditor((p) => ({
                                  ...p,
                                  bindings: p.bindings.filter((_, i) => i !== idx),
                                }))
                              }
                            >
                              <TrashBin className="size-3.5 text-danger" />
                            </Button>
                          </div>
                        </div>
                      );
                    })}
                  </div>
                )}

                {/* Direct Key-Level Bindings Summary */}
                <div className="mt-5 border-t border-border/60 pt-4">
                  <div className="mb-2.5 flex flex-wrap items-center justify-between gap-2">
                    <div className="flex items-center gap-2">
                      <Key className="size-4 text-accent" />
                      <h3 className="text-sm font-semibold text-foreground">
                        单密钥直接绑定 ({directBoundKeys.length})
                      </h3>
                    </div>
                    <span className="text-xs text-muted">
                      可在「上游渠道」页通过单密钥编辑或 New-API 分组同步将特定密钥专属绑定至本分组
                    </span>
                  </div>

                  {directBoundKeys.length === 0 ? (
                    <div className="rounded-xl border border-dashed border-border/70 bg-surface-secondary/30 px-4 py-3 text-xs text-muted">
                      暂无单密钥直接绑定；当前分组使用上方整渠道绑定的密钥池（排除已专属指定到其他分组的密钥）。
                    </div>
                  ) : (
                    <div className="grid grid-cols-1 gap-2 sm:grid-cols-2 xl:grid-cols-3">
                      {directBoundKeys.map(({ key, upstream }) => {
                        const upstreamCoef =
                          upstream.costMultiplier > 0 ? upstream.costMultiplier : 1;
                        const groupMult =
                          key.groupMultiplier > 0 ? key.groupMultiplier : 1;
                        const effectiveCost =
                          key.effectiveCostMultiplier > 0
                            ? key.effectiveCostMultiplier
                            : upstreamCoef * groupMult;
                        return (
                          <div
                            key={key.id}
                            className="flex items-center justify-between gap-2 rounded-xl border border-border/70 bg-surface-secondary/40 px-3 py-2 text-xs"
                          >
                            <div className="min-w-0">
                              <div className="flex flex-wrap items-center gap-1.5">
                                <span className="truncate font-medium text-foreground">
                                  {key.name}
                                </span>
                                {key.managedSource === "new_api" && (
                                  <Chip size="sm" variant="soft" color="accent">
                                    受管
                                  </Chip>
                                )}
                                {!key.enabled && (
                                  <Chip size="sm" variant="soft" color="warning">
                                    已停用
                                  </Chip>
                                )}
                              </div>
                              <div className="mt-0.5 flex flex-wrap items-center gap-1.5 text-[11px] text-muted">
                                <span className="truncate">{upstream.name}</span>
                                <span>·</span>
                                <span className="font-mono tabular-nums">
                                  ×{formatMultiplierCompact(effectiveCost)}
                                  {upstreamCoef !== 1
                                    ? ` (${formatMultiplierCompact(upstreamCoef)}×${formatMultiplierCompact(groupMult)})`
                                    : ""}
                                  {key.upstreamGroup ? ` · ${key.upstreamGroup}` : ""}
                                </span>
                              </div>
                            </div>
                            <HealthTierChip tier={key.tier} />
                          </div>
                        );
                      })}
                    </div>
                  )}
                </div>
              </Card>

              {/* Interactive Route Simulator */}
              <RouteSimulatorPanel
                group={activeGroup}
                suggestedModels={suggestedModels}
              />
                </div>
              </>
            )}
          </div>
        </div>
      )}

      {/* Create Route Group Drawer */}
      <Drawer.Backdrop isOpen={createOpen} onOpenChange={setCreateOpen} variant="blur">
        <Drawer.Content placement="right">
          <Drawer.Dialog className="drawer-dialog drawer-dialog--lg">
            <Drawer.CloseTrigger />
            <Drawer.Header>
              <Drawer.Heading>新建路由分组</Drawer.Heading>
            </Drawer.Header>
            <Drawer.Body className="flex flex-col gap-4 py-2">
              <TextField fullWidth isRequired value={newName} onChange={setNewName}>
                <Label>分组名称</Label>
                <Input placeholder="例如：高可用生产组" />
              </TextField>

              <TextField fullWidth isRequired value={newSlug} onChange={setNewSlug}>
                <Label>分组标识 (Slug)</Label>
                <Input placeholder="例如：prod-ha" className="font-mono" />
              </TextField>

              <TextField fullWidth value={newDesc} onChange={setNewDesc}>
                <Label>描述（可选）</Label>
                <Input placeholder="简要说明该分组的使用场景" />
              </TextField>

              <Select
                fullWidth
                value={newStrategy}
                onChange={(v) => {
                  if (v) setNewStrategy(String(v) as RoutingStrategy);
                }}
              >
                <Label>初始路由策略</Label>
                <Select.Trigger>
                  <Select.Value />
                  <Select.Indicator />
                </Select.Trigger>
                <Select.Popover>
                  <ListBox>
                    <ListBox.Item id="auto_cost" textValue="自动：价格优先（推荐）">
                      自动：价格优先（推荐）
                      <ListBox.ItemIndicator />
                    </ListBox.Item>
                    <ListBox.Item id="auto_success" textValue="自动：成功率优先">
                      自动：成功率优先
                      <ListBox.ItemIndicator />
                    </ListBox.Item>
                    <ListBox.Item id="auto_speed" textValue="自动：首字速度优先">
                      自动：首字速度优先
                      <ListBox.ItemIndicator />
                    </ListBox.Item>
                    <ListBox.Item id="manual" textValue="手动：优先级与权重">
                      手动：优先级与权重
                      <ListBox.ItemIndicator />
                    </ListBox.Item>
                  </ListBox>
                </Select.Popover>
              </Select>
            </Drawer.Body>
            <Drawer.Footer>
              <Button slot="close" variant="tertiary">
                取消
              </Button>
              <Button
                variant="primary"
                isPending={createGroupMutation.isPending}
                onPress={handleCreateGroup}
              >
                创建分组
              </Button>
            </Drawer.Footer>
          </Drawer.Dialog>
        </Drawer.Content>
      </Drawer.Backdrop>

      <ModelPricesDrawer isOpen={pricesOpen} onOpenChange={setPricesOpen} />

      <ConfirmDeleteDialog
        isOpen={deleteTarget !== null}
        onOpenChange={(open) => {
          if (!open) setDeleteTarget(null);
        }}
        title={`删除路由分组「${deleteTarget?.name ?? ""}」？`}
        description="删除后该分组配置与上游绑定将被移除，关联的下游密钥请重新指定默认分组。"
        isPending={deleteGroupMutation.isPending}
        onConfirm={async () => {
          if (deleteTarget) {
            await deleteGroupMutation.mutateAsync(deleteTarget.id);
          }
        }}
      />

      <UnsavedChangesBar
        isDirty={dirty}
        isSaving={saveGroupMutation.isPending}
        message="当前路由分组有未保存的配置更改"
        onDiscard={handleDiscard}
        onSave={handleSave}
      />

      {unsavedGuard.guardDialog}
    </div>
  );
}
