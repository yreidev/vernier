import { createColumnHelper } from "@tanstack/react-table";
import { Button, Chip, Meter, Switch, Tooltip } from "@heroui/react";
import {
  ArrowsRotateRight,
  CircleDollar,
  Pencil,
  Play,
  TrashBin,
} from "@gravity-ui/icons";
import type {
  ProbeKeyResponse,
  UpstreamKeyView,
  UpstreamView,
} from "../../../api/client";
import {
  formatCompactNumber,
  formatDurationSec,
  formatMs,
  formatMultiplierCompact,
  formatRatioPct,
} from "../../../lib/format";
import { BalanceBadge } from "../BalanceBadge";
import { HealthTierChip } from "../HealthTierChip";
import { formatRatioSourceLabel } from "./upstreamTypes";

const keyColumnHelper = createColumnHelper<UpstreamKeyView>();

export interface BuildUpstreamKeyColumnsOptions {
  upstream: UpstreamView;
  probeResults: Record<string, ProbeKeyResponse>;
  groupNameMap: Map<string, string>;
  onToggleEnabled: (key: UpstreamKeyView, enabled: boolean) => void;
  isCheckingBalance: (keyId: string) => boolean;
  onCheckBalance: (keyId: string) => void;
  isSyncingRatio: (keyId: string) => boolean;
  onSyncRatio: (key: UpstreamKeyView) => void;
  isProbingKey: (keyId: string) => boolean;
  onProbeKey: (key: UpstreamKeyView, probeModel?: string) => void;
  isResettingHealth: (keyId: string) => boolean;
  onResetHealth: (keyId: string) => void;
  onEditKey: (upstream: UpstreamView, key: UpstreamKeyView) => void;
  onDeleteKey: (key: UpstreamKeyView) => void;
}

export function buildUpstreamKeyColumns({
  upstream,
  probeResults,
  groupNameMap,
  onToggleEnabled,
  isCheckingBalance,
  onCheckBalance,
  isSyncingRatio,
  onSyncRatio,
  isProbingKey,
  onProbeKey,
  isResettingHealth,
  onResetHealth,
  onEditKey,
  onDeleteKey,
}: BuildUpstreamKeyColumnsOptions) {
  return [
    keyColumnHelper.accessor("name", {
      header: "密钥名称 / 前缀",
      cell: (info) => {
        const row = info.row.original;
        const probe = probeResults[row.id];
        return (
          <div className="flex flex-col gap-0.5">
            <div className="flex items-center gap-1.5">
              <span className="whitespace-nowrap font-medium text-foreground">
                {row.name}
              </span>
              {row.managedSource === "new_api" && (
                <Chip size="sm" variant="soft" color="accent">
                  受管
                </Chip>
              )}
            </div>
            <code className="w-fit whitespace-nowrap rounded bg-default/70 px-1.5 py-0.5 font-mono text-[11px] text-muted">
              {row.secretHint}
            </code>
            {probe && (
              <div className="flex items-center gap-1.5 text-[11px]">
                <Chip
                  size="sm"
                  variant="soft"
                  color={probe.ok ? "success" : "danger"}
                >
                  拨测 {probe.ok ? "通过" : `异常 ${probe.statusCode}`} ·{" "}
                  {formatMs(probe.latencyMs)}
                </Chip>
              </div>
            )}
          </div>
        );
      },
    }),
    keyColumnHelper.accessor("enabled", {
      header: "启停",
      enableSorting: false,
      cell: (info) => {
        const row = info.row.original;
        return (
          <Switch
            size="sm"
            aria-label={`启用密钥 ${row.name}`}
            isSelected={row.enabled}
            onChange={(enabled) => onToggleEnabled(row, enabled)}
          >
            <Switch.Content>
              <Switch.Control>
                <Switch.Thumb />
              </Switch.Control>
            </Switch.Content>
          </Switch>
        );
      },
    }),
    keyColumnHelper.accessor("balanceSnapshot", {
      header: "余额",
      enableSorting: false,
      cell: (info) => {
        const row = info.row.original;
        return (
          <BalanceBadge
            compact
            snapshot={row.balanceSnapshot}
            targetName={row.name}
            isChecking={isCheckingBalance(row.id)}
            onRefresh={() => onCheckBalance(row.id)}
          />
        );
      },
    }),
    keyColumnHelper.accessor("groupIds", {
      header: "所属分组",
      enableSorting: false,
      cell: (info) => {
        const row = info.row.original;
        const explicitGroupIds = row.groupIds ?? [];
        if (explicitGroupIds.length === 0) {
          return (
            <Chip size="sm" variant="soft" color="default">
              跟随渠道
            </Chip>
          );
        }
        return (
          <div className="flex flex-wrap items-center gap-1">
            {explicitGroupIds.map((gid) => (
              <Chip key={gid} size="sm" variant="primary" color="accent">
                {groupNameMap.get(gid) ?? gid}
              </Chip>
            ))}
          </div>
        );
      },
    }),
    keyColumnHelper.accessor("healthScore", {
      header: "健康状态",
      cell: (info) => {
        const row = info.row.original;
        const blocked = row.blockedModels ?? [];
        const pct = Math.max(
          0,
          Math.min(100, row.healthScore <= 1 ? row.healthScore * 100 : row.healthScore),
        );
        return (
          <div className="flex min-w-[92px] flex-col gap-1">
            <div className="flex items-center justify-between gap-1.5">
              <HealthTierChip tier={row.tier} />
              <span className="font-mono text-xs tabular-nums">{pct.toFixed(0)}</span>
            </div>
            <Meter
              aria-label={`${row.name} 健康分`}
              value={pct}
              size="sm"
              color={
                row.tier === "healthy"
                  ? "success"
                  : row.tier === "banned"
                    ? "danger"
                    : "warning"
              }
            >
              <Meter.Track>
                <Meter.Fill />
              </Meter.Track>
            </Meter>
            {(row.cooldownRemainingSec > 0 || row.outlierEjected || blocked.length > 0) && (
              <div className="flex flex-wrap items-center gap-1 pt-0.5">
                {row.cooldownRemainingSec > 0 && (
                  <Chip size="sm" variant="soft" color="warning" className="font-mono">
                    冷却 {formatDurationSec(row.cooldownRemainingSec)}
                  </Chip>
                )}
                {row.outlierEjected && (
                  <Chip size="sm" variant="soft" color="danger">
                    离群隔离
                  </Chip>
                )}
                {blocked.map((m) => (
                  <Chip key={m} size="sm" variant="soft" color="danger">
                    局部×{m}
                  </Chip>
                ))}
              </div>
            )}
          </div>
        );
      },
    }),
    keyColumnHelper.accessor("estTtftMs", {
      header: "延迟 / 失败",
      cell: (info) => {
        const row = info.row.original;
        return (
          <div className="flex flex-col text-xs tabular-nums whitespace-nowrap">
            <span className="font-mono text-foreground">{formatMs(row.estTtftMs)}</span>
            <span className="text-muted">失败 {formatRatioPct(row.estFailureRate, 2)}</span>
          </div>
        );
      },
    }),
    keyColumnHelper.accessor("activeInflight", {
      header: "并发 / 限流",
      cell: (info) => {
        const row = info.row.original;
        const rpm = row.currentRpm ?? 0;
        const tpm = row.currentTpm ?? 0;
        const queued = row.queuedWaiters ?? 0;
        return (
          <div className="flex flex-col gap-0.5 font-mono text-xs tabular-nums whitespace-nowrap">
            <div className="flex items-center gap-1">
              <span className="text-foreground">
                {row.activeInflight}/{row.effectiveLimit}
              </span>
              <span className="text-[11px] text-muted">(限 {row.maxConcurrency})</span>
              {queued > 0 && (
                <Chip size="sm" variant="soft" color="warning">
                  排 {queued}
                </Chip>
              )}
            </div>
            <span className="text-[11px] text-muted">
              RPM {rpm}
              {row.rpmLimit > 0 ? `/${row.rpmLimit}` : ""}
              {(row.tpmLimit > 0 || tpm > 0) && (
                <>
                  {" · TPM "}
                  {formatCompactNumber(tpm)}
                  {row.tpmLimit > 0 ? `/${formatCompactNumber(row.tpmLimit)}` : ""}
                </>
              )}
            </span>
          </div>
        );
      },
    }),
    keyColumnHelper.accessor("effectiveCostMultiplier", {
      header: "有效倍率 / 权重",
      cell: (info) => {
        const row = info.row.original;
        const upstreamCoef = upstream.costMultiplier > 0 ? upstream.costMultiplier : 1;
        const groupMult = row.groupMultiplier > 0 ? row.groupMultiplier : 1;
        const effCost =
          row.effectiveCostMultiplier > 0
            ? row.effectiveCostMultiplier
            : upstreamCoef * groupMult;
        const prio = row.priorityOverride ?? upstream.defaultPriority;
        const weight = row.weightOverride ?? upstream.defaultWeight;
        const ratioSourceText = formatRatioSourceLabel(row.ratioSource);
        return (
          <div className="flex flex-col text-xs tabular-nums whitespace-nowrap">
            <div className="flex items-center gap-1.5">
              <span className="font-mono font-medium text-foreground">
                ×{formatMultiplierCompact(effCost)}
              </span>
              {upstreamCoef !== 1 && (
                <span className="font-mono text-[11px] text-muted">
                  ({formatMultiplierCompact(upstreamCoef)}×{formatMultiplierCompact(groupMult)})
                </span>
              )}
              {row.upstreamGroup && (
                <span className="text-muted">· {row.upstreamGroup}</span>
              )}
            </div>
            <span className="text-muted">
              P{prio} · W{weight}
              {ratioSourceText ? ` · ${ratioSourceText}` : ""}
            </span>
          </div>
        );
      },
    }),
    keyColumnHelper.display({
      id: "actions",
      header: "操作",
      cell: (info) => {
        const row = info.row.original;
        return (
          <div className="flex items-center gap-0.5">
            <Tooltip delay={250}>
              <Button
                isIconOnly
                size="sm"
                variant="ghost"
                aria-label={`同步倍率 ${row.name}`}
                isPending={isSyncingRatio(row.id)}
                onPress={() => onSyncRatio(row)}
              >
                <CircleDollar className="size-3.5" />
              </Button>
              <Tooltip.Content>同步倍率</Tooltip.Content>
            </Tooltip>

            <Tooltip delay={250}>
              <Button
                isIconOnly
                size="sm"
                variant="ghost"
                aria-label={`在线拨测 ${row.name}`}
                isPending={isProbingKey(row.id)}
                onPress={() => onProbeKey(row, upstream.probeModel || undefined)}
              >
                <Play className="size-3.5" />
              </Button>
              <Tooltip.Content>连通性测试</Tooltip.Content>
            </Tooltip>

            <Tooltip delay={250}>
              <Button
                isIconOnly
                size="sm"
                variant="ghost"
                aria-label={`重置 ${row.name} 健康状态`}
                isPending={isResettingHealth(row.id)}
                onPress={() => onResetHealth(row.id)}
              >
                <ArrowsRotateRight className="size-3.5" />
              </Button>
              <Tooltip.Content>重置冷却状态</Tooltip.Content>
            </Tooltip>

            <Tooltip delay={250}>
              <Button
                isIconOnly
                size="sm"
                variant="ghost"
                aria-label={`编辑密钥 ${row.name}`}
                onPress={() => onEditKey(upstream, row)}
              >
                <Pencil className="size-3.5" />
              </Button>
              <Tooltip.Content>编辑密钥</Tooltip.Content>
            </Tooltip>

            <Tooltip delay={250}>
              <Button
                isIconOnly
                size="sm"
                variant="ghost"
                aria-label={`删除密钥 ${row.name}`}
                onPress={() => onDeleteKey(row)}
              >
                <TrashBin className="size-3.5 text-danger" />
              </Button>
              <Tooltip.Content>删除密钥</Tooltip.Content>
            </Tooltip>
          </div>
        );
      },
    }),
  ];
}
