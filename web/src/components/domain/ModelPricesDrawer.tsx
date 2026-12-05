import { useEffect, useMemo, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  Button,
  Chip,
  Drawer,
  Input,
  Label,
  ListBox,
  NumberField,
  Select,
  Switch,
  Surface,
  Table,
  TextField,
  toast,
} from "@heroui/react";
import { ArrowsRotateRight, Check, Plus, TrashBin } from "@gravity-ui/icons";
import {
  apiClient,
  unwrapData,
  unwrapVoid,
  type ModelPriceSyncSettingsUpdateRequest,
  type ModelPriceUpsertRequest,
  type ModelPriceView,
} from "../../api/client";
import { formatDateTime } from "../../lib/format";
import { ConfirmDeleteDialog } from "../common/ConfirmDeleteDialog";

type VendorOption = ModelPriceUpsertRequest["vendor"];
type SourceFilter = "all" | ModelPriceView["source"];

const DEFAULT_CATALOG_URL = "https://cch-plus.com/pricing/v1/models.json";
const DEFAULT_SYNC_INTERVAL_MINUTES = 360;
const INITIAL_VISIBLE_ROWS = 100;

const VENDORS: { id: VendorOption; label: string }[] = [
  { id: "anthropic", label: "Anthropic" },
  { id: "openai", label: "OpenAI" },
  { id: "gemini", label: "Gemini" },
  { id: "default", label: "通用默认" },
];

const SOURCE_FILTERS: { id: SourceFilter; label: string }[] = [
  { id: "all", label: "全部来源" },
  { id: "manual", label: "手动覆盖" },
  { id: "catalog", label: "目录同步" },
  { id: "seed", label: "内置默认" },
];

const SOURCE_META: Record<
  ModelPriceView["source"],
  { label: string; color: "accent" | "success" | "default" }
> = {
  manual: { label: "手动覆盖", color: "accent" },
  catalog: { label: "目录同步", color: "success" },
  seed: { label: "内置默认", color: "default" },
};

function formatUnitPrice(value: number): string {
  if (!Number.isFinite(value) || value === 0) return "0.00";
  if (value < 0.1) return String(Number(value.toFixed(4)));
  return Number.isInteger(value * 100) ? value.toFixed(2) : String(Number(value.toFixed(4)));
}

function formatRatioCompact(value: number): string {
  if (!Number.isFinite(value)) return "0";
  return String(Number(value.toFixed(4)));
}

export interface ModelPricesDrawerProps {
  isOpen: boolean;
  onOpenChange: (open: boolean) => void;
}

export function ModelPricesDrawer({ isOpen, onOpenChange }: ModelPricesDrawerProps) {
  const queryClient = useQueryClient();
  const [modelPattern, setModelPattern] = useState("");
  const [vendor, setVendor] = useState<VendorOption>("anthropic");
  const [inputPerMillion, setInputPerMillion] = useState(3);
  const [outputPerMillion, setOutputPerMillion] = useState(15);
  const [cacheReadRatio, setCacheReadRatio] = useState(0.1);
  const [cacheWriteRatio, setCacheWriteRatio] = useState(1.25);
  const [deleteTarget, setDeleteTarget] = useState<ModelPriceView | null>(null);

  const [catalogUrl, setCatalogUrl] = useState(DEFAULT_CATALOG_URL);
  const [autoSyncEnabled, setAutoSyncEnabled] = useState(true);
  const [intervalMinutes, setIntervalMinutes] = useState(DEFAULT_SYNC_INTERVAL_MINUTES);

  const [searchQuery, setSearchQuery] = useState("");
  const [sourceFilter, setSourceFilter] = useState<SourceFilter>("all");
  const [visibleCount, setVisibleCount] = useState(INITIAL_VISIBLE_ROWS);

  const pricesQuery = useQuery({
    queryKey: ["model-prices"],
    queryFn: async () => {
      const res = await apiClient.GET("/model-prices");
      return unwrapData(res);
    },
    enabled: isOpen,
  });

  const syncSettingsQuery = useQuery({
    queryKey: ["model-prices-sync-settings"],
    queryFn: async () => {
      const res = await apiClient.GET("/model-prices/sync-settings");
      return unwrapData(res);
    },
    enabled: isOpen,
  });

  useEffect(() => {
    const cfg = syncSettingsQuery.data;
    if (!cfg) return;
    setCatalogUrl(cfg.catalogUrl || DEFAULT_CATALOG_URL);
    setAutoSyncEnabled(cfg.autoSyncEnabled);
    setIntervalMinutes(cfg.intervalMinutes || DEFAULT_SYNC_INTERVAL_MINUTES);
  }, [syncSettingsQuery.data]);

  const isSyncFormDirty = useMemo(() => {
    const cfg = syncSettingsQuery.data;
    if (!cfg) return false;
    return (
      catalogUrl.trim() !== (cfg.catalogUrl || DEFAULT_CATALOG_URL) ||
      autoSyncEnabled !== cfg.autoSyncEnabled ||
      intervalMinutes !== cfg.intervalMinutes
    );
  }, [syncSettingsQuery.data, catalogUrl, autoSyncEnabled, intervalMinutes]);

  const saveSyncSettingsMutation = useMutation({
    mutationFn: async (body: ModelPriceSyncSettingsUpdateRequest) => {
      const res = await apiClient.PUT("/model-prices/sync-settings", { body });
      return unwrapData(res);
    },
    onSuccess: (saved) => {
      queryClient.setQueryData(["model-prices-sync-settings"], saved);
      toast.success("远程价格表同步设置已保存");
    },
    onError: (err) => {
      toast.danger(`保存同步设置失败：${(err as Error).message}`);
    },
  });

  const syncNowMutation = useMutation({
    mutationFn: async () => {
      const trimmedUrl = catalogUrl.trim() || DEFAULT_CATALOG_URL;
      const safeInterval = Math.min(10080, Math.max(15, intervalMinutes || DEFAULT_SYNC_INTERVAL_MINUTES));
      if (isSyncFormDirty) {
        const saveRes = await apiClient.PUT("/model-prices/sync-settings", {
          body: {
            catalogUrl: trimmedUrl,
            autoSyncEnabled,
            intervalMinutes: safeInterval,
          },
        });
        const saved = unwrapData(saveRes);
        queryClient.setQueryData(["model-prices-sync-settings"], saved);
      }
      const res = await apiClient.POST("/model-prices/sync");
      return unwrapData(res);
    },
    onSuccess: (result) => {
      queryClient.setQueryData(["model-prices-sync-settings"], result.settings);
      void queryClient.invalidateQueries({ queryKey: ["model-prices"] });
      toast.success(
        result.skippedManualCount > 0
          ? `已同步 ${result.upsertedCount} 个模型单价（保留 ${result.skippedManualCount} 条手动覆盖）`
          : `已同步 ${result.upsertedCount} 个模型单价`,
      );
    },
    onError: (err) => {
      void queryClient.invalidateQueries({ queryKey: ["model-prices-sync-settings"] });
      toast.danger(`同步远程价格表失败：${(err as Error).message}`);
    },
  });

  const upsertMutation = useMutation({
    mutationFn: async (body: ModelPriceUpsertRequest) => {
      const res = await apiClient.POST("/model-prices", { body });
      return unwrapData(res);
    },
    onSuccess: () => {
      toast.success("模型基准单价已保存（手动覆盖）");
      setModelPattern("");
      void queryClient.invalidateQueries({ queryKey: ["model-prices"] });
    },
    onError: (err) => {
      toast.danger(`保存单价失败：${(err as Error).message}`);
    },
  });

  const deleteMutation = useMutation({
    mutationFn: async (priceId: string) => {
      const res = await apiClient.DELETE("/model-prices/{priceId}", {
        params: { path: { priceId } },
      });
      unwrapVoid(res);
    },
    onSuccess: () => {
      toast.success("已删除基准单价规则");
      void queryClient.invalidateQueries({ queryKey: ["model-prices"] });
    },
    onError: (err) => {
      toast.danger(`删除失败：${(err as Error).message}`);
    },
  });

  const handleSaveSyncSettings = () => {
    const trimmedUrl = catalogUrl.trim() || DEFAULT_CATALOG_URL;
    const safeInterval = Math.min(10080, Math.max(15, intervalMinutes || DEFAULT_SYNC_INTERVAL_MINUTES));
    saveSyncSettingsMutation.mutate({
      catalogUrl: trimmedUrl,
      autoSyncEnabled,
      intervalMinutes: safeInterval,
    });
  };

  const handleAdd = () => {
    if (!modelPattern.trim()) {
      toast.warning("请填写模型名称或匹配模式");
      return;
    }
    upsertMutation.mutate({
      modelPattern: modelPattern.trim(),
      vendor,
      inputPerMillion,
      outputPerMillion,
      cacheReadRatio,
      cacheWriteRatio,
    });
  };

  const allItems = pricesQuery.data?.items ?? [];
  const filteredItems = useMemo(() => {
    const q = searchQuery.trim().toLowerCase();
    return allItems.filter((item) => {
      if (sourceFilter !== "all" && item.source !== sourceFilter) {
        return false;
      }
      if (q && !item.modelPattern.toLowerCase().includes(q) && !item.vendor.toLowerCase().includes(q)) {
        return false;
      }
      return true;
    });
  }, [allItems, searchQuery, sourceFilter]);

  const visibleItems = useMemo(
    () => filteredItems.slice(0, visibleCount),
    [filteredItems, visibleCount],
  );

  const syncView = syncSettingsQuery.data;
  const syncStatusBadge =
    syncView?.lastSyncStatus === "ok"
      ? {
          label: syncView.catalogVersion
            ? `已同步 (${syncView.catalogVersion.slice(0, 8)})`
            : "已同步",
          color: "success" as const,
        }
      : syncView?.lastSyncStatus === "error"
        ? { label: "同步失败", color: "danger" as const }
        : { label: "尚未同步", color: "default" as const };

  return (
    <>
      <Drawer.Backdrop isOpen={isOpen} onOpenChange={onOpenChange} variant="blur">
        <Drawer.Content placement="right">
          <Drawer.Dialog className="drawer-dialog--lg">
            <Drawer.CloseTrigger />
            <Drawer.Header>
              <Drawer.Heading>模型基准单价管理（USD / 1M Tokens）</Drawer.Heading>
            </Drawer.Header>
            <Drawer.Body className="flex flex-col gap-5 py-2">
              <Surface variant="secondary" className="rounded-2xl border border-border/70 p-4">
                <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
                  <div>
                    <div className="text-sm font-semibold text-foreground">
                      远程价格目录同步（CCHP Catalog）
                    </div>
                    <div className="text-xs text-muted">
                      自动拉取 CCHP 格式价格表填充基准成本；手动添加的覆盖规则不会被远程同步冲掉
                    </div>
                  </div>
                  <Chip size="sm" variant="soft" color={syncStatusBadge.color}>
                    {syncStatusBadge.label}
                  </Chip>
                </div>

                <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
                  <div className="sm:col-span-2">
                    <TextField
                      fullWidth
                      value={catalogUrl}
                      onChange={setCatalogUrl}
                    >
                      <Label>价格表 URL</Label>
                      <Input placeholder={DEFAULT_CATALOG_URL} />
                    </TextField>
                  </div>

                  <NumberField
                    fullWidth
                    minValue={15}
                    maxValue={10080}
                    formatOptions={{ maximumFractionDigits: 0 }}
                    value={intervalMinutes}
                    onChange={(v) => setIntervalMinutes(v ?? DEFAULT_SYNC_INTERVAL_MINUTES)}
                  >
                    <Label>同步间隔（分钟）</Label>
                    <NumberField.Group>
                      <NumberField.DecrementButton />
                      <NumberField.Input />
                      <NumberField.IncrementButton />
                    </NumberField.Group>
                  </NumberField>
                </div>

                <div className="mt-3 flex flex-wrap items-center justify-between gap-3">
                  <Switch
                    size="sm"
                    isSelected={autoSyncEnabled}
                    onChange={setAutoSyncEnabled}
                  >
                    <Switch.Content>
                      <Switch.Control>
                        <Switch.Thumb />
                      </Switch.Control>
                      <Label className="text-xs">启用后台定时自动同步</Label>
                    </Switch.Content>
                  </Switch>

                  <div className="flex items-center gap-2">
                    <Button
                      size="sm"
                      variant="secondary"
                      isDisabled={!isSyncFormDirty || syncNowMutation.isPending}
                      isPending={saveSyncSettingsMutation.isPending}
                      onPress={handleSaveSyncSettings}
                    >
                      <Check className="size-3.5" />
                      保存设置
                    </Button>
                    <Button
                      size="sm"
                      variant="primary"
                      isPending={syncNowMutation.isPending}
                      onPress={() => syncNowMutation.mutate()}
                    >
                      <ArrowsRotateRight className="size-3.5" />
                      立即同步
                    </Button>
                  </div>
                </div>

                {syncView?.lastSyncedAt && (
                  <div
                    className={`mt-2.5 text-xs ${
                      syncView.lastSyncStatus === "error" ? "text-danger" : "text-muted"
                    }`}
                  >
                    上次同步：{formatDateTime(syncView.lastSyncedAt)}
                    {syncView.lastSyncMessage ? ` · ${syncView.lastSyncMessage}` : ""}
                  </div>
                )}
              </Surface>

              <Surface variant="secondary" className="rounded-2xl border border-border/70 p-4">
                <div className="mb-3">
                  <div className="text-sm font-semibold text-foreground">
                    新增或手动覆盖单价规则
                  </div>
                  <div className="text-xs text-muted">
                    保存后标记为「手动覆盖」，在成本估算与价格优先调度中优先于远程目录与通配默认规则
                  </div>
                </div>
                <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                  <TextField
                    fullWidth
                    value={modelPattern}
                    onChange={setModelPattern}
                  >
                    <Label>模型名 / 模式</Label>
                    <Input placeholder="例如：gpt-5.6-sol 或 claude-sonnet-4*" />
                  </TextField>

                  <Select
                    fullWidth
                    value={vendor}
                    onChange={(v) => {
                      if (v) setVendor(String(v) as VendorOption);
                    }}
                  >
                    <Label>归属厂商</Label>
                    <Select.Trigger>
                      <Select.Value />
                      <Select.Indicator />
                    </Select.Trigger>
                    <Select.Popover>
                      <ListBox>
                        {VENDORS.map((item) => (
                          <ListBox.Item key={item.id} id={item.id} textValue={item.label}>
                            {item.label}
                            <ListBox.ItemIndicator />
                          </ListBox.Item>
                        ))}
                      </ListBox>
                    </Select.Popover>
                  </Select>

                  <NumberField
                    fullWidth
                    minValue={0}
                    formatOptions={{ maximumFractionDigits: 4 }}
                    value={inputPerMillion}
                    onChange={(v) => setInputPerMillion(v ?? 0)}
                  >
                    <Label>Input 单价 ($/1M)</Label>
                    <NumberField.Group>
                      <NumberField.DecrementButton />
                      <NumberField.Input />
                      <NumberField.IncrementButton />
                    </NumberField.Group>
                  </NumberField>

                  <NumberField
                    fullWidth
                    minValue={0}
                    formatOptions={{ maximumFractionDigits: 4 }}
                    value={outputPerMillion}
                    onChange={(v) => setOutputPerMillion(v ?? 0)}
                  >
                    <Label>Output 单价 ($/1M)</Label>
                    <NumberField.Group>
                      <NumberField.DecrementButton />
                      <NumberField.Input />
                      <NumberField.IncrementButton />
                    </NumberField.Group>
                  </NumberField>

                  <NumberField
                    fullWidth
                    minValue={0}
                    maxValue={2}
                    formatOptions={{ maximumFractionDigits: 4 }}
                    value={cacheReadRatio}
                    onChange={(v) => setCacheReadRatio(v ?? 0.1)}
                  >
                    <Label>Cache Read 系数</Label>
                    <NumberField.Group>
                      <NumberField.DecrementButton />
                      <NumberField.Input />
                      <NumberField.IncrementButton />
                    </NumberField.Group>
                  </NumberField>

                  <NumberField
                    fullWidth
                    minValue={0}
                    maxValue={3}
                    formatOptions={{ maximumFractionDigits: 4 }}
                    value={cacheWriteRatio}
                    onChange={(v) => setCacheWriteRatio(v ?? 1.25)}
                  >
                    <Label>Cache Write 系数</Label>
                    <NumberField.Group>
                      <NumberField.DecrementButton />
                      <NumberField.Input />
                      <NumberField.IncrementButton />
                    </NumberField.Group>
                  </NumberField>
                </div>

                <div className="mt-3 flex justify-end">
                  <Button
                    size="sm"
                    variant="primary"
                    isPending={upsertMutation.isPending}
                    onPress={handleAdd}
                  >
                    <Plus className="size-3.5" />
                    保存单价规则
                  </Button>
                </div>
              </Surface>

              <div className="flex flex-wrap items-end justify-between gap-3">
                <div className="grid flex-1 grid-cols-1 gap-3 sm:grid-cols-3">
                  <div className="sm:col-span-2">
                    <TextField
                      fullWidth
                      value={searchQuery}
                      onChange={(val) => {
                        setSearchQuery(val);
                        setVisibleCount(INITIAL_VISIBLE_ROWS);
                      }}
                    >
                      <Label>筛选模型</Label>
                      <Input placeholder="输入模型名称关键字搜索..." />
                    </TextField>
                  </div>
                  <Select
                    fullWidth
                    value={sourceFilter}
                    onChange={(v) => {
                      if (v) {
                        setSourceFilter(String(v) as SourceFilter);
                        setVisibleCount(INITIAL_VISIBLE_ROWS);
                      }
                    }}
                  >
                    <Label>规则来源</Label>
                    <Select.Trigger>
                      <Select.Value />
                      <Select.Indicator />
                    </Select.Trigger>
                    <Select.Popover>
                      <ListBox>
                        {SOURCE_FILTERS.map((item) => (
                          <ListBox.Item key={item.id} id={item.id} textValue={item.label}>
                            {item.label}
                            <ListBox.ItemIndicator />
                          </ListBox.Item>
                        ))}
                      </ListBox>
                    </Select.Popover>
                  </Select>
                </div>
                <div className="text-xs text-muted">
                  {filteredItems.length === allItems.length
                    ? `共 ${allItems.length} 条规则`
                    : `筛选出 ${filteredItems.length} / 共 ${allItems.length} 条`}
                </div>
              </div>

              <Table variant="secondary">
                <Table.ScrollContainer>
                  <Table.Content aria-label="模型基准单价表" className="min-w-[600px]">
                    <Table.Header>
                      <Table.Column isRowHeader>模型模式</Table.Column>
                      <Table.Column>来源</Table.Column>
                      <Table.Column>厂商</Table.Column>
                      <Table.Column>Input / Output</Table.Column>
                      <Table.Column>缓存读 / 写系数</Table.Column>
                      <Table.Column className="w-16">操作</Table.Column>
                    </Table.Header>
                    <Table.Body
                      renderEmptyState={() => (
                        <div className="py-8 text-center text-sm text-muted">
                          {allItems.length === 0 ? "暂无模型基准单价规则" : "没有匹配筛选条件的单价规则"}
                        </div>
                      )}
                    >
                      {visibleItems.map((item) => {
                        const srcMeta = SOURCE_META[item.source] ?? SOURCE_META.manual;
                        return (
                          <Table.Row key={item.id} id={item.id}>
                            <Table.Cell className="font-mono text-xs font-medium">
                              {item.modelPattern}
                            </Table.Cell>
                            <Table.Cell>
                              <Chip size="sm" variant="soft" color={srcMeta.color}>
                                {srcMeta.label}
                              </Chip>
                            </Table.Cell>
                            <Table.Cell>
                              <Chip size="sm" variant="soft">
                                {item.vendor}
                              </Chip>
                            </Table.Cell>
                            <Table.Cell className="font-mono text-xs tabular-nums">
                              ${formatUnitPrice(item.inputPerMillion)} / $
                              {formatUnitPrice(item.outputPerMillion)}
                            </Table.Cell>
                            <Table.Cell className="font-mono text-xs tabular-nums">
                              ×{formatRatioCompact(item.cacheReadRatio)} / ×
                              {formatRatioCompact(item.cacheWriteRatio)}
                            </Table.Cell>
                            <Table.Cell>
                              <Button
                                isIconOnly
                                size="sm"
                                variant="ghost"
                                aria-label={`删除 ${item.modelPattern}`}
                                onPress={() => setDeleteTarget(item)}
                              >
                                <TrashBin className="size-3.5 text-danger" />
                              </Button>
                            </Table.Cell>
                          </Table.Row>
                        );
                      })}
                    </Table.Body>
                  </Table.Content>
                </Table.ScrollContainer>
              </Table>

              {filteredItems.length > visibleCount && (
                <div className="flex justify-center">
                  <Button
                    size="sm"
                    variant="secondary"
                    onPress={() => setVisibleCount((prev) => prev + INITIAL_VISIBLE_ROWS)}
                  >
                    加载更多（已显示 {visibleItems.length} / {filteredItems.length}）
                  </Button>
                </div>
              )}
            </Drawer.Body>
            <Drawer.Footer>
              <Button slot="close" variant="secondary">
                完成
              </Button>
            </Drawer.Footer>
          </Drawer.Dialog>
        </Drawer.Content>
      </Drawer.Backdrop>

      <ConfirmDeleteDialog
        isOpen={deleteTarget !== null}
        onOpenChange={(open) => {
          if (!open) setDeleteTarget(null);
        }}
        title={`删除单价规则「${deleteTarget?.modelPattern ?? ""}」？`}
        description={
          deleteTarget?.source === "manual"
            ? "删除手动覆盖后，下次目录同步或现有规则将自动回退至远程目录 / 默认费率。"
            : "删除后价格优先路由将回退至其余匹配规则或内置默认费率。"
        }
        isPending={deleteMutation.isPending}
        onConfirm={async () => {
          if (deleteTarget) {
            await deleteMutation.mutateAsync(deleteTarget.id);
          }
        }}
      />
    </>
  );
}
