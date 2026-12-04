import { ArrowsRotateRight, CircleExclamation } from "@gravity-ui/icons";
import { Button, Chip, Popover, Tooltip } from "@heroui/react";
import type { BalanceSnapshot } from "../../api/client";
import {
  BALANCE_STATUS_META,
  formatBalanceAmount,
  formatTaipeiDateTime,
} from "../../lib/format";

export interface BalanceBadgeProps {
  snapshot?: BalanceSnapshot | null;
  targetName?: string;
  isChecking?: boolean;
  onRefresh?: () => void;
  compact?: boolean;
}

const SOURCE_LABELS: Record<string, string> = {
  new_api: "New-API",
  new_api_billing: "New-API Billing",
  new_api_grants: "Credit Grants",
  sub2api: "Sub2API",
  cchp: "CCH-Plus",
  cch: "Claude Code Hub",
  litellm: "LiteLLM",
  crs: "Claude Relay Service",
  deepseek: "DeepSeek",
  openrouter: "OpenRouter",
  siliconflow: "SiliconFlow",
  moonshot: "Moonshot",
  minimax: "MiniMax",
  zhipu: "智谱 Coding Plan",
  xai: "xAI",
  novita: "Novita AI",
  "302ai": "302.AI",
  aiproxy: "AIProxy",
  openai_sb: "OpenAI-SB",
  credit_grants: "Credit Grants",
  custom: "自定义 HTTP",
  standard: "标准官方",
  auto: "自动探测",
  mixed: "多数据源聚合",
};

export function BalanceBadge({
  snapshot,
  targetName,
  isChecking = false,
  onRefresh,
  compact = false,
}: BalanceBadgeProps) {
  const status = snapshot?.status ?? "unchecked";
  const meta = BALANCE_STATUS_META[status] ?? BALANCE_STATUS_META.unchecked;
  const hasAmount = snapshot?.amount != null && Number.isFinite(snapshot.amount);

  let chipText = meta.label;
  let chipColor = meta.color;

  if (status === "unlimited" || (status === "ok" && snapshot?.unlimited)) {
    chipText = "不限额";
    chipColor = "accent";
  } else if (status === "ok" && hasAmount) {
    chipText = formatBalanceAmount(snapshot?.amount, snapshot?.currency);
  } else if (status === "low" && hasAmount) {
    chipText = `偏低 ${formatBalanceAmount(snapshot?.amount, snapshot?.currency)}`;
  } else if (status === "empty") {
    chipText = hasAmount
      ? `耗尽 ${formatBalanceAmount(snapshot?.amount, snapshot?.currency)}`
      : "已耗尽";
  } else if (status === "error") {
    if (snapshot?.unlimited) {
      chipText = "异常 (不限额)";
      chipColor = "warning";
    } else if (hasAmount) {
      chipText = `异常 (旧 ${formatBalanceAmount(snapshot?.amount, snapshot?.currency)})`;
      chipColor = "warning";
    } else {
      chipText = "查询失败";
      chipColor = "danger";
    }
  }

  const scopeLabel =
    snapshot?.scope === "account"
      ? "账户共享额度"
      : snapshot?.scope === "key"
        ? "单密钥独立额度"
        : "—";
  const sourceLabel = snapshot?.source
    ? SOURCE_LABELS[snapshot.source] ?? snapshot.source
    : "—";

  return (
    <div className="inline-flex items-center gap-1">
      <Popover>
        <Popover.Trigger>
          <Button
            type="button"
            variant="ghost"
            size="sm"
            aria-label={
              targetName
                ? `查看 ${targetName} 余额详情：${chipText}`
                : `查看余额详情：${chipText}`
            }
            className="h-auto min-w-0 rounded-full p-0 hover:bg-transparent"
          >
            <Chip
              size="sm"
              variant="soft"
              color={chipColor}
              className={`font-mono tabular-nums ${compact ? "text-[11px]" : "text-xs"}`}
            >
              {status === "error" && <CircleExclamation className="size-3" />}
              <span>{chipText}</span>
            </Chip>
          </Button>
        </Popover.Trigger>

        <Popover.Content placement="bottom" offset={6}>
          <Popover.Dialog className="w-80 space-y-2.5 p-3.5 text-xs">
            <div className="flex items-start justify-between gap-2">
              <div>
                <Popover.Heading className="text-sm font-semibold text-foreground">
                  {targetName ? `${targetName} · 余额详情` : "余额详情"}
                </Popover.Heading>
                <p className="mt-0.5 text-[11px] text-muted">
                  数据源：{sourceLabel} · 作用域：{scopeLabel}
                </p>
              </div>
              <Chip size="sm" variant="soft" color={chipColor}>
                {meta.label}
              </Chip>
            </div>

            <div className="grid grid-cols-2 gap-2 rounded-lg border border-border/60 bg-surface-secondary/50 p-2.5">
              <div>
                <span className="text-[11px] text-muted">当前剩余</span>
                <p className="mt-0.5 font-mono text-sm font-semibold text-foreground tabular-nums">
                  {snapshot?.unlimited
                    ? "不限额"
                    : hasAmount
                      ? formatBalanceAmount(snapshot?.amount, snapshot?.currency)
                      : "—"}
                </p>
              </div>
              <div>
                <span className="text-[11px] text-muted">累计已用</span>
                <p className="mt-0.5 font-mono text-sm font-medium text-foreground tabular-nums">
                  {snapshot?.used != null
                    ? formatBalanceAmount(snapshot.used, snapshot.currency)
                    : "—"}
                </p>
              </div>
            </div>

            {snapshot?.planName && (
              <div className="flex items-center justify-between text-[11px]">
                <span className="text-muted">套餐档位</span>
                <span className="font-medium text-foreground">{snapshot.planName}</span>
              </div>
            )}

            {(snapshot?.windows ?? []).length > 0 && (
              <div className="space-y-1.5">
                <p className="text-[11px] font-medium text-muted">分窗口限额明细</p>
                <div className="space-y-1 rounded-md border border-border/50 p-2">
                  {(snapshot?.windows ?? []).map((w) => (
                    <div
                      key={w.name}
                      className="flex items-center justify-between gap-2 font-mono text-[11px] tabular-nums"
                    >
                      <span className="truncate text-muted">{w.name}</span>
                      <span className="shrink-0 text-foreground">
                        余 {formatBalanceAmount(w.remaining, w.unit ?? snapshot?.currency)} /{" "}
                        {formatBalanceAmount(w.limit, w.unit ?? snapshot?.currency)}
                      </span>
                    </div>
                  ))}
                </div>
              </div>
            )}

            {snapshot?.note && (
              <p className="rounded-md bg-surface-secondary px-2 py-1.5 text-[11px] text-muted">
                {snapshot.note}
              </p>
            )}

            {snapshot?.error && (
              <p className="rounded-md bg-danger/10 px-2 py-1.5 text-[11px] text-danger">
                最近报错：{snapshot.error}
              </p>
            )}

            <div className="space-y-0.5 border-t border-border/50 pt-2 text-[11px] text-muted tabular-nums">
              <div className="flex justify-between">
                <span>最近检查 (UTC+8)</span>
                <span className="font-mono">
                  {formatTaipeiDateTime(snapshot?.checkedAt)}
                </span>
              </div>
              <div className="flex justify-between">
                <span>最近成功 (UTC+8)</span>
                <span className="font-mono">
                  {formatTaipeiDateTime(snapshot?.lastSuccessAt)}
                </span>
              </div>
            </div>

            {onRefresh && (
              <div className="flex justify-end pt-1">
                <Button
                  size="sm"
                  variant="secondary"
                  isPending={isChecking}
                  onPress={onRefresh}
                >
                  <ArrowsRotateRight className="size-3.5" />
                  立即刷新余额
                </Button>
              </div>
            )}
          </Popover.Dialog>
        </Popover.Content>
      </Popover>

      {onRefresh && (
        <Tooltip delay={250}>
          <Button
            isIconOnly
            type="button"
            size="sm"
            variant="ghost"
            aria-label={targetName ? `检测 ${targetName} 余额` : "检测余额"}
            isPending={isChecking}
            onPress={onRefresh}
            className="size-6 min-w-6"
          >
            <ArrowsRotateRight className="size-3" />
          </Button>
          <Tooltip.Content>立即检测余额</Tooltip.Content>
        </Tooltip>
      )}
    </div>
  );
}
