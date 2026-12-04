import type { Dispatch, SetStateAction } from "react";
import {
  Alert,
  Button,
  Chip,
  Description,
  Disclosure,
  Drawer,
  Input,
  Label,
  ListBox,
  NumberField,
  Select,
  Switch,
  TextArea,
  TextField,
} from "@heroui/react";
import type {
  FetchModelsPreviewRequest,
  Protocol,
  UpstreamType,
  UpstreamView,
} from "../../../api/client";
import { PROTOCOL_META, UPSTREAM_TYPE_META } from "../../../lib/format";
import { UnsavedChangesBar } from "../../common/UnsavedChangesBar";
import { CapabilityToggleGroup } from "../CapabilityToggleGroup";
import { ModelPickerField } from "../ModelPickerField";
import {
  PROTOCOL_OPTIONS,
  UPSTREAM_TYPE_OPTIONS,
  type UpstreamFormState,
} from "./upstreamTypes";

export interface UpstreamFormDrawerProps {
  isOpen: boolean;
  onOpenChange: (open: boolean) => void;
  editingUpstream: UpstreamView | null;
  form: UpstreamFormState;
  setForm: Dispatch<SetStateAction<UpstreamFormState>>;
  formError: string | null;
  isDirty: boolean;
  isPending: boolean;
  newApiSectionOpen: boolean;
  onNewApiSectionOpenChange: (open: boolean) => void;
  balanceSectionOpen: boolean;
  onBalanceSectionOpenChange: (open: boolean) => void;
  advancedOverridesOpen: boolean;
  onAdvancedOverridesOpenChange: (open: boolean) => void;
  allConfiguredModels: string[];
  fetchSource: FetchModelsPreviewRequest;
  onDiscard: () => void;
  onSaveAsync: () => Promise<boolean>;
  onSubmit: () => void;
  onCancel: () => void;
}

export function UpstreamFormDrawer({
  isOpen,
  onOpenChange,
  editingUpstream,
  form,
  setForm,
  formError,
  isDirty,
  isPending,
  newApiSectionOpen,
  onNewApiSectionOpenChange,
  balanceSectionOpen,
  onBalanceSectionOpenChange,
  advancedOverridesOpen,
  onAdvancedOverridesOpenChange,
  allConfiguredModels,
  fetchSource,
  onDiscard,
  onSaveAsync,
  onSubmit,
  onCancel,
}: UpstreamFormDrawerProps) {
  return (
    <Drawer.Backdrop isOpen={isOpen} onOpenChange={onOpenChange} variant="blur">
      <Drawer.Content placement="right">
        <Drawer.Dialog className="drawer-dialog drawer-dialog--lg">
          <Drawer.CloseTrigger />
          <Drawer.Header>
            <Drawer.Heading>
              {editingUpstream
                ? `编辑上游渠道 · ${editingUpstream.name}`
                : "新建上游渠道"}
            </Drawer.Heading>
          </Drawer.Header>
          <Drawer.Body className="flex flex-col gap-4 py-2">
            {formError && (
              <Alert status="danger">
                <Alert.Indicator />
                <Alert.Content>
                  <Alert.Title>提交校验失败</Alert.Title>
                  <Alert.Description>{formError}</Alert.Description>
                </Alert.Content>
              </Alert>
            )}

            <div className="grid grid-cols-1 gap-4 sm:grid-cols-3">
              <TextField
                fullWidth
                isRequired
                value={form.name}
                onChange={(name) => setForm((p) => ({ ...p, name }))}
              >
                <Label>渠道名称</Label>
                <Input placeholder="例如：Anthropic 主通道" />
              </TextField>

              <Select
                fullWidth
                value={form.protocol}
                onChange={(val) => {
                  if (val) {
                    setForm((p) => ({ ...p, protocol: String(val) as Protocol }));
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
                value={form.upstreamType}
                onChange={(val) => {
                  if (val) {
                    const nextType = String(val) as UpstreamType;
                    setForm((p) => ({ ...p, upstreamType: nextType }));
                    if (nextType === "new_api") {
                      onNewApiSectionOpenChange(true);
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
              value={form.baseUrl}
              onChange={(baseUrl) => setForm((p) => ({ ...p, baseUrl }))}
            >
              <Label>上游服务地址 (Base URL)</Label>
              <Input placeholder="https://api.openai.com" />
            </TextField>

            <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
              <TextField
                fullWidth
                value={form.proxyUrl}
                onChange={(proxyUrl) => setForm((p) => ({ ...p, proxyUrl }))}
              >
                <Label>代理地址（可选）</Label>
                <Input placeholder="http://127.0.0.1:7890" />
              </TextField>

              <TextField
                fullWidth
                value={form.authHeader}
                onChange={(authHeader) => setForm((p) => ({ ...p, authHeader }))}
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
                value={form.costMultiplier}
                onChange={(v) =>
                  setForm((p) => ({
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
                value={form.defaultPriority}
                onChange={(v) =>
                  setForm((p) => ({ ...p, defaultPriority: v ?? 100 }))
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
                value={form.defaultWeight}
                onChange={(v) =>
                  setForm((p) => ({ ...p, defaultWeight: v ?? 100 }))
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
              value={form.supportedModels}
              onChange={(supportedModels) =>
                setForm((p) => ({ ...p, supportedModels }))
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
              fetchSource={fetchSource}
              allowProbeSecret={!editingUpstream || editingUpstream.keys.length === 0}
              emptySelectionText="留空表示不限制可用模型（通配全部模型）"
            />

            {/* Collapsible New-API System Token & Auto-Sync Configuration */}
            <Disclosure
              isExpanded={newApiSectionOpen}
              onExpandedChange={onNewApiSectionOpenChange}
              className="rounded-2xl border border-border/80 bg-surface-secondary/40 px-4 py-3"
            >
              <Disclosure.Heading>
                <Disclosure.Trigger className="flex w-full items-center justify-between gap-2 text-left text-sm font-semibold text-foreground">
                  <span className="flex flex-wrap items-center gap-2">
                    <span>New-API 系统令牌与自动同步配置（可选）</span>
                    {editingUpstream?.hasMgmtToken && !form.clearMgmtToken && (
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
                      value={form.mgmtUserId}
                      onChange={(mgmtUserId) => setForm((p) => ({ ...p, mgmtUserId }))}
                    >
                      <Label>New-API 用户 ID</Label>
                      <Input placeholder="例如：1024" className="font-mono" />
                    </TextField>

                    <TextField
                      fullWidth
                      value={form.mgmtToken}
                      onChange={(mgmtToken) =>
                        setForm((p) => ({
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
                          editingUpstream?.hasMgmtToken && !form.clearMgmtToken
                            ? `已保存令牌 (${editingUpstream.mgmtTokenHint || "***"})，留空直接复用`
                            : "输入系统访问令牌"
                        }
                      />
                      {editingUpstream?.hasMgmtToken && (
                        <Description className="text-xs">
                          {form.clearMgmtToken
                            ? "保存后将清除已存储的系统访问令牌"
                            : `已保存令牌 (${editingUpstream.mgmtTokenHint || "***"})，留空保留现有令牌`}
                        </Description>
                      )}
                    </TextField>
                  </div>

                  {editingUpstream?.hasMgmtToken && (
                    <Switch
                      size="sm"
                      isSelected={form.clearMgmtToken}
                      onChange={(clearMgmtToken) =>
                        setForm((p) => ({ ...p, clearMgmtToken }))
                      }
                    >
                      <Switch.Content>
                        <Switch.Control>
                          <Switch.Thumb />
                        </Switch.Control>
                        <Label className="text-xs">清除已保存的系统访问令牌</Label>
                      </Switch.Content>
                    </Switch>
                  )}

                  <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                    <Switch
                      size="sm"
                      isSelected={form.autoSyncEnabled}
                      onChange={(autoSyncEnabled) =>
                        setForm((p) => ({ ...p, autoSyncEnabled }))
                      }
                    >
                      <Switch.Content>
                        <Switch.Control>
                          <Switch.Thumb />
                        </Switch.Control>
                        <Label className="text-xs">开启定时自动同步</Label>
                      </Switch.Content>
                      <Description className="text-xs">
                        后台定期同步分组倍率、模型列表与受管密钥
                      </Description>
                    </Switch>

                    <NumberField
                      fullWidth
                      minValue={5}
                      maxValue={1440}
                      step={5}
                      isDisabled={!form.autoSyncEnabled}
                      value={form.intervalMinutes}
                      onChange={(v) =>
                        setForm((p) => ({ ...p, intervalMinutes: v ?? 60 }))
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
              onExpandedChange={onBalanceSectionOpenChange}
              className="rounded-2xl border border-border/80 bg-surface-secondary/40 px-4 py-3"
            >
              <Disclosure.Heading>
                <Disclosure.Trigger className="flex w-full items-center justify-between gap-2 text-left text-sm font-semibold text-foreground">
                  <span className="flex flex-wrap items-center gap-2">
                    <span>余额检测与自动告警（可选）</span>
                    {form.balAutoCheckEnabled && (
                      <Chip size="sm" variant="soft" color="accent">
                        每 {form.balIntervalMinutes}m 自动巡检
                      </Chip>
                    )}
                    {form.balCustomEnabled && (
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
                      isSelected={form.balAutoCheckEnabled}
                      onChange={(balAutoCheckEnabled) =>
                        setForm((p) => ({ ...p, balAutoCheckEnabled }))
                      }
                    >
                      <Switch.Content>
                        <Switch.Control>
                          <Switch.Thumb />
                        </Switch.Control>
                        <Label className="text-xs">启用定时余额巡检</Label>
                      </Switch.Content>
                      <Description className="text-xs">
                        按周期自动刷新渠道与密钥余额并触发告警规则
                      </Description>
                    </Switch>

                    <NumberField
                      fullWidth
                      minValue={5}
                      maxValue={1440}
                      step={5}
                      isDisabled={!form.balAutoCheckEnabled}
                      value={form.balIntervalMinutes}
                      onChange={(v) =>
                        setForm((p) => ({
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
                      value={form.balLowThreshold}
                      onChange={(v) =>
                        setForm((p) => ({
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
                      isSelected={form.balAutoDisableOnEmpty}
                      onChange={(balAutoDisableOnEmpty) =>
                        setForm((p) => ({ ...p, balAutoDisableOnEmpty }))
                      }
                    >
                      <Switch.Content>
                        <Switch.Control>
                          <Switch.Thumb />
                        </Switch.Control>
                        <Label className="text-xs">耗尽自动禁用密钥</Label>
                      </Switch.Content>
                      <Description className="text-xs">
                        仅在确认有限额度 &le; 0 时自动禁用，不限额或接口报错绝不会误禁
                      </Description>
                    </Switch>
                  </div>

                  <Switch
                    size="sm"
                    isSelected={form.balCustomEnabled}
                    onChange={(balCustomEnabled) =>
                      setForm((p) => ({ ...p, balCustomEnabled }))
                    }
                  >
                    <Switch.Content>
                      <Switch.Control>
                        <Switch.Thumb />
                      </Switch.Control>
                      <Label className="text-xs">启用自定义 HTTP 余额适配器</Label>
                    </Switch.Content>
                    <Description className="text-xs">
                      针对非标站点或自有中转（支持 {"{{apiKey}}"} 与 {"{{baseUrl}}"} 占位符）
                    </Description>
                  </Switch>

                  {form.balCustomEnabled && (
                    <div className="space-y-3 rounded-xl border border-border/60 bg-background/60 p-3">
                      <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
                        <Select
                          fullWidth
                          value={form.balCustomMethod}
                          onChange={(v) =>
                            setForm((p) => ({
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
                          value={form.balCustomUrl}
                          onChange={(balCustomUrl) =>
                            setForm((p) => ({ ...p, balCustomUrl }))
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
                          value={form.balCustomJsonPath}
                          onChange={(balCustomJsonPath) =>
                            setForm((p) => ({ ...p, balCustomJsonPath }))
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
                          value={form.balCustomDivisor}
                          onChange={(v) =>
                            setForm((p) => ({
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
                          value={form.balCustomCurrency}
                          onChange={(balCustomCurrency) =>
                            setForm((p) => ({ ...p, balCustomCurrency }))
                          }
                        >
                          <Label className="text-xs">显示币种 / 单位</Label>
                          <Input placeholder="USD / CNY / PTS" className="font-mono text-xs" />
                        </TextField>
                      </div>

                      <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                        <TextField
                          fullWidth
                          value={form.balCustomLimitJsonPath}
                          onChange={(balCustomLimitJsonPath) =>
                            setForm((p) => ({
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
                          value={form.balCustomUsedJsonPath}
                          onChange={(balCustomUsedJsonPath) =>
                            setForm((p) => ({ ...p, balCustomUsedJsonPath }))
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
                        value={form.balCustomHeadersJson}
                        onChange={(balCustomHeadersJson) =>
                          setForm((p) => ({ ...p, balCustomHeadersJson }))
                        }
                      >
                        <Label className="text-xs">请求头 JSON</Label>
                        <TextArea
                          rows={2}
                          placeholder='{"Authorization": "Bearer {{apiKey}}"}'
                          className="font-mono text-xs"
                        />
                      </TextField>

                      {form.balCustomMethod === "POST" && (
                        <TextField
                          fullWidth
                          value={form.balCustomBody}
                          onChange={(balCustomBody) =>
                            setForm((p) => ({ ...p, balCustomBody }))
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
              value={form.probeModel}
              onChange={(probeModel) => setForm((p) => ({ ...p, probeModel }))}
            >
              <Label>主动拨测模型（可选）</Label>
              <Input placeholder="例如：claude-3-5-haiku-latest 或 gpt-4o-mini" />
            </TextField>

            <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
              <TextField
                fullWidth
                value={form.modelAliasesJson}
                onChange={(modelAliasesJson) =>
                  setForm((p) => ({ ...p, modelAliasesJson }))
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
                value={form.extraHeadersJson}
                onChange={(extraHeadersJson) =>
                  setForm((p) => ({ ...p, extraHeadersJson }))
                }
              >
                <Label>附加请求头（JSON）</Label>
                <TextArea rows={2} className="font-mono text-xs" />
              </TextField>
            </div>

            {/* Collapsible Advanced Overrides & Capability Exclusion */}
            <Disclosure
              isExpanded={advancedOverridesOpen}
              onExpandedChange={onAdvancedOverridesOpenChange}
              className="rounded-2xl border border-border/80 bg-surface-secondary/40 px-4 py-3"
            >
              <Disclosure.Heading>
                <Disclosure.Trigger className="flex w-full items-center justify-between gap-2 text-left text-sm font-semibold text-foreground">
                  <span className="flex flex-wrap items-center gap-2">
                    <span>请求参数与请求头覆写 · 不支持的模型特性（高级）</span>
                    {form.disabledCapabilities.length > 0 && (
                      <Chip size="sm" variant="soft" color="danger">
                        已屏蔽 {form.disabledCapabilities.length} 项特性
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
                      value={form.paramOverridesJson}
                      onChange={(paramOverridesJson) =>
                        setForm((p) => ({ ...p, paramOverridesJson }))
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
                      value={form.headerOverridesJson}
                      onChange={(headerOverridesJson) =>
                        setForm((p) => ({ ...p, headerOverridesJson }))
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
                      value={form.paramDeletesText}
                      onChange={(paramDeletesText) =>
                        setForm((p) => ({ ...p, paramDeletesText }))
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
                      value={form.headerDeletesText}
                      onChange={(headerDeletesText) =>
                        setForm((p) => ({ ...p, headerDeletesText }))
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
                    value={form.disabledCapabilities}
                    onChange={(disabledCapabilities) =>
                      setForm((p) => ({ ...p, disabledCapabilities }))
                    }
                    tone="danger"
                  />
                </div>
              </Disclosure.Content>
            </Disclosure>

            <Switch
              isSelected={form.enabled}
              onChange={(enabled) => setForm((p) => ({ ...p, enabled }))}
            >
              <Switch.Content>
                <Switch.Control>
                  <Switch.Thumb />
                </Switch.Control>
                <Label>启用该渠道</Label>
              </Switch.Content>
              <Description>关闭后旗下所有密钥将不参与在线选路</Description>
            </Switch>
          </Drawer.Body>
          <Drawer.Footer className="flex-col items-stretch gap-2.5">
            <UnsavedChangesBar
              variant="inline"
              isDirty={isDirty}
              isSaving={isPending}
              message="当前渠道配置存在未保存修改"
              showActions={false}
              onDiscard={onDiscard}
              onSave={onSaveAsync}
            />
            <div className="flex justify-end gap-2">
              <Button variant="tertiary" onPress={onCancel}>
                取消
              </Button>
              <Button variant="primary" isPending={isPending} onPress={onSubmit}>
                {editingUpstream ? "保存修改" : "创建渠道"}
              </Button>
            </div>
          </Drawer.Footer>
        </Drawer.Dialog>
      </Drawer.Content>
    </Drawer.Backdrop>
  );
}
