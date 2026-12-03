import { useCallback, useMemo, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { createColumnHelper } from "@tanstack/react-table";
import {
  Alert,
  Button,
  Card,
  Checkbox,
  Chip,
  Description,
  Drawer,
  Input,
  InputGroup,
  Label,
  ListBox,
  Modal,
  NumberField,
  SearchField,
  Select,
  Switch,
  TextField,
  Tooltip,
  toast,
} from "@heroui/react";
import {
  Check,
  Copy,
  Key,
  Pencil,
  Plus,
  TrashBin,
} from "@gravity-ui/icons";
import {
  apiClient,
  unwrapData,
  unwrapVoid,
  type ClientKeyCreateResponse,
  type ClientKeyUpsertRequest,
  type ClientKeyView,
} from "../api/client";
import {
  formatCompactNumber,
  formatDateTime,
} from "../lib/format";
import { useUnsavedGuard } from "../lib/useUnsavedGuard";
import { DataTable } from "../components/common/DataTable";
import { ConfirmDeleteDialog } from "../components/common/ConfirmDeleteDialog";
import { UnsavedChangesBar } from "../components/common/UnsavedChangesBar";
import { ModelPickerField } from "../components/domain/ModelPickerField";

interface ClientKeyFormState {
  name: string;
  defaultGroupId: string;
  allowedGroupIds: string[];
  modelAllowlist: string[];
  maxConcurrency: number;
  rpmLimit: number;
  tpmLimit: number;
  enabled: boolean;
}

const DEFAULT_FORM: ClientKeyFormState = {
  name: "",
  defaultGroupId: "",
  allowedGroupIds: [],
  modelAllowlist: [],
  maxConcurrency: 0,
  rpmLimit: 0,
  tpmLimit: 0,
  enabled: true,
};

const keyColumnHelper = createColumnHelper<ClientKeyView>();

export function ClientKeysPage() {
  const queryClient = useQueryClient();
  const [search, setSearch] = useState("");
  const [drawerOpen, setDrawerOpen] = useState(false);
  const [editingKey, setEditingKey] = useState<ClientKeyView | null>(null);
  const [form, setForm] = useState<ClientKeyFormState>(DEFAULT_FORM);
  const [baselineJson, setBaselineJson] = useState<string>(() =>
    JSON.stringify(DEFAULT_FORM),
  );
  const [createdToken, setCreatedToken] = useState<ClientKeyCreateResponse | null>(null);
  const [copied, setCopied] = useState(false);
  const [deleteTarget, setDeleteTarget] = useState<ClientKeyView | null>(null);

  const keysQuery = useQuery({
    queryKey: ["client-keys"],
    queryFn: async () => {
      const res = await apiClient.GET("/client-keys");
      return unwrapData(res);
    },
  });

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

  const groupNameMap = useMemo(
    () => new Map(groups.map((g) => [g.id, g.name])),
    [groups],
  );

  // Candidate models union from selected groups (or all upstreams when unrestricted / empty)
  const candidateModels = useMemo(() => {
    const allUpstreamModels = new Set<string>();
    for (const u of upstreams) {
      for (const m of u.supportedModels ?? []) {
        if (m.trim()) allUpstreamModels.add(m.trim());
      }
      for (const k of u.keys ?? []) {
        for (const m of k.modelAllowlist ?? []) {
          if (m.trim()) allUpstreamModels.add(m.trim());
        }
      }
    }

    const activeGroupIds = new Set<string>(form.allowedGroupIds);
    if (activeGroupIds.size === 0 && form.defaultGroupId) {
      activeGroupIds.add(form.defaultGroupId);
    }

    if (activeGroupIds.size === 0) {
      return Array.from(allUpstreamModels);
    }

    const scopedModels = new Set<string>();
    const boundUpstreamIds = new Set<string>();
    const boundKeyIds = new Set<string>();

    for (const g of groups) {
      if (!activeGroupIds.has(g.id)) continue;
      for (const m of g.modelAllowlist ?? []) {
        if (m.trim()) scopedModels.add(m.trim());
      }
      for (const b of g.bindings ?? []) {
        boundUpstreamIds.add(b.upstreamId);
      }
      for (const kb of g.keyBindings ?? []) {
        boundKeyIds.add(kb.upstreamKeyId);
      }
    }

    for (const u of upstreams) {
      const channelBound = boundUpstreamIds.has(u.id);
      if (channelBound) {
        for (const m of u.supportedModels ?? []) {
          if (m.trim()) scopedModels.add(m.trim());
        }
      }
      for (const k of u.keys ?? []) {
        const keyExplicitlyInGroup = (k.groupIds ?? []).some((gid) =>
          activeGroupIds.has(gid),
        );
        if (boundKeyIds.has(k.id) || keyExplicitlyInGroup) {
          const models =
            (k.modelAllowlist ?? []).length > 0
              ? k.modelAllowlist
              : u.supportedModels ?? [];
          for (const m of models) {
            if (m.trim()) scopedModels.add(m.trim());
          }
        }
      }
    }

    // Merge scoped models with all upstream models if scoped is empty so user always has candidates
    if (scopedModels.size === 0) {
      return Array.from(allUpstreamModels);
    }
    return Array.from(scopedModels);
  }, [form.allowedGroupIds, form.defaultGroupId, groups, upstreams]);

  const refreshKeys = () => {
    void queryClient.invalidateQueries({ queryKey: ["client-keys"] });
  };

  const createMutation = useMutation({
    mutationFn: async (body: ClientKeyUpsertRequest) => {
      const res = await apiClient.POST("/client-keys", { body });
      return unwrapData(res);
    },
    onSuccess: (created) => {
      setDrawerOpen(false);
      setCopied(false);
      setCreatedToken(created);
      toast.success(`已签发接入密钥「${created.key.name}」`);
      refreshKeys();
    },
    onError: (err) => {
      toast.danger(`创建接入密钥失败：${(err as Error).message}`);
    },
  });

  const updateMutation = useMutation({
    mutationFn: async ({
      id,
      body,
    }: {
      id: string;
      body: ClientKeyUpsertRequest;
    }) => {
      const res = await apiClient.PUT("/client-keys/{clientKeyId}", {
        params: { path: { clientKeyId: id } },
        body,
      });
      return unwrapData(res);
    },
    onSuccess: () => {
      setDrawerOpen(false);
      toast.success("接入密钥权限已更新");
      refreshKeys();
    },
    onError: (err) => {
      toast.danger(`更新接入密钥失败：${(err as Error).message}`);
    },
  });

  const deleteMutation = useMutation({
    mutationFn: async (id: string) => {
      const res = await apiClient.DELETE("/client-keys/{clientKeyId}", {
        params: { path: { clientKeyId: id } },
      });
      unwrapVoid(res);
    },
    onSuccess: () => {
      toast.success("接入密钥已吊销");
      refreshKeys();
    },
    onError: (err) => {
      toast.danger(`吊销失败：${(err as Error).message}`);
    },
  });

  const openCreate = () => {
    const defaultGroup = groups.find((g) => g.slug === "default") ?? groups[0];
    const nextForm: ClientKeyFormState = {
      ...DEFAULT_FORM,
      defaultGroupId: defaultGroup?.id ?? "",
      allowedGroupIds: defaultGroup ? [defaultGroup.id] : [],
    };
    setEditingKey(null);
    setForm(nextForm);
    setBaselineJson(JSON.stringify(nextForm));
    setDrawerOpen(true);
  };

  const openEdit = (item: ClientKeyView) => {
    const nextForm: ClientKeyFormState = {
      name: item.name,
      defaultGroupId: item.defaultGroupId ?? "",
      allowedGroupIds: item.allowedGroupIds ?? [],
      modelAllowlist: item.modelAllowlist ?? [],
      maxConcurrency: item.maxConcurrency,
      rpmLimit: item.rpmLimit ?? 0,
      tpmLimit: item.tpmLimit ?? 0,
      enabled: item.enabled,
    };
    setEditingKey(item);
    setForm(nextForm);
    setBaselineJson(JSON.stringify(nextForm));
    setDrawerOpen(true);
  };

  const handleSubmitAsync = useCallback(async (): Promise<boolean> => {
    if (!form.name.trim()) {
      toast.warning("请填写密钥名称");
      return false;
    }
    const body: ClientKeyUpsertRequest = {
      name: form.name.trim(),
      defaultGroupId: form.defaultGroupId || undefined,
      allowedGroupIds: form.allowedGroupIds,
      modelAllowlist: form.modelAllowlist,
      maxConcurrency: Math.max(0, Math.round(form.maxConcurrency)),
      rpmLimit: Math.max(0, Math.round(form.rpmLimit)),
      tpmLimit: Math.max(0, Math.round(form.tpmLimit)),
      enabled: form.enabled,
    };

    try {
      if (editingKey) {
        await updateMutation.mutateAsync({ id: editingKey.id, body });
      } else {
        await createMutation.mutateAsync(body);
      }
      setBaselineJson(JSON.stringify(form));
      return true;
    } catch {
      return false;
    }
  }, [createMutation, editingKey, form, updateMutation]);

  const handleSubmit = () => {
    void handleSubmitAsync();
  };

  const isDrawerDirty = drawerOpen && JSON.stringify(form) !== baselineJson;

  const unsavedGuard = useUnsavedGuard({
    isDirty: isDrawerDirty,
    onSave: handleSubmitAsync,
    onDiscard: () => {
      setForm(JSON.parse(baselineJson) as ClientKeyFormState);
    },
  });

  const handleCopyToken = async () => {
    if (!createdToken) return;
    try {
      await navigator.clipboard.writeText(createdToken.plaintextToken);
      setCopied(true);
      toast.success("明文令牌已复制到剪贴板");
    } catch {
      toast.warning("请手动选中并复制明文令牌");
    }
  };

  const filteredItems = useMemo(() => {
    const items = keysQuery.data?.items ?? [];
    const q = search.trim().toLowerCase();
    if (!q) return items;
    return items.filter(
      (item) =>
        item.name.toLowerCase().includes(q) ||
        item.tokenPrefix.toLowerCase().includes(q),
    );
  }, [keysQuery.data?.items, search]);

  const columns = useMemo(
    () => [
      keyColumnHelper.accessor("name", {
        header: "密钥名称 / 前缀",
        cell: (info) => {
          const row = info.row.original;
          return (
            <div className="flex flex-col gap-0.5">
              <span className="font-medium text-foreground">{row.name}</span>
              <code className="w-fit rounded bg-default/70 px-1.5 py-0.5 font-mono text-[11px] text-muted">
                {row.tokenPrefix}
              </code>
            </div>
          );
        },
      }),
      keyColumnHelper.accessor("enabled", {
        header: "状态",
        enableSorting: false,
        cell: (info) => {
          const row = info.row.original;
          return (
            <Switch
              size="sm"
              aria-label={`启用下游密钥 ${row.name}`}
              isSelected={row.enabled}
              onChange={(enabled) =>
                updateMutation.mutate({
                  id: row.id,
                  body: {
                    name: row.name,
                    defaultGroupId: row.defaultGroupId || undefined,
                    allowedGroupIds: row.allowedGroupIds,
                    modelAllowlist: row.modelAllowlist,
                    maxConcurrency: row.maxConcurrency,
                    rpmLimit: row.rpmLimit ?? 0,
                    tpmLimit: row.tpmLimit ?? 0,
                    enabled,
                  },
                })
              }
            >
              <Switch.Control>
                <Switch.Thumb />
              </Switch.Control>
            </Switch>
          );
        },
      }),
      keyColumnHelper.accessor("allowedGroupIds", {
        header: "允许分组",
        enableSorting: false,
        cell: (info) => {
          const row = info.row.original;
          if (!row.allowedGroupIds || row.allowedGroupIds.length === 0) {
            return (
              <Chip size="sm" variant="soft" color="default">
                全部分组
              </Chip>
            );
          }
          return (
            <div className="flex flex-wrap gap-1">
              {row.allowedGroupIds.map((gid) => (
                <Chip
                  key={gid}
                  size="sm"
                  variant="soft"
                  color={gid === row.defaultGroupId ? "accent" : "default"}
                >
                  {groupNameMap.get(gid) ?? gid}
                </Chip>
              ))}
            </div>
          );
        },
      }),
      keyColumnHelper.accessor("modelAllowlist", {
        header: "模型白名单 / 限速与并发",
        enableSorting: false,
        cell: (info) => {
          const row = info.row.original;
          const allowlist = row.modelAllowlist ?? [];
          const currentRpm = row.currentRpm ?? 0;
          const currentTpm = row.currentTpm ?? 0;
          return (
            <div className="flex flex-col gap-1 text-xs">
              <div className="flex flex-wrap gap-1">
                {allowlist.length === 0 ? (
                  <span className="text-muted">不限模型</span>
                ) : (
                  allowlist.slice(0, 2).map((m) => (
                    <Chip key={m} size="sm" variant="soft" className="font-mono">
                      {m}
                    </Chip>
                  ))
                )}
                {allowlist.length > 2 && (
                  <Chip size="sm" variant="soft">
                    +{allowlist.length - 2}
                  </Chip>
                )}
              </div>
              <div className="flex flex-wrap items-center gap-x-2 gap-y-0.5 font-mono text-[11px] text-muted tabular-nums">
                <span>
                  并发：{row.maxConcurrency > 0 ? row.maxConcurrency : "不限"}
                </span>
                <span>·</span>
                <span className={currentRpm > 0 ? "text-foreground" : undefined}>
                  RPM {currentRpm}
                  {row.rpmLimit > 0 ? `/${row.rpmLimit}` : ""}
                </span>
                {(row.tpmLimit > 0 || currentTpm > 0) && (
                  <>
                    <span>·</span>
                    <span className={currentTpm > 0 ? "text-foreground" : undefined}>
                      TPM {formatCompactNumber(currentTpm)}
                      {row.tpmLimit > 0 ? `/${formatCompactNumber(row.tpmLimit)}` : ""}
                    </span>
                  </>
                )}
              </div>
            </div>
          );
        },
      }),
      keyColumnHelper.accessor("totalRequests", {
        header: "累计请求与 Token",
        cell: (info) => {
          const row = info.row.original;
          return (
            <div className="flex flex-col gap-0.5 text-xs tabular-nums">
              <span className="font-medium text-foreground">
                {formatCompactNumber(row.totalRequests)} 次请求
              </span>
              <span className="text-muted">
                入 {formatCompactNumber(row.totalInputTokens)} · 出{" "}
                {formatCompactNumber(row.totalOutputTokens)}
                {row.totalCacheReadTokens > 0 && (
                  <span className="ml-1 text-success">
                    · 缓存读 {formatCompactNumber(row.totalCacheReadTokens)}
                  </span>
                )}
              </span>
            </div>
          );
        },
      }),
      keyColumnHelper.accessor("lastUsedAt", {
        header: "最近使用",
        cell: (info) => (
          <span className="text-xs text-muted tabular-nums">
            {formatDateTime(info.getValue())}
          </span>
        ),
      }),
      keyColumnHelper.display({
        id: "actions",
        header: "操作",
        cell: (info) => {
          const row = info.row.original;
          return (
            <div className="flex items-center gap-1">
              <Tooltip delay={250}>
                <Button
                  isIconOnly
                  size="sm"
                  variant="ghost"
                  aria-label={`编辑 ${row.name}`}
                  onPress={() => openEdit(row)}
                >
                  <Pencil className="size-3.5" />
                </Button>
                <Tooltip.Content>编辑权限</Tooltip.Content>
              </Tooltip>

              <Tooltip delay={250}>
                <Button
                  isIconOnly
                  size="sm"
                  variant="ghost"
                  aria-label={`吊销 ${row.name}`}
                  onPress={() => setDeleteTarget(row)}
                >
                  <TrashBin className="size-3.5 text-danger" />
                </Button>
                <Tooltip.Content>吊销密钥</Tooltip.Content>
              </Tooltip>
            </div>
          );
        },
      }),
    ],
    [groupNameMap, updateMutation],
  );

  return (
    <div className="flex flex-col gap-5">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h1 className="text-xl font-semibold tracking-tight text-foreground">
            访问密钥
          </h1>
          <p className="mt-0.5 text-sm text-muted">
            签发提供给客户端（Claude Code、Cursor、OpenAI SDK 等）调用网关的 API 密钥，按需限制分组、模型与并发上限
          </p>
        </div>

        <Button variant="primary" onPress={openCreate}>
          <Plus className="size-4" />
          新建密钥
        </Button>
      </div>

      <Card className="border border-border/80 bg-surface p-5 shadow-xs">
        <div className="mb-4 flex flex-wrap items-center justify-between gap-3">
          <div className="flex items-center gap-2 text-sm text-muted">
            <Key className="size-4" />
            <span>共 {filteredItems.length} 个访问密钥</span>
          </div>
          <SearchField
            aria-label="搜索下游接入密钥"
            value={search}
            onChange={setSearch}
            className="w-full sm:w-[260px]"
          >
            <SearchField.Group>
              <SearchField.SearchIcon />
              <SearchField.Input placeholder="按名称或前缀检索…" />
              <SearchField.ClearButton />
            </SearchField.Group>
          </SearchField>
        </div>

        <DataTable
          ariaLabel="下游接入密钥表"
          data={filteredItems}
          columns={columns}
          getRowId={(row) => row.id}
          pageSize={10}
          variant="secondary"
          emptyState="尚未创建下游接入密钥，点击右上角「新建密钥」签发第一个令牌"
        />
      </Card>

      {/* Create / Edit Drawer */}
      <Drawer.Backdrop
        isOpen={drawerOpen}
        onOpenChange={(open) => {
          if (!open) {
            unsavedGuard.confirmOrRun(() => setDrawerOpen(false));
          } else {
            setDrawerOpen(true);
          }
        }}
        variant="blur"
      >
        <Drawer.Content placement="right">
          <Drawer.Dialog className="drawer-dialog drawer-dialog--lg">
            <Drawer.CloseTrigger />
            <Drawer.Header>
              <Drawer.Heading>
                {editingKey ? `编辑接入密钥 · ${editingKey.name}` : "新建下游接入密钥"}
              </Drawer.Heading>
            </Drawer.Header>
            <Drawer.Body className="flex flex-col gap-4 py-2">
              <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
                <TextField
                  fullWidth
                  isRequired
                  value={form.name}
                  onChange={(name) => setForm((p) => ({ ...p, name }))}
                >
                  <Label>密钥名称</Label>
                  <Input placeholder="例如：claude-code-dev" />
                </TextField>

                <NumberField
                  fullWidth
                  minValue={0}
                  maxValue={1000}
                  step={1}
                  value={form.maxConcurrency}
                  onChange={(v) => setForm((p) => ({ ...p, maxConcurrency: v ?? 0 }))}
                >
                  <Label>最大并发数（0 表示不限制）</Label>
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
                  value={form.rpmLimit}
                  onChange={(v) => setForm((p) => ({ ...p, rpmLimit: v ?? 0 }))}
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
                  value={form.tpmLimit}
                  onChange={(v) => setForm((p) => ({ ...p, tpmLimit: v ?? 0 }))}
                >
                  <Label>TPM 上限（每分钟 Token 数，0 不限）</Label>
                  <NumberField.Group>
                    <NumberField.DecrementButton />
                    <NumberField.Input />
                    <NumberField.IncrementButton />
                  </NumberField.Group>
                </NumberField>
              </div>

              {groups.length > 0 && (
                <>
                  <Select
                    fullWidth
                    placeholder="选择默认路由分组"
                    value={form.defaultGroupId || null}
                    onChange={(v) =>
                      setForm((p) => ({ ...p, defaultGroupId: v ? String(v) : "" }))
                    }
                  >
                    <Label>默认路由分组</Label>
                    <Select.Trigger>
                      <Select.Value />
                      <Select.Indicator />
                    </Select.Trigger>
                    <Select.Popover>
                      <ListBox>
                        {groups.map((g) => (
                          <ListBox.Item key={g.id} id={g.id} textValue={g.name}>
                            {g.name} ({g.slug})
                            <ListBox.ItemIndicator />
                          </ListBox.Item>
                        ))}
                      </ListBox>
                    </Select.Popover>
                  </Select>

                  <div className="flex flex-col gap-2">
                    <Label>允许访问的路由分组（全不选表示不限制）</Label>
                    <div className="grid grid-cols-1 gap-2 rounded-xl border border-border/70 bg-surface-secondary/50 p-3 sm:grid-cols-2">
                      {groups.map((g) => {
                        const checked = form.allowedGroupIds.includes(g.id);
                        return (
                          <Checkbox
                            key={g.id}
                            variant="secondary"
                            isSelected={checked}
                            onChange={(next) =>
                              setForm((p) => ({
                                ...p,
                                allowedGroupIds: next
                                  ? [...p.allowedGroupIds, g.id]
                                  : p.allowedGroupIds.filter((id) => id !== g.id),
                              }))
                            }
                          >
                            <Checkbox.Content>
                              <Checkbox.Control>
                                <Checkbox.Indicator />
                              </Checkbox.Control>
                              {g.name}
                            </Checkbox.Content>
                          </Checkbox>
                        );
                      })}
                    </div>
                  </div>
                </>
              )}

              <ModelPickerField
                label="允许模型白名单"
                description="从所选分组或已配置渠道的模型并集中勾选，也可手动输入模型名或通配规则"
                value={form.modelAllowlist}
                onChange={(modelAllowlist) =>
                  setForm((p) => ({ ...p, modelAllowlist }))
                }
                availableModels={candidateModels}
                emptySelectionText="留空表示不限制模型"
              />

              <Switch
                isSelected={form.enabled}
                onChange={(enabled) => setForm((p) => ({ ...p, enabled }))}
              >
                <Switch.Control>
                  <Switch.Thumb />
                </Switch.Control>
                <Switch.Content>
                  <Label>启用该接入密钥</Label>
                  <Description>停用后使用该密钥的请求将立即返回鉴权拒绝</Description>
                </Switch.Content>
              </Switch>
            </Drawer.Body>
            <Drawer.Footer className="flex-col items-stretch gap-2.5">
              <UnsavedChangesBar
                variant="inline"
                isDirty={isDrawerDirty}
                isSaving={createMutation.isPending || updateMutation.isPending}
                message="当前访问密钥存在未保存的权限修改"
                showActions={false}
                onDiscard={() =>
                  setForm(JSON.parse(baselineJson) as ClientKeyFormState)
                }
                onSave={handleSubmitAsync}
              />
              <div className="flex justify-end gap-2">
                <Button
                  variant="tertiary"
                  onPress={() =>
                    unsavedGuard.confirmOrRun(() => setDrawerOpen(false))
                  }
                >
                  取消
                </Button>
                <Button
                  variant="primary"
                  isPending={createMutation.isPending || updateMutation.isPending}
                  onPress={handleSubmit}
                >
                  {editingKey ? "保存修改" : "生成密钥"}
                </Button>
              </div>
            </Drawer.Footer>
          </Drawer.Dialog>
        </Drawer.Content>
      </Drawer.Backdrop>

      {/* One-time Plaintext Token Modal */}
      <Modal.Backdrop
        isOpen={createdToken !== null}
        onOpenChange={(open) => {
          if (!open) setCreatedToken(null);
        }}
        isDismissable={false}
        variant="blur"
      >
        <Modal.Container placement="center" size="md">
          <Modal.Dialog>
            <Modal.Header>
              <Modal.Icon className="bg-success-soft text-success-soft-foreground">
                <Key className="size-5" />
              </Modal.Icon>
              <Modal.Heading>请立即保存您的接入密钥</Modal.Heading>
            </Modal.Header>
            <Modal.Body className="flex flex-col gap-3">
              <Alert status="warning">
                <Alert.Indicator />
                <Alert.Content>
                  <Alert.Title>明文令牌仅展示这一次</Alert.Title>
                  <Alert.Description>
                    服务端仅持久化哈希摘要，关闭此弹窗后将无法再次查看完整明文密钥。
                  </Alert.Description>
                </Alert.Content>
              </Alert>

              <TextField fullWidth isReadOnly value={createdToken?.plaintextToken ?? ""}>
                <Label>客户端 API 密钥（{createdToken?.key.name}）</Label>
                <InputGroup fullWidth variant="secondary">
                  <InputGroup.Input className="font-mono text-xs" readOnly />
                  <InputGroup.Suffix>
                    <Button
                      size="sm"
                      variant={copied ? "primary" : "secondary"}
                      onPress={() => void handleCopyToken()}
                    >
                      {copied ? (
                        <>
                          <Check className="size-3.5" />
                          已复制
                        </>
                      ) : (
                        <>
                          <Copy className="size-3.5" />
                          复制
                        </>
                      )}
                    </Button>
                  </InputGroup.Suffix>
                </InputGroup>
              </TextField>
            </Modal.Body>
            <Modal.Footer>
              <Button
                variant="primary"
                onPress={() => setCreatedToken(null)}
              >
                我已妥善保存
              </Button>
            </Modal.Footer>
          </Modal.Dialog>
        </Modal.Container>
      </Modal.Backdrop>

      <ConfirmDeleteDialog
        isOpen={deleteTarget !== null}
        onOpenChange={(open) => {
          if (!open) setDeleteTarget(null);
        }}
        title={`吊销下游接入密钥「${deleteTarget?.name ?? ""}」？`}
        description="吊销后所有使用此令牌的客户端将立即失去访问权限，此操作不可撤销。"
        confirmLabel="确认吊销"
        isPending={deleteMutation.isPending}
        onConfirm={async () => {
          if (deleteTarget) {
            await deleteMutation.mutateAsync(deleteTarget.id);
          }
        }}
      />

      {unsavedGuard.guardDialog}
    </div>
  );
}
