import { useEffect, useMemo, useState } from "react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import {
  Alert,
  Button,
  Checkbox,
  Chip,
  Description,
  Drawer,
  Input,
  Label,
  ListBox,
  NumberField,
  Radio,
  RadioGroup,
  Select,
  Surface,
  Switch,
  TextField,
  toast,
} from "@heroui/react";
import { ArrowsRotateRight, Check, Layers } from "@gravity-ui/icons";
import {
  apiClient,
  unwrapData,
  type NewApiGroupPreviewItem,
  type NewApiPreviewResponse,
  type NewApiSyncGroupSelection,
  type NewApiSyncResponse,
  type RouteGroupView,
  type UpstreamView,
} from "../../api/client";
import {
  formatGroupDisplayLabel,
  summarizeErrorText,
} from "../../lib/format";
import { ProtocolChip } from "./HealthTierChip";

type BindMode = NewApiSyncGroupSelection["bindMode"];

const ACTION_META: Record<
  NewApiGroupPreviewItem["action"],
  { label: string; color: "accent" | "success" | "warning" }
> = {
  create: { label: "新建受管密钥", color: "accent" },
  update_managed: { label: "更新受管密钥", color: "success" },
  adopt_existing: { label: "认领已有令牌", color: "warning" },
};

function formatSyncActionLabel(action: string): string {
  if (action === "created" || action === "create") return "新建受管密钥";
  if (action === "updated" || action === "update_managed") return "更新受管密钥";
  if (action === "adopted" || action === "adopt_existing") return "认领已有令牌";
  return action || "已同步";
}

export interface NewApiGroupSyncDrawerProps {
  upstream: UpstreamView | null;
  groups: RouteGroupView[];
  isOpen: boolean;
  onOpenChange: (open: boolean) => void;
}

export function NewApiGroupSyncDrawer({
  upstream,
  groups,
  isOpen,
  onOpenChange,
}: NewApiGroupSyncDrawerProps) {
  const queryClient = useQueryClient();
  const [mgmtUserId, setMgmtUserId] = useState("");
  const [mgmtToken, setMgmtToken] = useState("");
  const [saveCredentials, setSaveCredentials] = useState(true);
  const [adoptExistingTokens, setAdoptExistingTokens] = useState(true);
  const [autoSyncEnabled, setAutoSyncEnabled] = useState(false);
  const [intervalMinutes, setIntervalMinutes] = useState(60);
  const [defaultMaxConcurrency, setDefaultMaxConcurrency] = useState(10);

  const [bindMode, setBindMode] = useState<BindMode>("auto_same_name");
  const [targetGroupId, setTargetGroupId] = useState<string>("");

  const [previewData, setPreviewData] = useState<NewApiPreviewResponse | null>(null);
  const [selectedGroupNames, setSelectedGroupNames] = useState<string[]>([]);
  const [syncResult, setSyncResult] = useState<NewApiSyncResponse | null>(null);
  const [errorMsg, setErrorMsg] = useState<string | null>(null);

  useEffect(() => {
    if (upstream && isOpen) {
      setMgmtUserId(upstream.mgmtUserId ?? "");
      setMgmtToken("");
      setSaveCredentials(true);
      setAdoptExistingTokens(upstream.syncConfig?.adoptExistingTokens ?? true);
      setAutoSyncEnabled(upstream.syncConfig?.autoSyncEnabled ?? false);
      setIntervalMinutes(upstream.syncConfig?.intervalMinutes ?? 60);
      setDefaultMaxConcurrency(10);
      setBindMode("auto_same_name");
      const defaultLocal = groups.find((g) => g.slug === "default") ?? groups[0];
      setTargetGroupId(defaultLocal?.id ?? "");
      setPreviewData(null);
      setSelectedGroupNames([]);
      setSyncResult(null);
      setErrorMsg(null);
    }
  }, [upstream?.id, isOpen, groups]);

  const selectedSet = useMemo(() => new Set(selectedGroupNames), [selectedGroupNames]);

  const previewMutation = useMutation({
    mutationFn: async () => {
      if (!upstream) throw new Error("未选择上游渠道");
      const res = await apiClient.POST("/upstreams/{upstreamId}/newapi/preview", {
        params: { path: { upstreamId: upstream.id } },
        body: {
          mgmtUserId: mgmtUserId.trim() || undefined,
          mgmtToken: mgmtToken.trim() || undefined,
          saveCredentials,
        },
      });
      return unwrapData(res);
    },
    onSuccess: (data) => {
      setErrorMsg(null);
      setSyncResult(null);
      setPreviewData(data);
      const nonAuto = (data.groups ?? [])
        .filter((item) => !item.isAuto)
        .map((item) => item.name);
      setSelectedGroupNames(nonAuto);
      toast.success(`已读取 ${data.groups.length} 个上游分组`);
      if (saveCredentials) {
        void queryClient.invalidateQueries({ queryKey: ["upstreams"] });
      }
    },
    onError: (err) => {
      const msg = summarizeErrorText(err);
      setErrorMsg(msg);
      toast.danger("读取上游分组失败", { description: msg });
    },
  });

  const syncMutation = useMutation({
    mutationFn: async () => {
      if (!upstream) throw new Error("未选择上游渠道");
      if (selectedGroupNames.length === 0) {
        throw new Error("请至少勾选一个要同步的上游分组");
      }
      if (bindMode === "target_group" && !targetGroupId) {
        throw new Error("请选择要统一绑定的目标本地路由分组");
      }

      const selections: NewApiSyncGroupSelection[] = selectedGroupNames.map((name) => ({
        upstreamGroup: name,
        bindMode,
        targetGroupId: bindMode === "target_group" ? targetGroupId : undefined,
      }));

      const res = await apiClient.POST("/upstreams/{upstreamId}/newapi/sync", {
        params: { path: { upstreamId: upstream.id } },
        body: {
          mgmtUserId: mgmtUserId.trim() || undefined,
          mgmtToken: mgmtToken.trim() || undefined,
          saveCredentials,
          adoptExistingTokens,
          defaultMaxConcurrency: Math.max(1, defaultMaxConcurrency),
          groups: selections,
        },
      });
      const synced = unwrapData(res);

      // Persist background autoSync schedule preference if modified
      const prevAuto = upstream.syncConfig?.autoSyncEnabled ?? false;
      const prevInterval = upstream.syncConfig?.intervalMinutes ?? 60;
      if (autoSyncEnabled !== prevAuto || intervalMinutes !== prevInterval) {
        try {
          await apiClient.PUT("/upstreams/{upstreamId}", {
            params: { path: { upstreamId: upstream.id } },
            body: {
              name: upstream.name,
              protocol: upstream.protocol,
              baseUrl: upstream.baseUrl,
              proxyUrl: upstream.proxyUrl || undefined,
              authHeader: upstream.authHeader || undefined,
              extraHeaders: upstream.extraHeaders ?? {},
              costMultiplier: upstream.costMultiplier,
              defaultPriority: upstream.defaultPriority,
              defaultWeight: upstream.defaultWeight,
              supportedModels: upstream.supportedModels ?? [],
              modelAliases: upstream.modelAliases ?? {},
              probeModel: upstream.probeModel || undefined,
              upstreamType:
                upstream.upstreamType && upstream.upstreamType !== "auto"
                  ? upstream.upstreamType
                  : "new_api",
              mgmtUserId: mgmtUserId.trim() || upstream.mgmtUserId || undefined,
              clearMgmtToken: false,
              syncConfig: {
                autoSyncEnabled,
                intervalMinutes: Math.max(5, intervalMinutes),
                excludeAutoGroup: upstream.syncConfig?.excludeAutoGroup ?? true,
                autoCreateGroups: bindMode === "auto_same_name",
                adoptExistingTokens,
              },
              enabled: upstream.enabled,
            },
          });
        } catch {
          // Non-blocking if syncConfig update fails separately
        }
      }

      return synced;
    },
    onSuccess: (result) => {
      setErrorMsg(null);
      setSyncResult(result);
      toast.success(
        `同步完成：新建 ${result.createdKeys}、认领 ${result.adoptedKeys}、更新 ${result.updatedKeys} 把密钥`,
      );
      void queryClient.invalidateQueries({ queryKey: ["upstreams"] });
      void queryClient.invalidateQueries({ queryKey: ["groups"] });
      void queryClient.invalidateQueries({ queryKey: ["overview"] });
    },
    onError: (err) => {
      const msg = summarizeErrorText(err);
      setErrorMsg(msg);
      toast.danger("同步上游分组失败", { description: msg });
    },
  });

  const toggleGroupSelection = (name: string, checked: boolean) => {
    setSelectedGroupNames((prev) => {
      if (checked) {
        return prev.includes(name) ? prev : [...prev, name];
      }
      return prev.filter((item) => item !== name);
    });
  };

  const previewGroups = previewData?.groups ?? [];

  return (
    <Drawer.Backdrop isOpen={isOpen} onOpenChange={onOpenChange} variant="blur">
      <Drawer.Content placement="right">
        <Drawer.Dialog className="drawer-dialog drawer-dialog--lg">
          <Drawer.CloseTrigger />
          <Drawer.Header>
            <Drawer.Heading>
              同步分组与倍率{upstream ? ` · ${upstream.name}` : ""}
            </Drawer.Heading>
          </Drawer.Header>

          <Drawer.Body className="flex flex-col gap-5 py-2">
            {errorMsg && (
              <Alert status="danger">
                <Alert.Indicator />
                <Alert.Content>
                  <Alert.Title>操作失败</Alert.Title>
                  <Alert.Description>{errorMsg}</Alert.Description>
                </Alert.Content>
              </Alert>
            )}

            {/* Section 1: New-API Management Credentials */}
            <Surface
              variant="secondary"
              className="flex flex-col gap-3.5 rounded-2xl border border-border/80 p-4"
            >
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div>
                  <h3 className="text-sm font-semibold text-foreground">
                    第一步：验证 New-API 系统管理凭证
                  </h3>
                  <p className="text-xs text-muted">
                    适用于 New-API、One-API、Veloera 等兼容站点，自动读取上游用户分组倍率并受管维护专属令牌
                  </p>
                </div>
                {upstream?.hasMgmtToken && (
                  <Chip size="sm" variant="soft" color="success">
                    已保存系统令牌
                  </Chip>
                )}
              </div>

              <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                <TextField
                  fullWidth
                  value={mgmtUserId}
                  onChange={setMgmtUserId}
                >
                  <Label>New-API 用户 ID (User ID)</Label>
                  <Input placeholder="例如：1024" className="font-mono" />
                </TextField>

                <TextField
                  fullWidth
                  value={mgmtToken}
                  onChange={setMgmtToken}
                >
                  <Label>系统访问令牌</Label>
                  <Input
                    type="password"
                    placeholder={
                      upstream?.hasMgmtToken
                        ? `已保存令牌 (${upstream.mgmtTokenHint || "***"})，留空直接复用`
                        : "输入个人中心生成的系统访问令牌"
                    }
                  />
                  {upstream?.hasMgmtToken && (
                    <Description className="text-xs">
                      已保存令牌 ({upstream.mgmtTokenHint || "***"})，留空直接复用
                    </Description>
                  )}
                </TextField>
              </div>

              <div className="flex flex-wrap items-center justify-between gap-3 pt-1">
                <Switch
                  size="sm"
                  isSelected={saveCredentials}
                  onChange={setSaveCredentials}
                >
                  <Switch.Content>
                    <Switch.Control>
                      <Switch.Thumb />
                    </Switch.Control>
                    <Label className="text-xs">加密保存凭证以便后续一键同步</Label>
                  </Switch.Content>
                </Switch>

                <Button
                  size="sm"
                  variant="primary"
                  isPending={previewMutation.isPending}
                  onPress={() => previewMutation.mutate()}
                >
                  <ArrowsRotateRight className="size-3.5" />
                  读取上游分组
                </Button>
              </div>
            </Surface>

            {/* Section 2: Preview Groups + Mapping Mode + Options */}
            {previewData && (
              <Surface
                variant="secondary"
                className="flex flex-col gap-4 rounded-2xl border border-border/80 p-4"
              >
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex flex-wrap items-center gap-2">
                    <h3 className="text-sm font-semibold text-foreground">
                      第二步：勾选需要同步的上游分组
                    </h3>
                    <Chip size="sm" variant="soft" color="accent" className="tabular-nums">
                      已选 {selectedGroupNames.length} / {previewGroups.length}
                    </Chip>
                    {previewData.defaultUserGroup && (
                      <Chip size="sm" variant="soft" color="default">
                        默认用户组：{previewData.defaultUserGroup}
                      </Chip>
                    )}
                  </div>

                  <div className="flex flex-wrap items-center gap-1.5">
                    <Button
                      size="sm"
                      variant="tertiary"
                      className="h-7 px-2.5 text-xs whitespace-nowrap"
                      onPress={() =>
                        setSelectedGroupNames(
                          previewGroups.filter((g) => !g.isAuto).map((g) => g.name),
                        )
                      }
                    >
                      全选非动态分组
                    </Button>
                    <Button
                      size="sm"
                      variant="ghost"
                      className="h-7 px-2 text-xs whitespace-nowrap"
                      onPress={() => setSelectedGroupNames([])}
                    >
                      清空勾选
                    </Button>
                  </div>
                </div>

                {previewGroups.length === 0 ? (
                  <div className="rounded-xl border border-dashed border-border p-6 text-center text-sm text-muted">
                    上游未返回可用分组，请检查用户权限或站点配置
                  </div>
                ) : (
                  <div className="flex max-h-72 flex-col gap-2 overflow-y-auto pr-1">
                    {previewGroups.map((item) => {
                      const checked = selectedSet.has(item.name);
                      const actionMeta = ACTION_META[item.action] ?? ACTION_META.create;
                      return (
                        <Checkbox
                          key={item.name}
                          variant="secondary"
                          isSelected={checked}
                          onChange={(next) => toggleGroupSelection(item.name, next)}
                          className="w-full"
                        >
                          <Checkbox.Content className="flex w-full cursor-pointer items-start justify-between gap-3 rounded-xl border border-border/70 bg-surface p-3 transition-colors hover:border-accent/50">
                            <div className="flex min-w-0 items-start gap-2.5">
                              <Checkbox.Control className="mt-0.5">
                                <Checkbox.Indicator />
                              </Checkbox.Control>
                              <div className="flex min-w-0 flex-col gap-1">
                                <div className="flex flex-wrap items-center gap-1.5">
                                  <span className="font-mono text-sm font-semibold text-foreground">
                                    {item.name}
                                  </span>
                                  <Chip
                                    size="sm"
                                    variant="soft"
                                    color={item.isAuto ? "warning" : "accent"}
                                    className="font-mono tabular-nums"
                                  >
                                    {item.isAuto
                                      ? "动态 auto"
                                      : `×${item.ratio.toFixed(2)}`}
                                  </Chip>
                                  <Chip
                                    size="sm"
                                    variant="soft"
                                    color="default"
                                    className="tabular-nums"
                                  >
                                    {item.modelCount} 个模型
                                  </Chip>
                                  {(item.detectedProtocols ?? []).map((proto) => (
                                    <ProtocolChip key={proto} protocol={proto} />
                                  ))}
                                </div>
                                <span className="text-xs text-muted">
                                  {item.description || "无额外分组说明"}
                                  {item.action === "adopt_existing" &&
                                    item.adoptableTokenName &&
                                    ` · 可认领令牌：${item.adoptableTokenName}`}
                                </span>
                              </div>
                            </div>

                            <Chip
                              size="sm"
                              variant="soft"
                              color={actionMeta.color}
                              className="shrink-0 whitespace-nowrap"
                            >
                              {actionMeta.label}
                            </Chip>
                          </Checkbox.Content>
                        </Checkbox>
                      );
                    })}
                  </div>
                )}

                {/* Local Route Group Mapping Mode */}
                <div className="flex flex-col gap-3 border-t border-border/60 pt-3">
                  <RadioGroup
                    variant="secondary"
                    value={bindMode}
                    onChange={(v) => setBindMode(v as BindMode)}
                  >
                    <Label className="text-xs font-semibold text-foreground">
                      本地路由分组映射方式
                    </Label>
                    <Radio value="auto_same_name">
                      <Radio.Content>
                        <Radio.Control>
                          <Radio.Indicator />
                        </Radio.Control>
                        自动按同名本地分组创建并绑定（推荐）
                      </Radio.Content>
                      <Description>
                        自动查找或新建与上游同名的本地路由分组，并将对应受管密钥精确绑定到该分组
                      </Description>
                    </Radio>

                    <Radio value="target_group">
                      <Radio.Content>
                        <Radio.Control>
                          <Radio.Indicator />
                        </Radio.Control>
                        统一绑定到指定分组
                      </Radio.Content>
                      <Description>
                        将本次同步的所有受管密钥统一归入一个现有本地路由分组
                      </Description>
                    </Radio>

                    <Radio value="none">
                      <Radio.Content>
                        <Radio.Control>
                          <Radio.Indicator />
                        </Radio.Control>
                        暂不绑定分组
                      </Radio.Content>
                      <Description>
                        仅同步密钥、模型与分组倍率，跟随整渠道绑定规则调度
                      </Description>
                    </Radio>
                  </RadioGroup>

                  {bindMode === "target_group" && groups.length > 0 && (
                    <Select
                      fullWidth
                      placeholder="选择要绑定的本地路由分组"
                      value={targetGroupId || null}
                      onChange={(v) => setTargetGroupId(v ? String(v) : "")}
                    >
                      <Label>目标本地路由分组</Label>
                      <Select.Trigger>
                        <Select.Value />
                        <Select.Indicator />
                      </Select.Trigger>
                      <Select.Popover>
                        <ListBox className="max-h-72 overflow-y-auto">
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
                  )}
                </div>

                {/* Sync Options */}
                <div className="grid grid-cols-1 gap-3 border-t border-border/60 pt-3 sm:grid-cols-2">
                  <div className="flex flex-col gap-3">
                    <Switch
                      size="sm"
                      isSelected={adoptExistingTokens}
                      onChange={setAdoptExistingTokens}
                    >
                      <Switch.Content>
                        <Switch.Control>
                          <Switch.Thumb />
                        </Switch.Control>
                        <Label className="text-xs">认领上游已有同名分组令牌</Label>
                      </Switch.Content>
                      <Description className="text-xs">
                        避免在上游重复创建同分组冗余令牌
                      </Description>
                    </Switch>

                    <Switch
                      size="sm"
                      isSelected={autoSyncEnabled}
                      onChange={setAutoSyncEnabled}
                    >
                      <Switch.Content>
                        <Switch.Control>
                          <Switch.Thumb />
                        </Switch.Control>
                        <Label className="text-xs">开启后台定时同步</Label>
                      </Switch.Content>
                      <Description className="text-xs">
                        按设定周期自动刷新分组倍率与可用模型
                      </Description>
                    </Switch>
                  </div>

                  <div className="flex flex-col gap-3">
                    <NumberField
                      fullWidth
                      minValue={1}
                      maxValue={500}
                      step={1}
                      value={defaultMaxConcurrency}
                      onChange={(v) => setDefaultMaxConcurrency(v ?? 10)}
                    >
                      <Label className="text-xs">新建受管密钥默认并发上限</Label>
                      <NumberField.Group>
                        <NumberField.DecrementButton />
                        <NumberField.Input />
                        <NumberField.IncrementButton />
                      </NumberField.Group>
                    </NumberField>

                    {autoSyncEnabled && (
                      <NumberField
                        fullWidth
                        minValue={5}
                        maxValue={1440}
                        step={5}
                        value={intervalMinutes}
                        onChange={(v) => setIntervalMinutes(v ?? 60)}
                      >
                        <Label className="text-xs">后台同步周期（分钟）</Label>
                        <NumberField.Group>
                          <NumberField.DecrementButton />
                          <NumberField.Input />
                          <NumberField.IncrementButton />
                        </NumberField.Group>
                      </NumberField>
                    )}
                  </div>
                </div>
              </Surface>
            )}

            {/* Section 3: Sync Result Summary */}
            {syncResult && (
              <Surface
                variant="secondary"
                className="flex flex-col gap-3 rounded-2xl border border-success/40 bg-success/5 p-4"
              >
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex items-center gap-2">
                    <Layers className="size-4 text-success" />
                    <span className="text-sm font-semibold text-foreground">
                      同步结果汇总
                    </span>
                  </div>
                  <div className="flex flex-wrap items-center gap-1.5">
                    <Chip size="sm" variant="soft" color="accent" className="tabular-nums">
                      新建密钥 {syncResult.createdKeys}
                    </Chip>
                    <Chip size="sm" variant="soft" color="warning" className="tabular-nums">
                      认领密钥 {syncResult.adoptedKeys}
                    </Chip>
                    <Chip size="sm" variant="soft" color="success" className="tabular-nums">
                      更新密钥 {syncResult.updatedKeys}
                    </Chip>
                    <Chip size="sm" variant="soft" color="default" className="tabular-nums">
                      自动新建分组 {syncResult.createdGroups}
                    </Chip>
                  </div>
                </div>

                <div className="flex max-h-56 flex-col gap-1.5 overflow-y-auto pr-1">
                  {(syncResult.items ?? []).map((item, idx) => (
                    <div
                      key={`${item.upstreamGroup}-${idx}`}
                      className="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-border/70 bg-surface px-3 py-2 text-xs"
                    >
                      <div className="flex min-w-0 flex-wrap items-center gap-2">
                        <span className="font-mono font-semibold text-foreground">
                          {item.upstreamGroup}
                        </span>
                        <span className="text-muted">→</span>
                        <span className="font-medium text-foreground">
                          {item.keyName || item.keyId || "未生成"}
                        </span>
                        <Chip
                          size="sm"
                          variant="soft"
                          color="default"
                          className="font-mono tabular-nums"
                        >
                          ×{item.multiplier.toFixed(2)} · {item.modelCount} 模型
                        </Chip>
                        {item.boundGroupName && (
                          <Chip size="sm" variant="soft" color="accent">
                            已绑本地分组：{item.boundGroupName}
                          </Chip>
                        )}
                      </div>

                      {item.error ? (
                        <Chip size="sm" variant="soft" color="danger">
                          失败：{item.error}
                        </Chip>
                      ) : (
                        <Chip size="sm" variant="soft" color="success">
                          {formatSyncActionLabel(item.action)}
                        </Chip>
                      )}
                    </div>
                  ))}
                </div>
              </Surface>
            )}
          </Drawer.Body>

          <Drawer.Footer>
            <Button slot="close" variant="tertiary">
              关闭
            </Button>
            {previewData && (
              <Button
                variant="primary"
                isDisabled={selectedGroupNames.length === 0}
                isPending={syncMutation.isPending}
                onPress={() => syncMutation.mutate()}
              >
                <Check className="size-3.5" />
                开始同步所选分组 ({selectedGroupNames.length})
              </Button>
            )}
          </Drawer.Footer>
        </Drawer.Dialog>
      </Drawer.Content>
    </Drawer.Backdrop>
  );
}
