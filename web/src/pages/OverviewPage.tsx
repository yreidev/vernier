import { useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { createColumnHelper } from "@tanstack/react-table";
import {
  Area,
  AreaChart,
  CartesianGrid,
  ResponsiveContainer,
  Tooltip as RechartsTooltip,
  XAxis,
  YAxis,
} from "recharts";
import {
  Alert,
  Button,
  Card,
  Chip,
  Meter,
  Skeleton,
} from "@heroui/react";
import {
  ArrowRight,
  ChartAreaStacked,
  CircleCheck,
  Database,
  Pulse,
  Thunderbolt,
} from "@gravity-ui/icons";
import {
  apiClient,
  unwrapData,
  type KeyHealthMatrixItem,
} from "../api/client";
import {
  formatDurationSec,
  formatMs,
  formatRatioPct,
  formatTimeShort,
} from "../lib/format";
import { KpiCard } from "../components/domain/KpiCard";
import { ChartTooltip } from "../components/domain/ChartTooltip";
import {
  HealthTierChip,
  ProtocolChip,
} from "../components/domain/HealthTierChip";
import { DataTable } from "../components/common/DataTable";
import { SegmentedTabs } from "../components/common/SegmentedTabs";

const WINDOW_OPTIONS = [
  { key: "15", label: "15 分钟", minutes: 15 },
  { key: "60", label: "1 小时", minutes: 60 },
  { key: "360", label: "6 小时", minutes: 360 },
  { key: "1440", label: "24 小时", minutes: 1440 },
] as const;

const matrixColumnHelper = createColumnHelper<KeyHealthMatrixItem>();

export interface OverviewPageProps {
  onNavigate: (path: string) => void;
}

export function OverviewPage({ onNavigate }: OverviewPageProps) {
  const [windowKey, setWindowKey] = useState<string>("60");
  const windowMinutes = Number(windowKey) || 60;

  const overviewQuery = useQuery({
    queryKey: ["overview", windowMinutes],
    queryFn: async () => {
      const res = await apiClient.GET("/overview", {
        params: { query: { windowMinutes } },
      });
      return unwrapData(res);
    },
    refetchInterval: 5_000,
  });

  const data = overviewQuery.data;

  const chartData = useMemo(
    () =>
      (data?.series ?? []).map((b) => ({
        time: formatTimeShort(b.timestamp),
        requests: b.requests,
        errors: b.errors,
        ttftP50Ms: Math.round(b.ttftP50Ms),
        ttftP95Ms: Math.round(b.ttftP95Ms),
        cacheHitPct: Number((b.cacheHitRate * 100).toFixed(1)),
      })),
    [data?.series],
  );

  const matrixColumns = useMemo(
    () => [
      matrixColumnHelper.accessor("keyName", {
        header: "密钥 / 所属渠道",
        cell: (info) => {
          const row = info.row.original;
          return (
            <div className="flex flex-col gap-0.5">
              <div className="flex items-center gap-2">
                <span className="font-medium text-foreground">{row.keyName}</span>
                {!row.enabled && (
                  <Chip size="sm" variant="soft" color="default">
                    已停用
                  </Chip>
                )}
              </div>
              <div className="flex items-center gap-1.5 text-xs text-muted">
                <span>{row.upstreamName}</span>
                <ProtocolChip protocol={row.protocol} />
              </div>
            </div>
          );
        },
      }),
      matrixColumnHelper.accessor("healthScore", {
        header: "健康度",
        cell: (info) => {
          const row = info.row.original;
          const pct = Math.max(
            0,
            Math.min(100, row.healthScore <= 1 ? row.healthScore * 100 : row.healthScore),
          );
          const color =
            row.tier === "healthy"
              ? "success"
              : row.tier === "banned"
                ? "danger"
                : "warning";
          return (
            <div className="flex min-w-[130px] flex-col gap-1.5">
              <div className="flex items-center justify-between gap-2">
                <HealthTierChip tier={row.tier} />
                <span className="font-mono text-xs font-medium tabular-nums">
                  {pct.toFixed(0)}
                </span>
              </div>
              <Meter
                aria-label={`${row.keyName} 健康分`}
                value={pct}
                size="sm"
                color={color}
              >
                <Meter.Track>
                  <Meter.Fill />
                </Meter.Track>
              </Meter>
            </div>
          );
        },
      }),
      matrixColumnHelper.accessor("activeInflight", {
        header: "并发占用",
        cell: (info) => {
          const row = info.row.original;
          const util =
            row.effectiveLimit > 0
              ? Math.round((row.activeInflight / row.effectiveLimit) * 100)
              : 0;
          return (
            <div className="flex flex-col text-xs tabular-nums">
              <span className="font-mono font-medium text-foreground">
                {row.activeInflight} / {row.effectiveLimit}
                <span className="text-muted"> (上限 {row.maxConcurrency})</span>
              </span>
              <span className="text-muted">占用率 {util}%</span>
            </div>
          );
        },
      }),
      matrixColumnHelper.accessor("estTtftMs", {
        header: "预估首字 / 失败率",
        cell: (info) => {
          const row = info.row.original;
          return (
            <div className="flex flex-col text-xs tabular-nums">
              <span className="font-mono text-foreground">
                {formatMs(row.estTtftMs)}
              </span>
              <span className="text-muted">
                失败率 {formatRatioPct(row.estFailureRate, 2)}
              </span>
            </div>
          );
        },
      }),
      matrixColumnHelper.accessor("cooldownRemainingSec", {
        header: "冷却与限流状态",
        cell: (info) => {
          const row = info.row.original;
          return (
            <div className="flex flex-wrap items-center gap-1.5">
              {row.cooldownRemainingSec > 0 ? (
                <Chip size="sm" variant="soft" color="warning" className="font-mono">
                  冷却 {formatDurationSec(row.cooldownRemainingSec)}
                </Chip>
              ) : (
                <span className="text-xs text-muted">无冷却</span>
              )}
              {row.outlierEjected && (
                <Chip size="sm" variant="soft" color="danger">
                  离群驱逐
                </Chip>
              )}
              {row.blockedModels.slice(0, 2).map((model) => (
                <Chip key={model} size="sm" variant="soft" color="danger">
                  禁:{model}
                </Chip>
              ))}
              {row.blockedModels.length > 2 && (
                <Chip size="sm" variant="soft" color="default">
                  +{row.blockedModels.length - 2}
                </Chip>
              )}
            </div>
          );
        },
      }),
    ],
    [],
  );

  const hasRequests = (data?.totalRequests ?? 0) > 0;
  const hasLatencySample = hasRequests || (data?.ttftP50Ms ?? 0) > 0;
  const hasHedged = hasRequests && (data?.hedgeRate ?? 0) > 0;
  const successRatePct = hasRequests ? (data?.successRate ?? 0) * 100 : 100;
  const errorRatePct = hasRequests ? Math.max(0, 100 - successRatePct) : 0;
  const cacheHitPct = hasRequests ? (data?.cacheHitRate ?? 0) * 100 : 0;

  return (
    <div className="flex flex-col gap-6">
      {/* Header Row */}
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h1 className="text-xl font-semibold tracking-tight text-foreground">
            运行概览
          </h1>
          <p className="mt-0.5 text-sm text-muted">
            实时监控请求吞吐、首字响应延迟、缓存命中率与上游密钥健康状态
          </p>
        </div>

        <SegmentedTabs
          ariaLabel="统计时间窗口"
          items={WINDOW_OPTIONS.map((opt) => ({ id: opt.key, label: opt.label }))}
          value={windowKey}
          onChange={setWindowKey}
        />
      </div>

      {overviewQuery.isError && (
        <Alert status="danger">
          <Alert.Indicator />
          <Alert.Content>
            <Alert.Title>概览数据加载失败</Alert.Title>
            <Alert.Description>
              {(overviewQuery.error as Error)?.message ?? "请确认后端服务已启动"}
            </Alert.Description>
          </Alert.Content>
        </Alert>
      )}

      {/* Top 4 KPI Cards */}
      <div className="grid grid-cols-1 gap-4 sm:grid-cols-2 xl:grid-cols-4">
        {overviewQuery.isPending && !data ? (
          Array.from({ length: 4 }).map((_, i) => (
            <Skeleton key={i} className="h-[132px] rounded-2xl" />
          ))
        ) : (
          <>
            <KpiCard
              title="请求总量"
              value={data?.totalRequests ?? 0}
              icon={<ChartAreaStacked className="size-4" />}
              tone="accent"
              badgeText={`并发 ${data?.activeInflight ?? 0}`}
              badgeColor={(data?.activeInflight ?? 0) > 0 ? "accent" : "default"}
              subtitle={`近 ${data?.windowMinutes ?? windowMinutes} 分钟累计请求`}
            />

            <KpiCard
              title="请求成功率"
              value={Number(successRatePct.toFixed(2))}
              emptyText={hasRequests ? undefined : "—"}
              suffix="%"
              format={{ maximumFractionDigits: 2 }}
              icon={<CircleCheck className="size-4" />}
              tone={
                !hasRequests
                  ? "success"
                  : successRatePct >= 98
                    ? "success"
                    : successRatePct >= 90
                      ? "warning"
                      : "danger"
              }
              badgeText={hasRequests ? `错误 ${errorRatePct.toFixed(1)}%` : "暂无请求"}
              badgeColor={
                !hasRequests
                  ? "default"
                  : errorRatePct > 5
                    ? "danger"
                    : errorRatePct > 1
                      ? "warning"
                      : "success"
              }
              progressValue={hasRequests ? successRatePct : 0}
              progressColor={
                !hasRequests
                  ? "default"
                  : successRatePct >= 98
                    ? "success"
                    : successRatePct >= 90
                      ? "warning"
                      : "danger"
              }
              subtitle={`重试预算占用 ${formatRatioPct(data?.retryBudgetActiveRatio ?? 0, 1)}`}
            />

            <KpiCard
              title="首字延迟"
              value={Math.round(data?.ttftP50Ms ?? 0)}
              emptyText={hasLatencySample ? undefined : "—"}
              suffix=" ms"
              icon={<Thunderbolt className="size-4" />}
              tone="warning"
              badgeText={
                hasLatencySample ? `P95 ${formatMs(data?.ttftP95Ms ?? 0)}` : "P95 —"
              }
              badgeColor={
                hasLatencySample && (data?.ttftP95Ms ?? 0) > 4000
                  ? "warning"
                  : "default"
              }
              subtitle={`P50 中位 · 平均生成 ${(data?.avgTps ?? 0).toFixed(1)} tok/s`}
            />

            <KpiCard
              title="缓存命中率"
              value={Number(cacheHitPct.toFixed(1))}
              emptyText={hasRequests ? undefined : "—"}
              suffix="%"
              format={{ maximumFractionDigits: 1 }}
              icon={<Database className="size-4" />}
              tone="success"
              badgeText={
                hasHedged
                  ? `对冲胜率 ${formatRatioPct(data?.hedgeWinRate ?? 0, 0)}`
                  : "对冲胜率 —"
              }
              badgeColor={hasHedged ? "accent" : "default"}
              progressValue={hasRequests ? cacheHitPct : 0}
              progressColor={hasRequests ? "accent" : "default"}
              subtitle={`慢请求对冲触发率 ${formatRatioPct(data?.hedgeRate ?? 0, 1)}`}
            />
          </>
        )}
      </div>

      {/* Dual Trend Area Charts */}
      <div className="grid grid-cols-1 gap-4 xl:grid-cols-2">
        <Card className="border border-border/70 bg-surface p-5 shadow-xs">
          <Card.Header className="mb-3 flex flex-row items-center justify-between gap-2 p-0">
            <div>
              <Card.Title className="text-base font-semibold">
                请求吞吐与错误趋势
              </Card.Title>
              <Card.Description className="text-xs text-muted">
                按时间分桶聚合的请求量与异常数
              </Card.Description>
            </div>
            <div className="flex items-center gap-3 text-xs text-muted">
              <span className="flex items-center gap-1.5">
                <span className="size-2 rounded-full bg-accent" />
                总请求
              </span>
              <span className="flex items-center gap-1.5">
                <span className="size-2 rounded-full bg-danger" />
                错误数
              </span>
            </div>
          </Card.Header>
          <Card.Content className="block h-[260px] w-full p-0">
            {chartData.length === 0 ? (
              <div className="flex h-full items-center justify-center rounded-xl border border-dashed border-border text-sm text-muted">
                当前时间窗口暂无请求样本
              </div>
            ) : (
              <ResponsiveContainer width="100%" height={260} minWidth={0}>
                <AreaChart
                  data={chartData}
                  margin={{ top: 8, right: 8, left: -16, bottom: 0 }}
                >
                  <defs>
                    <linearGradient id="reqFill" x1="0" y1="0" x2="0" y2="1">
                      <stop offset="5%" stopColor="var(--accent)" stopOpacity={0.32} />
                      <stop offset="95%" stopColor="var(--accent)" stopOpacity={0.0} />
                    </linearGradient>
                    <linearGradient id="errFill" x1="0" y1="0" x2="0" y2="1">
                      <stop offset="5%" stopColor="var(--danger)" stopOpacity={0.3} />
                      <stop offset="95%" stopColor="var(--danger)" stopOpacity={0.0} />
                    </linearGradient>
                  </defs>
                  <CartesianGrid
                    stroke="var(--separator)"
                    strokeDasharray="3 3"
                    vertical={false}
                  />
                  <XAxis
                    dataKey="time"
                    tick={{ fontSize: 11, fill: "var(--muted)" }}
                    axisLine={false}
                    tickLine={false}
                  />
                  <YAxis
                    tick={{ fontSize: 11, fill: "var(--muted)" }}
                    axisLine={false}
                    tickLine={false}
                    allowDecimals={false}
                  />
                  <RechartsTooltip
                    content={
                      <ChartTooltip
                        valueFormatter={(v, key) =>
                          key === "errors" ? `${v} 次错误` : `${v} 次请求`
                        }
                      />
                    }
                  />
                  <Area
                    type="monotone"
                    dataKey="requests"
                    name="总请求"
                    stroke="var(--accent)"
                    strokeWidth={2}
                    fill="url(#reqFill)"
                  />
                  <Area
                    type="monotone"
                    dataKey="errors"
                    name="错误数"
                    stroke="var(--danger)"
                    strokeWidth={2}
                    fill="url(#errFill)"
                  />
                </AreaChart>
              </ResponsiveContainer>
            )}
          </Card.Content>
        </Card>

        <Card className="border border-border/70 bg-surface p-5 shadow-xs">
          <Card.Header className="mb-3 flex flex-row items-center justify-between gap-2 p-0">
            <div>
              <Card.Title className="text-base font-semibold">
                TTFT P50 / P95 与缓存命中率
              </Card.Title>
              <Card.Description className="text-xs text-muted">
                首字延迟分位（ms）与前缀缓存命中率（%）
              </Card.Description>
            </div>
            <div className="flex items-center gap-3 text-xs text-muted">
              <span className="flex items-center gap-1.5">
                <span className="size-2 rounded-full bg-accent" />
                P50
              </span>
              <span className="flex items-center gap-1.5">
                <span className="size-2 rounded-full bg-warning" />
                P95
              </span>
              <span className="flex items-center gap-1.5">
                <span className="size-2 rounded-full bg-success" />
                缓存%
              </span>
            </div>
          </Card.Header>
          <Card.Content className="block h-[260px] w-full p-0">
            {chartData.length === 0 ? (
              <div className="flex h-full items-center justify-center rounded-xl border border-dashed border-border text-sm text-muted">
                当前时间窗口暂无延迟与缓存数据
              </div>
            ) : (
              <ResponsiveContainer width="100%" height={260} minWidth={0}>
                <AreaChart
                  data={chartData}
                  margin={{ top: 8, right: 8, left: -12, bottom: 0 }}
                >
                  <defs>
                    <linearGradient id="p50Fill" x1="0" y1="0" x2="0" y2="1">
                      <stop offset="5%" stopColor="var(--accent)" stopOpacity={0.24} />
                      <stop offset="95%" stopColor="var(--accent)" stopOpacity={0.0} />
                    </linearGradient>
                    <linearGradient id="p95Fill" x1="0" y1="0" x2="0" y2="1">
                      <stop offset="5%" stopColor="var(--warning)" stopOpacity={0.22} />
                      <stop offset="95%" stopColor="var(--warning)" stopOpacity={0.0} />
                    </linearGradient>
                  </defs>
                  <CartesianGrid
                    stroke="var(--separator)"
                    strokeDasharray="3 3"
                    vertical={false}
                  />
                  <XAxis
                    dataKey="time"
                    tick={{ fontSize: 11, fill: "var(--muted)" }}
                    axisLine={false}
                    tickLine={false}
                  />
                  <YAxis
                    yAxisId="ms"
                    tick={{ fontSize: 11, fill: "var(--muted)" }}
                    axisLine={false}
                    tickLine={false}
                  />
                  <YAxis
                    yAxisId="pct"
                    orientation="right"
                    domain={[0, 100]}
                    tick={{ fontSize: 11, fill: "var(--muted)" }}
                    axisLine={false}
                    tickLine={false}
                  />
                  <RechartsTooltip
                    content={
                      <ChartTooltip
                        valueFormatter={(v, key) =>
                          key === "cacheHitPct" ? `${v.toFixed(1)}%` : `${v} ms`
                        }
                      />
                    }
                  />
                  <Area
                    yAxisId="ms"
                    type="monotone"
                    dataKey="ttftP95Ms"
                    name="TTFT P95"
                    stroke="var(--warning)"
                    strokeWidth={2}
                    fill="url(#p95Fill)"
                  />
                  <Area
                    yAxisId="ms"
                    type="monotone"
                    dataKey="ttftP50Ms"
                    name="TTFT P50"
                    stroke="var(--accent)"
                    strokeWidth={2}
                    fill="url(#p50Fill)"
                  />
                  <Area
                    yAxisId="pct"
                    type="monotone"
                    dataKey="cacheHitPct"
                    name="缓存命中率"
                    stroke="var(--success)"
                    strokeWidth={2}
                    fill="none"
                  />
                </AreaChart>
              </ResponsiveContainer>
            )}
          </Card.Content>
        </Card>
      </div>

      {/* Live Upstream Key Health Matrix */}
      <Card className="border border-border/70 bg-surface p-5 shadow-xs">
        <Card.Header className="mb-4 flex flex-row flex-wrap items-center justify-between gap-3 p-0">
          <div className="flex items-center gap-2.5">
            <div className="metric-card__icon metric-card__icon--success">
              <Pulse className="size-4" />
            </div>
            <div>
              <Card.Title className="text-base font-semibold">
                上游密钥健康状态
              </Card.Title>
              <Card.Description className="text-xs text-muted">
                实时展示各渠道密钥的健康评分、并发占用、冷却倒计时与模型可用状态
              </Card.Description>
            </div>
          </div>

          <Button
            size="sm"
            variant="secondary"
            onPress={() => onNavigate("/upstreams")}
          >
            管理上游渠道
            <ArrowRight className="size-3.5" />
          </Button>
        </Card.Header>

        <Card.Content className="p-0">
          <DataTable
            ariaLabel="实时上游 Key 健康矩阵"
            data={data?.keyMatrix ?? []}
            columns={matrixColumns}
            getRowId={(row) => row.keyId}
            pageSize={8}
            variant="secondary"
            emptyState="暂无已配置的上游密钥，点击右上角前往上游密钥池添加"
          />
        </Card.Content>
      </Card>
    </div>
  );
}
