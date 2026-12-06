import {
  Alert,
  Button,
  Card,
  Chip,
  Input,
  Label,
  ListBox,
  Select,
  TextField,
} from "@heroui/react";
import { Key, Plus, TrashBin } from "@gravity-ui/icons";
import type { UpstreamKeyView, UpstreamView } from "../../../api/client";
import { formatMultiplierCompact } from "../../../lib/format";
import { HealthTierChip, ProtocolChip } from "../HealthTierChip";
import type { GroupEditorState } from "./groupTypes";

export interface DirectBoundKeyItem {
  key: UpstreamKeyView;
  upstream: UpstreamView;
}

export interface GroupBindingsSectionProps {
  editor: GroupEditorState;
  updateEditor: (updater: (prev: GroupEditorState) => GroupEditorState) => void;
  isAuto: boolean;
  availableUpstreams: UpstreamView[];
  upstreamById: Map<string, UpstreamView>;
  addUpstreamId: string;
  onAddUpstreamIdChange: (upstreamId: string) => void;
  onBindUpstream: () => void;
  directBoundKeys: DirectBoundKeyItem[];
}

export function GroupBindingsSection({
  editor,
  updateEditor,
  isAuto,
  availableUpstreams,
  upstreamById,
  addUpstreamId,
  onAddUpstreamIdChange,
  onBindUpstream,
  directBoundKeys,
}: GroupBindingsSectionProps) {
  return (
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
              onChange={(v) => onAddUpstreamIdChange(v ? String(v) : "")}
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
              onPress={onBindUpstream}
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
              : "系统将按优先级数值降序（数值越大越先调度）依次尝试各上游，并在同一优先级内按权重比例加权随机挑选。"}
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
                        upstream ? `继承 P${upstream.defaultPriority}` : "继承"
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
                      binding.weightOverride != null ? String(binding.weightOverride) : ""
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
                      placeholder={upstream ? `继承 W${upstream.defaultWeight}` : "继承"}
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
              const groupMult = key.groupMultiplier > 0 ? key.groupMultiplier : 1;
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
  );
}
