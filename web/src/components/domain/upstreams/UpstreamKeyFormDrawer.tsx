import type { Dispatch, SetStateAction } from "react";
import {
  Alert,
  Button,
  Description,
  Drawer,
  Input,
  Label,
  NumberField,
  Switch,
  TextField,
} from "@heroui/react";
import type {
  FetchModelsPreviewRequest,
  RouteGroupView,
  UpstreamKeyView,
  UpstreamView,
} from "../../../api/client";
import { formatMultiplierCompact } from "../../../lib/format";
import { UnsavedChangesBar } from "../../common/UnsavedChangesBar";
import { CapabilityToggleGroup } from "../CapabilityToggleGroup";
import { GroupMultiSelectField } from "../GroupMultiSelectField";
import { ModelPickerField } from "../ModelPickerField";
import type { KeyFormState } from "./upstreamTypes";

export interface UpstreamKeyFormDrawerProps {
  isOpen: boolean;
  onOpenChange: (open: boolean) => void;
  targetUpstream: UpstreamView | null;
  editingKey: UpstreamKeyView | null;
  form: KeyFormState;
  setForm: Dispatch<SetStateAction<KeyFormState>>;
  formError: string | null;
  isDirty: boolean;
  isPending: boolean;
  groups: RouteGroupView[];
  fetchSource: FetchModelsPreviewRequest | undefined;
  onDiscard: () => void;
  onSaveAsync: () => Promise<boolean>;
  onSubmit: () => void;
  onCancel: () => void;
}

export function UpstreamKeyFormDrawer({
  isOpen,
  onOpenChange,
  targetUpstream,
  editingKey,
  form,
  setForm,
  formError,
  isDirty,
  isPending,
  groups,
  fetchSource,
  onDiscard,
  onSaveAsync,
  onSubmit,
  onCancel,
}: UpstreamKeyFormDrawerProps) {
  return (
    <Drawer.Backdrop isOpen={isOpen} onOpenChange={onOpenChange} variant="blur">
      <Drawer.Content placement="right">
        <Drawer.Dialog className="drawer-dialog drawer-dialog--lg">
          <Drawer.CloseTrigger />
          <Drawer.Header>
            <Drawer.Heading>
              {editingKey
                ? `编辑密钥 · ${editingKey.name}`
                : `添加密钥 · ${targetUpstream?.name ?? ""}`}
            </Drawer.Heading>
          </Drawer.Header>
          <Drawer.Body className="flex flex-col gap-4 py-2">
            {formError && (
              <Alert status="danger">
                <Alert.Indicator />
                <Alert.Content>
                  <Alert.Title>保存失败</Alert.Title>
                  <Alert.Description>{formError}</Alert.Description>
                </Alert.Content>
              </Alert>
            )}

            <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
              <TextField
                fullWidth
                isRequired
                value={form.name}
                onChange={(name) => setForm((p) => ({ ...p, name }))}
              >
                <Label>密钥名称</Label>
                <Input placeholder="例如：prod-svip-01" />
              </TextField>

              <TextField
                fullWidth
                value={form.upstreamGroup}
                onChange={(upstreamGroup) =>
                  setForm((p) => ({ ...p, upstreamGroup }))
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
                value={form.secret}
                onChange={(secret) => setForm((p) => ({ ...p, secret }))}
              >
                <Label>上游 API 密钥</Label>
                <Input
                  type="password"
                  placeholder={editingKey ? "留空则保留现有加密密钥" : "sk-..."}
                />
                <Description>使用 AES-256-GCM 静态加密存储，不回传明文</Description>
              </TextField>

              <NumberField
                fullWidth
                minValue={1}
                maxValue={500}
                step={1}
                value={form.maxConcurrency}
                onChange={(v) => setForm((p) => ({ ...p, maxConcurrency: v ?? 10 }))}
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

            {/* Key-Level Scalable Multi-Group Selector */}
            {groups.length > 0 && (
              <GroupMultiSelectField
                groups={groups}
                value={form.groupIds}
                onChange={(groupIds) => setForm((p) => ({ ...p, groupIds }))}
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
                value={form.groupMultiplier}
                onChange={(v) =>
                  setForm((p) => ({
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
                value={form.priorityOverride}
                onChange={(priorityOverride) =>
                  setForm((p) => ({ ...p, priorityOverride }))
                }
              >
                <Label>优先级覆盖</Label>
                <Input placeholder="继承渠道默认" />
              </TextField>

              <TextField
                fullWidth
                value={form.weightOverride}
                onChange={(weightOverride) =>
                  setForm((p) => ({ ...p, weightOverride }))
                }
              >
                <Label>权重覆盖</Label>
                <Input placeholder="继承渠道默认" />
              </TextField>
            </div>

            {(targetUpstream?.costMultiplier ?? 1) !== 1 && (
              <div
                className="rounded-xl border border-accent/30 bg-accent/5 px-3 py-2 text-xs text-foreground tabular-nums"
                data-testid="key-effective-multiplier-preview"
              >
                实际进货倍率 = 渠道 ×
                {formatMultiplierCompact(targetUpstream?.costMultiplier ?? 1)}{" "}
                × 分组 ×{formatMultiplierCompact(form.groupMultiplier)} ={" "}
                <span className="font-mono font-semibold text-accent">
                  ×
                  {formatMultiplierCompact(
                    (targetUpstream?.costMultiplier ?? 1) * form.groupMultiplier,
                  )}
                </span>
              </div>
            )}

            <ModelPickerField
              label="允许模型"
              description="默认展示所属渠道已配置的模型，支持用当前密钥直接从上游拉取模型，并自动记住取消勾选的排除项"
              value={form.modelAllowlist}
              onChange={(modelAllowlist) =>
                setForm((p) => ({ ...p, modelAllowlist }))
              }
              availableModels={targetUpstream?.supportedModels ?? []}
              fetchSource={fetchSource}
              exclusions={form.modelSyncExclusions}
              onExclusionsChange={(modelSyncExclusions) =>
                setForm((p) => ({ ...p, modelSyncExclusions }))
              }
              emptySelectionText="留空表示继承所属渠道模型"
            />

            <CapabilityToggleGroup
              label="不支持的特性（密钥级）"
              description="若该密钥对特定模型特性受限（如不支持图片或深度思考），勾选后将自动绕过"
              value={form.disabledCapabilities}
              onChange={(disabledCapabilities) =>
                setForm((p) => ({ ...p, disabledCapabilities }))
              }
              tone="danger"
            />

            <Switch
              isSelected={form.enabled}
              onChange={(enabled) => setForm((p) => ({ ...p, enabled }))}
            >
              <Switch.Content>
                <Switch.Control>
                  <Switch.Thumb />
                </Switch.Control>
                <Label>启用该密钥</Label>
              </Switch.Content>
            </Switch>
          </Drawer.Body>
          <Drawer.Footer className="flex-col items-stretch gap-2.5">
            <UnsavedChangesBar
              variant="inline"
              isDirty={isDirty}
              isSaving={isPending}
              message="当前密钥配置存在未保存修改"
              showActions={false}
              onDiscard={onDiscard}
              onSave={onSaveAsync}
            />
            <div className="flex justify-end gap-2">
              <Button variant="tertiary" onPress={onCancel}>
                取消
              </Button>
              <Button variant="primary" isPending={isPending} onPress={onSubmit}>
                {editingKey ? "保存密钥" : "确认添加"}
              </Button>
            </div>
          </Drawer.Footer>
        </Drawer.Dialog>
      </Drawer.Content>
    </Drawer.Backdrop>
  );
}
