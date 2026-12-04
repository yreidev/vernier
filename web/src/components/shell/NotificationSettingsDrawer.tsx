import { useEffect, useMemo, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { BellDot, PaperPlane } from "@gravity-ui/icons";
import {
  Alert,
  Button,
  Chip,
  Description,
  Drawer,
  Input,
  Label,
  NumberField,
  Skeleton,
  Switch,
  TextField,
  toast,
} from "@heroui/react";
import {
  apiClient,
  unwrapData,
  type ServerChanMaxSettingsUpdateRequest,
} from "../../api/client";
import {
  formatTaipeiDateTime,
  parseCsvList,
  summarizeErrorText,
} from "../../lib/format";

export interface NotificationSettingsDrawerProps {
  isOpen: boolean;
  onOpenChange: (open: boolean) => void;
}

interface FormState {
  enabled: boolean;
  sendKey: string;
  clearSendKey: boolean;
  baseUrl: string;
  tagsText: string;
  actionBaseUrl: string;
  cooldownMinutes: number;
  notifyOnLow: boolean;
  notifyOnEmpty: boolean;
  notifyOnError: boolean;
  notifyOnRecovered: boolean;
}

const DEFAULT_FORM: FormState = {
  enabled: false,
  sendKey: "",
  clearSendKey: false,
  baseUrl: "",
  tagsText: "",
  actionBaseUrl: "",
  cooldownMinutes: 360,
  notifyOnLow: true,
  notifyOnEmpty: true,
  notifyOnError: true,
  notifyOnRecovered: true,
};

export function NotificationSettingsDrawer({
  isOpen,
  onOpenChange,
}: NotificationSettingsDrawerProps) {
  const queryClient = useQueryClient();
  const [form, setForm] = useState<FormState>(DEFAULT_FORM);
  const [formError, setFormError] = useState<string | null>(null);

  const settingsQuery = useQuery({
    queryKey: ["notifications", "serverchan-max"],
    queryFn: async () => {
      const res = await apiClient.GET("/notifications/serverchan-max");
      return unwrapData(res);
    },
    enabled: isOpen,
  });

  useEffect(() => {
    const d = settingsQuery.data;
    if (!d) return;
    setForm({
      enabled: d.enabled,
      sendKey: "",
      clearSendKey: false,
      baseUrl: d.baseUrl ?? "",
      tagsText: (d.tags ?? []).join(", "),
      actionBaseUrl: d.actionBaseUrl ?? "",
      cooldownMinutes: d.cooldownMinutes > 0 ? d.cooldownMinutes : 360,
      notifyOnLow: d.notifyOnLow,
      notifyOnEmpty: d.notifyOnEmpty,
      notifyOnError: d.notifyOnError,
      notifyOnRecovered: d.notifyOnRecovered,
    });
    setFormError(null);
  }, [settingsQuery.data]);

  const parsedTags = useMemo(
    () =>
      parseCsvList(form.tagsText)
        .map((t) => t.trim())
        .filter(Boolean)
        .slice(0, 10),
    [form.tagsText],
  );

  const saveMutation = useMutation({
    mutationFn: async (body: ServerChanMaxSettingsUpdateRequest) => {
      const res = await apiClient.PUT("/notifications/serverchan-max", { body });
      return unwrapData(res);
    },
    onSuccess: (updated) => {
      queryClient.setQueryData(["notifications", "serverchan-max"], updated);
      setForm((prev) => ({
        ...prev,
        sendKey: "",
        clearSendKey: false,
      }));
      setFormError(null);
      toast.success("Server酱 Max 告警设置已保存");
    },
    onError: (err) => {
      const msg = summarizeErrorText(err);
      setFormError(msg);
      toast.danger("保存 Server酱 Max 设置失败", { description: msg });
    },
  });

  const testMutation = useMutation({
    mutationFn: async () => {
      const res = await apiClient.POST("/notifications/serverchan-max/test");
      return unwrapData(res);
    },
    onSuccess: (res) => {
      toast.success(res.message || "测试推送已发送", {
        description: res.pushId ? `pushid: ${res.pushId}` : undefined,
      });
      void queryClient.invalidateQueries({
        queryKey: ["notifications", "serverchan-max"],
      });
    },
    onError: (err) => {
      toast.danger("测试推送失败", { description: summarizeErrorText(err) });
      void queryClient.invalidateQueries({
        queryKey: ["notifications", "serverchan-max"],
      });
    },
  });

  const handleSave = () => {
    setFormError(null);
    const body: ServerChanMaxSettingsUpdateRequest = {
      enabled: form.enabled,
      sendKey: form.sendKey.trim() || undefined,
      clearSendKey: form.clearSendKey,
      baseUrl: form.baseUrl.trim(),
      tags: parsedTags,
      actionBaseUrl: form.actionBaseUrl.trim(),
      cooldownMinutes: Math.min(1440, Math.max(1, form.cooldownMinutes || 360)),
      notifyOnLow: form.notifyOnLow,
      notifyOnEmpty: form.notifyOnEmpty,
      notifyOnError: form.notifyOnError,
      notifyOnRecovered: form.notifyOnRecovered,
    };
    saveMutation.mutate(body);
  };

  const view = settingsQuery.data;
  const sourceChip =
    view?.sendKeySource === "db"
      ? { label: `数据库加密 (${view.sendKeyHint})`, color: "success" as const }
      : view?.sendKeySource === "env"
        ? { label: `环境变量 (${view.sendKeyHint})`, color: "accent" as const }
        : { label: "未配置", color: "warning" as const };

  return (
    <Drawer.Backdrop isOpen={isOpen} onOpenChange={onOpenChange} variant="blur">
      <Drawer.Content placement="right">
        <Drawer.Dialog
          aria-label="Server酱 Max 告警推送设置"
          className="drawer-dialog drawer-dialog--lg"
        >
          <Drawer.CloseTrigger />
          <Drawer.Header className="border-b border-border/60 pb-3">
            <div className="flex flex-wrap items-center justify-between gap-2 pr-8">
              <div>
                <Drawer.Heading className="flex items-center gap-2">
                  <BellDot className="size-4 text-accent" />
                  <span>Server酱 Max 告警推送</span>
                </Drawer.Heading>
                <p className="mt-0.5 text-xs text-muted">
                  渠道/密钥余额偏低、耗尽或异常时聚合推送 Markdown 与交互按钮到移动端
                </p>
              </div>
              <Chip size="sm" variant="soft" color={sourceChip.color}>
                {sourceChip.label}
              </Chip>
            </div>
          </Drawer.Header>

          <Drawer.Body className="flex flex-col gap-4 py-4">
            {settingsQuery.isLoading ? (
              <div className="space-y-3">
                <Skeleton className="h-12 w-full rounded-xl" />
                <Skeleton className="h-12 w-full rounded-xl" />
                <Skeleton className="h-24 w-full rounded-xl" />
              </div>
            ) : (
              <>
                {formError && (
                  <Alert status="danger">
                    <Alert.Indicator />
                    <Alert.Content>
                      <Alert.Title>配置校验失败</Alert.Title>
                      <Alert.Description>{formError}</Alert.Description>
                    </Alert.Content>
                  </Alert>
                )}

                <Switch
                  isSelected={form.enabled}
                  onChange={(enabled) => setForm((p) => ({ ...p, enabled }))}
                >
                  <Switch.Content>
                    <Switch.Control>
                      <Switch.Thumb />
                    </Switch.Control>
                    <Label>启用 Server酱 Max 推送</Label>
                  </Switch.Content>
                  <Description>
                    开启后将在余额巡检发现低余额、耗尽、恢复或查询报错时自动发送通知
                  </Description>
                </Switch>

                <TextField
                  fullWidth
                  value={form.sendKey}
                  onChange={(sendKey) =>
                    setForm((p) => ({
                      ...p,
                      sendKey,
                      clearSendKey: sendKey.trim() ? false : p.clearSendKey,
                    }))
                  }
                >
                  <Label>SendKey</Label>
                  <Input
                    type="password"
                    placeholder={
                      view?.hasSendKey
                        ? `已保存 (${view.sendKeyHint})，留空保留现有密钥`
                        : "scx-<uid>-<secret>"
                    }
                  />
                  <Description className="text-xs">
                    {view?.uid
                      ? `已识别 UID ${view.uid}（默认通道 ${view.resolvedBaseUrl || `https://${view.uid}.max.ft07.com`}）`
                      : "格式为 scx-<数字UID>-<16~64位字母数字>，也支持环境变量 SERVERCHAN_SENDKEY"}
                  </Description>
                </TextField>

                {view?.sendKeySource === "db" && (
                  <Switch
                    size="sm"
                    isSelected={form.clearSendKey}
                    onChange={(clearSendKey) =>
                      setForm((p) => ({ ...p, clearSendKey }))
                    }
                  >
                    <Switch.Content>
                      <Switch.Control>
                        <Switch.Thumb />
                      </Switch.Control>
                      <Label className="text-xs">清除数据库中的 SendKey</Label>
                    </Switch.Content>
                    <Description className="text-xs">
                      清除后若已设置环境变量 SERVERCHAN_SENDKEY 将自动回退至环境变量
                    </Description>
                  </Switch>
                )}

                <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                  <TextField
                    fullWidth
                    value={form.baseUrl}
                    onChange={(baseUrl) => setForm((p) => ({ ...p, baseUrl }))}
                  >
                    <Label>自定义网关地址（可选）</Label>
                    <Input
                      placeholder={
                        view?.uid
                          ? `默认 ${view.resolvedBaseUrl || `https://${view.uid}.max.ft07.com`}`
                          : "https://<uid>.max.ft07.com"
                      }
                      className="font-mono text-xs"
                    />
                  </TextField>

                  <NumberField
                    fullWidth
                    minValue={1}
                    maxValue={1440}
                    step={5}
                    value={form.cooldownMinutes}
                    onChange={(v) =>
                      setForm((p) => ({ ...p, cooldownMinutes: v ?? 360 }))
                    }
                  >
                    <Label>同密钥复发冷却（分钟）</Label>
                    <NumberField.Group>
                      <NumberField.DecrementButton />
                      <NumberField.Input />
                      <NumberField.IncrementButton />
                    </NumberField.Group>
                  </NumberField>
                </div>

                <div className="space-y-2">
                  <TextField
                    fullWidth
                    value={form.tagsText}
                    onChange={(tagsText) => setForm((p) => ({ ...p, tagsText }))}
                  >
                    <Label>消息标签 Tags（逗号分隔，最多 10 个）</Label>
                    <Input placeholder="例如：vernier, balance, prod" />
                  </TextField>
                  {parsedTags.length > 0 && (
                    <div className="flex flex-wrap gap-1.5">
                      {parsedTags.map((t) => (
                        <Chip key={t} size="sm" variant="soft">
                          {t}
                        </Chip>
                      ))}
                    </div>
                  )}
                </div>

                <TextField
                  fullWidth
                  value={form.actionBaseUrl}
                  onChange={(actionBaseUrl) =>
                    setForm((p) => ({ ...p, actionBaseUrl }))
                  }
                >
                  <Label>交互回调公网 HTTPS 地址（可选）</Label>
                  <Input
                    placeholder="https://vernier.example.com"
                    className="font-mono text-xs"
                  />
                  <Description className="text-xs">
                    配置公网 HTTPS 地址后，推送消息将附带签名的 ActionMotion 快捷按钮（立即复检 / 禁用密钥）
                  </Description>
                </TextField>

                {!form.actionBaseUrl.trim() && (
                  <Alert status="warning">
                    <Alert.Indicator />
                    <Alert.Content>
                      <Alert.Title className="text-xs">未配置公网回调域名</Alert.Title>
                      <Alert.Description className="text-xs">
                        出于安全策略，Server酱 Max 仅向公网 HTTPS 域名投递可交互按钮；留空时仍会正常发送完整 Markdown 告警表格。
                      </Alert.Description>
                    </Alert.Content>
                  </Alert>
                )}

                <div className="space-y-2.5 rounded-xl border border-border/60 p-3">
                  <p className="text-xs font-medium text-foreground">触发推送的事件类型</p>
                  <div className="grid grid-cols-1 gap-2.5 sm:grid-cols-2">
                    <Switch
                      size="sm"
                      isSelected={form.notifyOnLow}
                      onChange={(notifyOnLow) =>
                        setForm((p) => ({ ...p, notifyOnLow }))
                      }
                    >
                      <Switch.Content>
                        <Switch.Control>
                          <Switch.Thumb />
                        </Switch.Control>
                        <Label className="text-xs">余额低于阈值</Label>
                      </Switch.Content>
                    </Switch>

                    <Switch
                      size="sm"
                      isSelected={form.notifyOnEmpty}
                      onChange={(notifyOnEmpty) =>
                        setForm((p) => ({ ...p, notifyOnEmpty }))
                      }
                    >
                      <Switch.Content>
                        <Switch.Control>
                          <Switch.Thumb />
                        </Switch.Control>
                        <Label className="text-xs">余额耗尽 (&le; 0)</Label>
                      </Switch.Content>
                    </Switch>

                    <Switch
                      size="sm"
                      isSelected={form.notifyOnError}
                      onChange={(notifyOnError) =>
                        setForm((p) => ({ ...p, notifyOnError }))
                      }
                    >
                      <Switch.Content>
                        <Switch.Control>
                          <Switch.Thumb />
                        </Switch.Control>
                        <Label className="text-xs">余额查询连续异常</Label>
                      </Switch.Content>
                    </Switch>

                    <Switch
                      size="sm"
                      isSelected={form.notifyOnRecovered}
                      onChange={(notifyOnRecovered) =>
                        setForm((p) => ({ ...p, notifyOnRecovered }))
                      }
                    >
                      <Switch.Content>
                        <Switch.Control>
                          <Switch.Thumb />
                        </Switch.Control>
                        <Label className="text-xs">充值/状态恢复正常</Label>
                      </Switch.Content>
                    </Switch>
                  </div>
                </div>

                {view && (view.lastPushedAt || view.lastError || view.lastPushId) && (
                  <div className="space-y-1 rounded-xl border border-border/60 bg-surface-secondary/50 p-3 text-xs tabular-nums">
                    <div className="flex justify-between">
                      <span className="text-muted">最近投递 (UTC+8)</span>
                      <span className="font-mono text-foreground">
                        {formatTaipeiDateTime(view.lastPushedAt)}
                      </span>
                    </div>
                    {view.lastPushId && (
                      <div className="flex justify-between">
                        <span className="text-muted">Push ID</span>
                        <span className="font-mono text-foreground">
                          {view.lastPushId}
                        </span>
                      </div>
                    )}
                    {view.lastError && (
                      <p className="pt-1 text-danger">最近错误：{view.lastError}</p>
                    )}
                  </div>
                )}
              </>
            )}
          </Drawer.Body>

          <Drawer.Footer className="flex flex-wrap items-center justify-between gap-2 border-t border-border/60 pt-3">
            <div className="flex flex-wrap items-center gap-2">
              <Button
                variant="secondary"
                isDisabled={!view?.hasSendKey || form.sendKey.trim() !== ""}
                isPending={testMutation.isPending}
                onPress={() => testMutation.mutate()}
              >
                <PaperPlane className="size-3.5" />
                发送测试推送
              </Button>
              {form.sendKey.trim() !== "" && (
                <span className="text-[11px] text-warning">
                  修改 SendKey 后请先保存设置再测试
                </span>
              )}
            </div>
            <div className="flex items-center gap-2">
              <Button variant="tertiary" onPress={() => onOpenChange(false)}>
                关闭
              </Button>
              <Button
                variant="primary"
                isPending={saveMutation.isPending}
                onPress={handleSave}
              >
                保存设置
              </Button>
            </div>
          </Drawer.Footer>
        </Drawer.Dialog>
      </Drawer.Content>
    </Drawer.Backdrop>
  );
}
