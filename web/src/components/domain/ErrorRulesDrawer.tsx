import { useCallback, useEffect, useMemo, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  Alert,
  Button,
  Chip,
  Description,
  Drawer,
  Input,
  Label,
  ListBox,
  NumberField,
  Select,
  Surface,
  Switch,
  Table,
  TextField,
  Tooltip,
  toast,
} from "@heroui/react";
import { Pencil, Plus, Shield, TrashBin } from "@gravity-ui/icons";
import {
  apiClient,
  unwrapData,
  unwrapVoid,
  type ErrorRuleAction,
  type ErrorRuleUpsertRequest,
  type ErrorRuleView,
  type Protocol,
  type UpstreamView,
} from "../../api/client";
import {
  ERROR_RULE_ACTION_META,
  PROTOCOL_META,
} from "../../lib/format";
import { useUnsavedGuard } from "../../lib/useUnsavedGuard";
import { UnsavedChangesBar } from "../common/UnsavedChangesBar";
import { ConfirmDeleteDialog } from "../common/ConfirmDeleteDialog";

const PROTOCOL_OPTIONS: Protocol[] = [
  "anthropic",
  "openai_chat",
  "openai_responses",
  "gemini",
];

const ACTION_OPTIONS: ErrorRuleAction[] = [
  "passthrough_stop",
  "retry_switch",
  "cooldown_key",
  "block_model",
  "context_exceeded",
];

interface RuleFormState {
  name: string;
  priority: number;
  enabled: boolean;
  scopeProtocol: string;
  scopeUpstreamId: string;
  statusCodesText: string;
  keywordPattern: string;
  action: ErrorRuleAction;
  overrideStatusCode: number;
  cooldownSeconds: number;
}

const DEFAULT_RULE_FORM: RuleFormState = {
  name: "",
  priority: 100,
  enabled: true,
  scopeProtocol: "",
  scopeUpstreamId: "",
  statusCodesText: "",
  keywordPattern: "",
  action: "retry_switch",
  overrideStatusCode: 0,
  cooldownSeconds: 0,
};

interface RuleTemplate {
  id: string;
  label: string;
  form: Partial<RuleFormState>;
}

const RULE_TEMPLATES: RuleTemplate[] = [
  {
    id: "tpl-429-cooldown",
    label: "429 限流冷却密钥",
    form: {
      name: "上游 429 限流冷却",
      priority: 180,
      statusCodesText: "429",
      keywordPattern: "rate_limit|too many requests|quota",
      action: "cooldown_key",
      overrideStatusCode: 0,
      cooldownSeconds: 60,
    },
  },
  {
    id: "tpl-model-block",
    label: "模型无权限局部拉黑",
    form: {
      name: "模型不可用局部拉黑",
      priority: 160,
      statusCodesText: "403, 404",
      keywordPattern: "model_not_found|does not exist|not supported",
      action: "block_model",
      overrideStatusCode: 0,
      cooldownSeconds: 300,
    },
  },
  {
    id: "tpl-context-exceeded",
    label: "上下文超限大窗口兜底",
    form: {
      name: "上下文超限触发大窗口兜底",
      priority: 190,
      statusCodesText: "400",
      keywordPattern: "context_length_exceeded|maximum context length|prompt is too long",
      action: "context_exceeded",
      overrideStatusCode: 0,
      cooldownSeconds: 0,
    },
  },
  {
    id: "tpl-content-policy",
    label: "内容审查原样透传",
    form: {
      name: "内容策略拒绝原样透传不重试",
      priority: 200,
      statusCodesText: "400",
      keywordPattern: "content_policy|safety|moderation",
      action: "passthrough_stop",
      overrideStatusCode: 0,
      cooldownSeconds: 0,
    },
  },
  {
    id: "tpl-overloaded",
    label: "上游过载无罚换号",
    form: {
      name: "上游临时过载无罚换号",
      priority: 170,
      statusCodesText: "503, 529",
      keywordPattern: "overloaded|temporarily unavailable",
      action: "retry_switch",
      overrideStatusCode: 0,
      cooldownSeconds: 0,
    },
  },
];

function parseStatusCodes(input: string): number[] {
  const parts = input
    .split(/[,\s]+/)
    .map((s) => s.trim())
    .filter(Boolean);
  const codes: number[] = [];
  for (const part of parts) {
    const n = Number(part);
    if (!Number.isInteger(n) || n < 100 || n > 599) {
      throw new Error(`无效的 HTTP 状态码：${part}（范围 100-599）`);
    }
    if (!codes.includes(n)) codes.push(n);
  }
  return codes;
}

function ruleToFormState(rule: ErrorRuleView): RuleFormState {
  return {
    name: rule.name,
    priority: rule.priority,
    enabled: rule.enabled,
    scopeProtocol: rule.scopeProtocol ?? "",
    scopeUpstreamId: rule.scopeUpstreamId ?? "",
    statusCodesText: (rule.statusCodes ?? []).join(", "),
    keywordPattern: rule.keywordPattern ?? "",
    action: rule.action,
    overrideStatusCode: rule.overrideStatusCode ?? 0,
    cooldownSeconds: rule.cooldownSeconds ?? 0,
  };
}

export interface ErrorRulesDrawerProps {
  isOpen: boolean;
  onOpenChange: (open: boolean) => void;
  upstreams: UpstreamView[];
}

export function ErrorRulesDrawer({
  isOpen,
  onOpenChange,
  upstreams,
}: ErrorRulesDrawerProps) {
  const queryClient = useQueryClient();
  const [editingRule, setEditingRule] = useState<ErrorRuleView | null>(null);
  const [form, setForm] = useState<RuleFormState>(DEFAULT_RULE_FORM);
  const [baselineJson, setBaselineJson] = useState<string>(() =>
    JSON.stringify(DEFAULT_RULE_FORM),
  );
  const [formError, setFormError] = useState<string | null>(null);
  const [deleteTarget, setDeleteTarget] = useState<ErrorRuleView | null>(null);

  const rulesQuery = useQuery({
    queryKey: ["error-rules"],
    queryFn: async () => {
      const res = await apiClient.GET("/error-rules");
      return unwrapData(res);
    },
    enabled: isOpen,
  });

  const upstreamNameMap = useMemo(
    () => new Map(upstreams.map((u) => [u.id, u.name])),
    [upstreams],
  );

  const resetToNew = useCallback(() => {
    setEditingRule(null);
    setForm(DEFAULT_RULE_FORM);
    setBaselineJson(JSON.stringify(DEFAULT_RULE_FORM));
    setFormError(null);
  }, []);

  useEffect(() => {
    if (isOpen) {
      resetToNew();
    }
  }, [isOpen, resetToNew]);

  const isDirty = isOpen && JSON.stringify(form) !== baselineJson;

  const saveMutation = useMutation({
    mutationFn: async (payload: { id?: string; body: ErrorRuleUpsertRequest }) => {
      if (payload.id) {
        const res = await apiClient.PUT("/error-rules/{ruleId}", {
          params: { path: { ruleId: payload.id } },
          body: payload.body,
        });
        return unwrapData(res);
      }
      const res = await apiClient.POST("/error-rules", { body: payload.body });
      return unwrapData(res);
    },
    onSuccess: (_, vars) => {
      toast.success(vars.id ? "错误治理规则已更新" : "已新建错误治理规则");
      void queryClient.invalidateQueries({ queryKey: ["error-rules"] });
      resetToNew();
    },
    onError: (err) => {
      setFormError((err as Error).message || "保存规则失败");
    },
  });

  const toggleEnabledMutation = useMutation({
    mutationFn: async ({
      rule,
      enabled,
    }: {
      rule: ErrorRuleView;
      enabled: boolean;
    }) => {
      const res = await apiClient.PUT("/error-rules/{ruleId}", {
        params: { path: { ruleId: rule.id } },
        body: {
          name: rule.name,
          priority: rule.priority,
          enabled,
          scopeProtocol: rule.scopeProtocol || undefined,
          scopeUpstreamId: rule.scopeUpstreamId || undefined,
          statusCodes: rule.statusCodes ?? [],
          keywordPattern: rule.keywordPattern || undefined,
          action: rule.action,
          overrideStatusCode: rule.overrideStatusCode ?? 0,
          cooldownSeconds: rule.cooldownSeconds ?? 0,
        },
      });
      return unwrapData(res);
    },
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: ["error-rules"] });
    },
    onError: (err) => {
      toast.danger(`切换规则启停失败：${(err as Error).message}`);
    },
  });

  const deleteMutation = useMutation({
    mutationFn: async (ruleId: string) => {
      const res = await apiClient.DELETE("/error-rules/{ruleId}", {
        params: { path: { ruleId } },
      });
      unwrapVoid(res);
    },
    onSuccess: (_, ruleId) => {
      toast.success("已删除错误治理规则");
      if (editingRule?.id === ruleId) {
        resetToNew();
      }
      void queryClient.invalidateQueries({ queryKey: ["error-rules"] });
    },
    onError: (err) => {
      toast.danger(`删除规则失败：${(err as Error).message}`);
    },
  });

  const handleSubmitAsync = useCallback(async (): Promise<boolean> => {
    setFormError(null);
    if (!form.name.trim()) {
      setFormError("请填写规则名称");
      return false;
    }
    let statusCodes: number[];
    try {
      statusCodes = parseStatusCodes(form.statusCodesText);
    } catch (e) {
      setFormError((e as Error).message);
      return false;
    }
    if (statusCodes.length === 0 && !form.keywordPattern.trim()) {
      setFormError("请至少填写一个匹配状态码或关键词/正则表达式");
      return false;
    }

    const body: ErrorRuleUpsertRequest = {
      name: form.name.trim(),
      priority: Math.max(0, Math.round(form.priority)),
      enabled: form.enabled,
      scopeProtocol: form.scopeProtocol || undefined,
      scopeUpstreamId: form.scopeUpstreamId || undefined,
      statusCodes,
      keywordPattern: form.keywordPattern.trim() || undefined,
      action: form.action,
      overrideStatusCode: Math.max(0, Math.round(form.overrideStatusCode)),
      cooldownSeconds: Math.max(0, Math.round(form.cooldownSeconds)),
    };

    try {
      await saveMutation.mutateAsync({ id: editingRule?.id, body });
      return true;
    } catch {
      return false;
    }
  }, [editingRule?.id, form, saveMutation]);

  const handleDiscard = useCallback(() => {
    if (editingRule) {
      const restored = ruleToFormState(editingRule);
      setForm(restored);
      setBaselineJson(JSON.stringify(restored));
    } else {
      setForm(DEFAULT_RULE_FORM);
      setBaselineJson(JSON.stringify(DEFAULT_RULE_FORM));
    }
    setFormError(null);
  }, [editingRule]);

  const unsavedGuard = useUnsavedGuard({
    isDirty,
    onSave: handleSubmitAsync,
    onDiscard: () => {
      resetToNew();
    },
  });

  const handleSelectEditRule = (rule: ErrorRuleView) => {
    unsavedGuard.confirmOrRun(() => {
      const next = ruleToFormState(rule);
      setEditingRule(rule);
      setForm(next);
      setBaselineJson(JSON.stringify(next));
      setFormError(null);
    });
  };

  const applyTemplate = (tpl: RuleTemplate) => {
    setEditingRule(null);
    setForm((prev) => ({
      ...DEFAULT_RULE_FORM,
      scopeProtocol: prev.scopeProtocol,
      scopeUpstreamId: prev.scopeUpstreamId,
      ...tpl.form,
    }));
    setFormError(null);
  };

  const rules = useMemo(
    () =>
      [...(rulesQuery.data?.items ?? [])].sort((a, b) => b.priority - a.priority),
    [rulesQuery.data?.items],
  );

  return (
    <>
      <Drawer.Backdrop
        isOpen={isOpen}
        onOpenChange={(open) => {
          if (!open) {
            unsavedGuard.confirmOrRun(() => {
              resetToNew();
              onOpenChange(false);
            });
          } else {
            onOpenChange(true);
          }
        }}
        variant="blur"
      >
        <Drawer.Content placement="right">
          <Drawer.Dialog
            aria-label="错误治理规则管理"
            className="drawer-dialog drawer-dialog--wide"
          >
            <Drawer.CloseTrigger />
            <Drawer.Header className="border-b border-border/60 pb-3">
              <Drawer.Heading className="flex items-center gap-2">
                <Shield className="size-4 text-accent" />
                <span>错误治理规则</span>
                <Chip size="sm" variant="soft" color="default" className="tabular-nums">
                  共 {rules.length} 条
                </Chip>
              </Drawer.Heading>
              <p className="mt-0.5 text-xs text-muted">
                按优先级自定义上游状态码与错误正文的命中规则，精准控制透传、无罚换号、冷却隔离、局部拉黑或大窗口兜底
              </p>
            </Drawer.Header>

            <Drawer.Body className="flex flex-col gap-5 py-3">
              {/* Editor Surface */}
              <Surface
                variant="secondary"
                className="flex flex-col gap-4 rounded-2xl border border-border/80 p-4"
              >
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex items-center gap-2">
                    <span className="text-sm font-semibold text-foreground">
                      {editingRule ? `编辑规则 · ${editingRule.name}` : "新增错误治理规则"}
                    </span>
                    {editingRule && (
                      <Button
                        size="sm"
                        variant="ghost"
                        className="h-7 px-2 text-xs"
                        onPress={() => unsavedGuard.confirmOrRun(resetToNew)}
                      >
                        切换为新建
                      </Button>
                    )}
                  </div>

                  {/* Preset Templates */}
                  <div className="flex flex-wrap items-center gap-1.5">
                    <span className="text-[11px] text-muted">常用模板：</span>
                    {RULE_TEMPLATES.map((tpl) => (
                      <button
                        key={tpl.id}
                        type="button"
                        onClick={() => applyTemplate(tpl)}
                        className="cursor-pointer rounded-full border border-border bg-surface px-2.5 py-0.5 text-[11px] font-medium text-foreground transition-colors hover:border-accent hover:text-accent"
                      >
                        {tpl.label}
                      </button>
                    ))}
                  </div>
                </div>

                {formError && (
                  <Alert status="danger">
                    <Alert.Indicator />
                    <Alert.Content>
                      <Alert.Title>规则校验未通过</Alert.Title>
                      <Alert.Description>{formError}</Alert.Description>
                    </Alert.Content>
                  </Alert>
                )}

                <div className="grid grid-cols-1 gap-3 sm:grid-cols-12">
                  <div className="sm:col-span-5">
                    <TextField
                      fullWidth
                      isRequired
                      value={form.name}
                      onChange={(name) => setForm((p) => ({ ...p, name }))}
                    >
                      <Label>规则名称</Label>
                      <Input placeholder="例如：上游 429 限流冷却" />
                    </TextField>
                  </div>

                  <div className="sm:col-span-3">
                    <NumberField
                      fullWidth
                      minValue={0}
                      maxValue={10000}
                      step={10}
                      value={form.priority}
                      onChange={(v) => setForm((p) => ({ ...p, priority: v ?? 100 }))}
                    >
                      <Label>优先级（越大越优先）</Label>
                      <NumberField.Group>
                        <NumberField.DecrementButton />
                        <NumberField.Input />
                        <NumberField.IncrementButton />
                      </NumberField.Group>
                    </NumberField>
                  </div>

                  <div className="sm:col-span-4">
                    <Select
                      fullWidth
                      value={form.action}
                      onChange={(v) => {
                        if (v) {
                          setForm((p) => ({ ...p, action: String(v) as ErrorRuleAction }));
                        }
                      }}
                    >
                      <Label>命中治理动作</Label>
                      <Select.Trigger>
                        <Select.Value />
                        <Select.Indicator />
                      </Select.Trigger>
                      <Select.Popover>
                        <ListBox>
                          {ACTION_OPTIONS.map((act) => (
                            <ListBox.Item
                              key={act}
                              id={act}
                              textValue={ERROR_RULE_ACTION_META[act].label}
                            >
                              {ERROR_RULE_ACTION_META[act].label}
                              <ListBox.ItemIndicator />
                            </ListBox.Item>
                          ))}
                        </ListBox>
                      </Select.Popover>
                    </Select>
                  </div>
                </div>

                <div className="grid grid-cols-1 gap-3 sm:grid-cols-12">
                  <div className="sm:col-span-3">
                    <Select
                      fullWidth
                      value={form.scopeProtocol || "__all__"}
                      onChange={(v) => {
                        const next = v ? String(v) : "__all__";
                        setForm((p) => ({
                          ...p,
                          scopeProtocol: next === "__all__" ? "" : next,
                        }));
                      }}
                    >
                      <Label>适用协议</Label>
                      <Select.Trigger>
                        <Select.Value />
                        <Select.Indicator />
                      </Select.Trigger>
                      <Select.Popover>
                        <ListBox>
                          <ListBox.Item id="__all__" textValue="全部协议">
                            全部协议
                            <ListBox.ItemIndicator />
                          </ListBox.Item>
                          {PROTOCOL_OPTIONS.map((proto) => (
                            <ListBox.Item
                              key={proto}
                              id={proto}
                              textValue={PROTOCOL_META[proto].short}
                            >
                              {PROTOCOL_META[proto].short}
                              <ListBox.ItemIndicator />
                            </ListBox.Item>
                          ))}
                        </ListBox>
                      </Select.Popover>
                    </Select>
                  </div>

                  <div className="sm:col-span-3">
                    <Select
                      fullWidth
                      value={form.scopeUpstreamId || "__all__"}
                      onChange={(v) => {
                        const next = v ? String(v) : "__all__";
                        setForm((p) => ({
                          ...p,
                          scopeUpstreamId: next === "__all__" ? "" : next,
                        }));
                      }}
                    >
                      <Label>适用渠道</Label>
                      <Select.Trigger>
                        <Select.Value />
                        <Select.Indicator />
                      </Select.Trigger>
                      <Select.Popover>
                        <ListBox>
                          <ListBox.Item id="__all__" textValue="全部渠道">
                            全部渠道
                            <ListBox.ItemIndicator />
                          </ListBox.Item>
                          {upstreams.map((u) => (
                            <ListBox.Item key={u.id} id={u.id} textValue={u.name}>
                              {u.name}
                              <ListBox.ItemIndicator />
                            </ListBox.Item>
                          ))}
                        </ListBox>
                      </Select.Popover>
                    </Select>
                  </div>

                  <div className="sm:col-span-2">
                    <TextField
                      fullWidth
                      value={form.statusCodesText}
                      onChange={(statusCodesText) =>
                        setForm((p) => ({ ...p, statusCodesText }))
                      }
                    >
                      <Label>匹配状态码</Label>
                      <Input placeholder="429, 503" className="font-mono" />
                    </TextField>
                  </div>

                  <div className="sm:col-span-4">
                    <TextField
                      fullWidth
                      value={form.keywordPattern}
                      onChange={(keywordPattern) =>
                        setForm((p) => ({ ...p, keywordPattern }))
                      }
                    >
                      <Label>关键词 / 正则匹配</Label>
                      <Input
                        placeholder="rate_limit|overloaded"
                        className="font-mono text-xs"
                      />
                    </TextField>
                  </div>
                </div>

                <div className="grid grid-cols-1 items-end gap-3 sm:grid-cols-12">
                  <div className="sm:col-span-3">
                    <NumberField
                      fullWidth
                      minValue={0}
                      maxValue={599}
                      step={1}
                      value={form.overrideStatusCode}
                      onChange={(v) =>
                        setForm((p) => ({ ...p, overrideStatusCode: v ?? 0 }))
                      }
                    >
                      <Label>改写状态码（0 不改写）</Label>
                      <NumberField.Group>
                        <NumberField.DecrementButton />
                        <NumberField.Input />
                        <NumberField.IncrementButton />
                      </NumberField.Group>
                    </NumberField>
                  </div>

                  <div className="sm:col-span-3">
                    <NumberField
                      fullWidth
                      minValue={0}
                      maxValue={86400}
                      step={10}
                      value={form.cooldownSeconds}
                      onChange={(v) =>
                        setForm((p) => ({ ...p, cooldownSeconds: v ?? 0 }))
                      }
                    >
                      <Label>冷却时长秒（0 用默认）</Label>
                      <NumberField.Group>
                        <NumberField.DecrementButton />
                        <NumberField.Input />
                        <NumberField.IncrementButton />
                      </NumberField.Group>
                    </NumberField>
                  </div>

                  <div className="sm:col-span-3">
                    <Switch
                      isSelected={form.enabled}
                      onChange={(enabled) => setForm((p) => ({ ...p, enabled }))}
                    >
                      <Switch.Content>
                        <Switch.Control>
                          <Switch.Thumb />
                        </Switch.Control>
                        <Label className="text-xs">启用此规则</Label>
                      </Switch.Content>
                      <Description className="text-[11px]">
                        {ERROR_RULE_ACTION_META[form.action].short}
                      </Description>
                    </Switch>
                  </div>

                  <div className="flex justify-end gap-2 sm:col-span-3">
                    <Button
                      size="sm"
                      variant="primary"
                      isPending={saveMutation.isPending}
                      onPress={() => void handleSubmitAsync()}
                    >
                      <Plus className="size-3.5" />
                      {editingRule ? "保存规则修改" : "添加规则"}
                    </Button>
                  </div>
                </div>
              </Surface>

              {/* Rules List Table */}
              <Table variant="secondary">
                <Table.ScrollContainer>
                  <Table.Content
                    aria-label="错误治理规则列表"
                    className="min-w-[720px]"
                  >
                    <Table.Header>
                      <Table.Column isRowHeader className="w-16">
                        优先级
                      </Table.Column>
                      <Table.Column>规则名称 / 适用范围</Table.Column>
                      <Table.Column>匹配条件</Table.Column>
                      <Table.Column>命中动作</Table.Column>
                      <Table.Column className="w-16">启停</Table.Column>
                      <Table.Column className="w-24">操作</Table.Column>
                    </Table.Header>
                    <Table.Body
                      renderEmptyState={() => (
                        <div className="py-10 text-center text-sm text-muted">
                          暂无自定义错误治理规则，可从上方一键填充常用模板快速创建
                        </div>
                      )}
                    >
                      {rules.map((rule) => {
                        const actMeta = ERROR_RULE_ACTION_META[rule.action];
                        return (
                          <Table.Row key={rule.id} id={rule.id}>
                            <Table.Cell className="font-mono text-xs font-semibold tabular-nums">
                              P{rule.priority}
                            </Table.Cell>
                            <Table.Cell>
                              <div className="flex flex-col gap-1">
                                <span className="text-xs font-semibold text-foreground">
                                  {rule.name}
                                </span>
                                <div className="flex flex-wrap items-center gap-1">
                                  <Chip size="sm" variant="soft" color="default">
                                    {rule.scopeProtocol
                                      ? PROTOCOL_META[rule.scopeProtocol as Protocol]?.short ??
                                        rule.scopeProtocol
                                      : "全部协议"}
                                  </Chip>
                                  <Chip size="sm" variant="soft" color="default">
                                    {rule.scopeUpstreamId
                                      ? upstreamNameMap.get(rule.scopeUpstreamId) ??
                                        rule.scopeUpstreamId
                                      : "全部渠道"}
                                  </Chip>
                                </div>
                              </div>
                            </Table.Cell>
                            <Table.Cell>
                              <div className="flex flex-col gap-1 text-xs">
                                {(rule.statusCodes ?? []).length > 0 && (
                                  <div className="flex flex-wrap gap-1">
                                    {rule.statusCodes.map((code) => (
                                      <Chip
                                        key={code}
                                        size="sm"
                                        variant="soft"
                                        color="warning"
                                        className="font-mono"
                                      >
                                        HTTP {code}
                                      </Chip>
                                    ))}
                                  </div>
                                )}
                                {rule.keywordPattern && (
                                  <code className="max-w-[240px] truncate rounded bg-default/70 px-1.5 py-0.5 font-mono text-[11px] text-foreground">
                                    {rule.keywordPattern}
                                  </code>
                                )}
                              </div>
                            </Table.Cell>
                            <Table.Cell>
                              <div className="flex flex-col gap-1">
                                <Chip
                                  size="sm"
                                  variant="soft"
                                  color={actMeta?.color ?? "default"}
                                >
                                  {actMeta?.label ?? rule.action}
                                </Chip>
                                <div className="flex flex-wrap gap-1.5 font-mono text-[11px] text-muted tabular-nums">
                                  {rule.overrideStatusCode > 0 && (
                                    <span>改写 {rule.overrideStatusCode}</span>
                                  )}
                                  {rule.cooldownSeconds > 0 && (
                                    <span>冷却 {rule.cooldownSeconds}s</span>
                                  )}
                                </div>
                              </div>
                            </Table.Cell>
                            <Table.Cell>
                              <Switch
                                size="sm"
                                aria-label={`启用规则 ${rule.name}`}
                                isSelected={rule.enabled}
                                onChange={(enabled) =>
                                  toggleEnabledMutation.mutate({ rule, enabled })
                                }
                              >
                                <Switch.Content>
                                  <Switch.Control>
                                    <Switch.Thumb />
                                  </Switch.Control>
                                </Switch.Content>
                              </Switch>
                            </Table.Cell>
                            <Table.Cell>
                              <div className="flex items-center gap-1">
                                <Tooltip delay={250}>
                                  <Button
                                    isIconOnly
                                    size="sm"
                                    variant="ghost"
                                    aria-label={`编辑规则 ${rule.name}`}
                                    onPress={() => handleSelectEditRule(rule)}
                                  >
                                    <Pencil className="size-3.5" />
                                  </Button>
                                  <Tooltip.Content>编辑规则</Tooltip.Content>
                                </Tooltip>
                                <Tooltip delay={250}>
                                  <Button
                                    isIconOnly
                                    size="sm"
                                    variant="ghost"
                                    aria-label={`删除规则 ${rule.name}`}
                                    onPress={() => setDeleteTarget(rule)}
                                  >
                                    <TrashBin className="size-3.5 text-danger" />
                                  </Button>
                                  <Tooltip.Content>删除规则</Tooltip.Content>
                                </Tooltip>
                              </div>
                            </Table.Cell>
                          </Table.Row>
                        );
                      })}
                    </Table.Body>
                  </Table.Content>
                </Table.ScrollContainer>
              </Table>
            </Drawer.Body>

            <Drawer.Footer className="flex-col items-stretch gap-2.5 border-t border-border/60">
              <UnsavedChangesBar
                variant="inline"
                isDirty={isDirty}
                isSaving={saveMutation.isPending}
                message="当前错误治理规则表单存在未保存修改"
                onDiscard={handleDiscard}
                onSave={handleSubmitAsync}
              />
              <div className="flex justify-end">
                <Button
                  variant="secondary"
                  onPress={() =>
                    unsavedGuard.confirmOrRun(() => {
                      resetToNew();
                      onOpenChange(false);
                    })
                  }
                >
                  完成
                </Button>
              </div>
            </Drawer.Footer>
          </Drawer.Dialog>
        </Drawer.Content>
      </Drawer.Backdrop>

      <ConfirmDeleteDialog
        isOpen={deleteTarget !== null}
        onOpenChange={(open) => {
          if (!open) setDeleteTarget(null);
        }}
        title={`删除错误治理规则「${deleteTarget?.name ?? ""}」？`}
        description="删除后网关将立即停止匹配此规则，恢复默认错误分类行为。"
        isPending={deleteMutation.isPending}
        onConfirm={async () => {
          if (deleteTarget) {
            await deleteMutation.mutateAsync(deleteTarget.id);
          }
        }}
      />

      {unsavedGuard.guardDialog}
    </>
  );
}
