import {
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type ReactNode,
} from "react";
import { Button, Card, Chip } from "@heroui/react";
import {
  ChevronDown,
  ChevronRight,
  Code,
  Cpu,
  Globe,
  Sparkles,
  Terminal,
} from "@gravity-ui/icons";
import type {
  LiveRouteFlow,
  Protocol,
  TopologyGroup,
  TopologyLane,
} from "../../api/client";
import {
  createPrivacyMasker,
  formatMs,
  type PrivacyMasker,
} from "../../lib/format";
import { VernierLogo } from "../common/VernierLogo";
import { ProtocolChip, StrategyChip } from "./HealthTierChip";

interface ClientPresentation {
  name: string;
  icon: ReactNode;
  accentClass: string;
}

function resolveClientPresentation(
  clientAgent?: string,
  protocol?: Protocol,
): ClientPresentation {
  const ua = (clientAgent ?? "").toLowerCase();
  if (ua.includes("claude")) {
    return {
      name: "Claude Code",
      icon: <Terminal className="size-4" />,
      accentClass: "bg-warning/15 text-warning",
    };
  }
  if (ua.includes("codex")) {
    return {
      name: "Codex",
      icon: <Code className="size-4" />,
      accentClass: "bg-success/15 text-success",
    };
  }
  if (ua.includes("gemini")) {
    return {
      name: "Gemini",
      icon: <Sparkles className="size-4" />,
      accentClass: "bg-accent/15 text-accent",
    };
  }
  if (ua.includes("cursor")) {
    return {
      name: "Cursor",
      icon: <Cpu className="size-4" />,
      accentClass: "bg-accent/15 text-accent",
    };
  }
  if (clientAgent && clientAgent.trim()) {
    return {
      name: clientAgent.trim(),
      icon: <Globe className="size-4" />,
      accentClass: "bg-default text-foreground",
    };
  }
  if (protocol === "anthropic") {
    return {
      name: "Claude SDK",
      icon: <Terminal className="size-4" />,
      accentClass: "bg-warning/15 text-warning",
    };
  }
  if (protocol === "gemini") {
    return {
      name: "Gemini SDK",
      icon: <Sparkles className="size-4" />,
      accentClass: "bg-accent/15 text-accent",
    };
  }
  return {
    name: "OpenAI SDK",
    icon: <Code className="size-4" />,
    accentClass: "bg-success/15 text-success",
  };
}

function formatFlowDecision(flow?: LiveRouteFlow): {
  text: string;
  color: "default" | "accent" | "success" | "warning" | "danger";
  isActive: boolean;
} {
  if (!flow) {
    return { text: "空闲就绪", color: "default", isActive: false };
  }
  if (flow.state === "in_flight" || flow.state === "hedging") {
    const sec = (Math.max(0, flow.elapsedMs) / 1000).toFixed(1);
    return {
      text: flow.state === "hedging" ? `并发对冲中 · ${sec}s` : `生成中 · ${sec}s`,
      color: "accent",
      isActive: true,
    };
  }
  if (flow.state === "queued") {
    return {
      text: `排队等待 · ${formatMs(flow.elapsedMs)}`,
      color: "warning",
      isActive: true,
    };
  }
  if (flow.state === "canceled" || flow.statusCode === 499) {
    return {
      text: "499 · 已取消 · 已交回客户端",
      color: "warning",
      isActive: false,
    };
  }
  if (flow.state === "switched" || flow.switched) {
    const base = flow.statusCode > 0 ? `${flow.statusCode} · ` : "";
    return {
      text: `${base}已无感切换`,
      color: "accent",
      isActive: false,
    };
  }
  if (flow.state === "completed") {
    const ttftText = flow.ttftMs > 0 ? `首字 ${formatMs(flow.ttftMs)}` : formatMs(flow.elapsedMs);
    return {
      text: `${flow.statusCode || 200} · ${ttftText}`,
      color: "success",
      isActive: false,
    };
  }
  return {
    text: `${flow.statusCode || "ERR"} · ${flow.statusSummary || "请求异常"}`,
    color: "danger",
    isActive: false,
  };
}

function getLaneStrokeColor(lane: TopologyLane, isActive: boolean): string {
  if (isActive) return "var(--accent)";
  if (!lane.enabled) return "var(--border)";
  if (lane.latestFlow?.state === "error" || lane.tier === "banned") return "var(--danger)";
  if (
    lane.latestFlow?.state === "canceled" ||
    lane.tier === "warm" ||
    lane.tier === "risky"
  ) {
    return "var(--warning)";
  }
  return "var(--success)";
}

interface CurveSegment {
  id: string;
  d: string;
  stroke: string;
  strokeWidth: number;
  active: boolean;
  opacity: number;
}

interface TopologyGroupCardProps {
  group: TopologyGroup;
  gatewayAddr: string;
  masker: PrivacyMasker;
  onSelectRequest?: (requestId: string) => void;
}

function TopologyGroupCard({
  group,
  gatewayAddr,
  masker,
  onSelectRequest,
}: TopologyGroupCardProps) {
  const [collapsed, setCollapsed] = useState(false);
  const canvasRef = useRef<HTMLDivElement | null>(null);
  const centerRef = useRef<HTMLDivElement | null>(null);
  const leftRefs = useRef<Array<HTMLDivElement | null>>([]);
  const laneRefs = useRef<Array<HTMLButtonElement | null>>([]);

  const [svgBox, setSvgBox] = useState<{ width: number; height: number }>({
    width: 960,
    height: 240,
  });
  const [curves, setCurves] = useState<CurveSegment[]>([]);

  const visibleClients = useMemo(
    () => group.activeClients.slice(0, 4),
    [group.activeClients],
  );
  const leftCount = Math.max(1, visibleClients.length);
  const lanes = group.lanes;

  const displayAddr = masker.maskAddress(gatewayAddr || "127.0.0.1:18080");

  useLayoutEffect(() => {
    if (collapsed) return;

    const computeCurves = () => {
      const container = canvasRef.current;
      const center = centerRef.current;
      const rect = container?.getBoundingClientRect();
      const centerRect = center?.getBoundingClientRect();

      const hasLayout = Boolean(
        rect && rect.width > 0 && rect.height > 0 && centerRect && centerRect.width > 0,
      );

      const width = hasLayout && rect ? rect.width : 960;
      const height =
        hasLayout && rect ? rect.height : Math.max(180, Math.max(leftCount, lanes.length, 1) * 76);

      const centerLeftX =
        hasLayout && rect && centerRect ? centerRect.left - rect.left : width * 0.38;
      const centerRightX =
        hasLayout && rect && centerRect ? centerRect.right - rect.left : width * 0.6;
      const centerMidY =
        hasLayout && rect && centerRect
          ? centerRect.top - rect.top + centerRect.height / 2
          : height / 2;

      const nextCurves: CurveSegment[] = [];

      // Left -> Center curves
      for (let i = 0; i < leftCount; i += 1) {
        const el = leftRefs.current[i];
        const elRect = el?.getBoundingClientRect();
        const x1 =
          hasLayout && rect && elRect && elRect.width > 0
            ? elRect.right - rect.left
            : width * 0.27;
        const y1 =
          hasLayout && rect && elRect && elRect.height > 0
            ? elRect.top - rect.top + elRect.height / 2
            : ((i + 0.5) / leftCount) * height;
        const x2 = centerLeftX;
        const y2 = centerMidY;
        const dx = Math.max(24, (x2 - x1) * 0.5);
        const flow = visibleClients[i];
        const isActive =
          flow?.state === "in_flight" ||
          flow?.state === "hedging" ||
          flow?.state === "queued";

        nextCurves.push({
          id: `in-${i}-${flow?.requestId ?? "ready"}`,
          d: `M ${x1.toFixed(1)} ${y1.toFixed(1)} C ${(x1 + dx).toFixed(1)} ${y1.toFixed(1)}, ${(x2 - dx).toFixed(1)} ${y2.toFixed(1)}, ${x2.toFixed(1)} ${y2.toFixed(1)}`,
          stroke: isActive
            ? "var(--accent)"
            : flow?.state === "error"
              ? "var(--danger)"
              : flow
                ? "var(--success)"
                : "var(--border)",
          strokeWidth: isActive ? 2.8 : flow ? 2.2 : 1.6,
          active: isActive,
          opacity: flow ? 0.85 : 0.6,
        });
      }

      // Center -> Right Lane curves
      const laneTotal = Math.max(1, lanes.length);
      for (let i = 0; i < lanes.length; i += 1) {
        const lane = lanes[i]!;
        const el = laneRefs.current[i];
        const elRect = el?.getBoundingClientRect();
        const x1 = centerRightX;
        const y1 = centerMidY;
        const x2 =
          hasLayout && rect && elRect && elRect.width > 0
            ? elRect.left - rect.left
            : width * 0.69;
        const y2 =
          hasLayout && rect && elRect && elRect.height > 0
            ? elRect.top - rect.top + elRect.height / 2
            : ((i + 0.5) / laneTotal) * height;
        const dx = Math.max(28, (x2 - x1) * 0.52);

        const isActive =
          lane.inflightCount > 0 ||
          lane.latestFlow?.state === "in_flight" ||
          lane.latestFlow?.state === "hedging" ||
          lane.latestFlow?.state === "queued";

        const share = Number.isFinite(lane.trafficShare)
          ? Math.min(1, Math.max(0, lane.trafficShare))
          : 0;
        const strokeWidth = Number((1.6 + share * 3.2 + (isActive ? 0.6 : 0)).toFixed(2));

        nextCurves.push({
          id: `out-${lane.keyId}-${i}`,
          d: `M ${x1.toFixed(1)} ${y1.toFixed(1)} C ${(x1 + dx).toFixed(1)} ${y1.toFixed(1)}, ${(x2 - dx).toFixed(1)} ${y2.toFixed(1)}, ${x2.toFixed(1)} ${y2.toFixed(1)}`,
          stroke: getLaneStrokeColor(lane, isActive),
          strokeWidth,
          active: isActive,
          opacity: lane.enabled ? (isActive ? 0.95 : 0.72) : 0.35,
        });
      }

      setSvgBox({ width, height });
      setCurves(nextCurves);
    };

    computeCurves();

    if (typeof ResizeObserver === "undefined" || !canvasRef.current) {
      return;
    }

    const observer = new ResizeObserver(() => {
      computeCurves();
    });
    observer.observe(canvasRef.current);
    return () => observer.disconnect();
  }, [collapsed, leftCount, lanes, visibleClients]);

  return (
    <Card
      className="overflow-hidden border border-border/80 bg-surface p-0 shadow-xs"
      data-testid={`topology-group-${group.groupId}`}
    >
      {/* Top Group Summary Header */}
      <div className="flex flex-wrap items-center justify-between gap-3 border-b border-border/60 bg-surface-secondary/35 px-4 py-3 sm:px-5">
        <div className="flex min-w-0 flex-wrap items-center gap-2">
          <Button
            isIconOnly
            size="sm"
            variant="ghost"
            aria-label={collapsed ? `展开分组 ${group.groupName}` : `折叠分组 ${group.groupName}`}
            onPress={() => setCollapsed((prev) => !prev)}
          >
            {collapsed ? (
              <ChevronRight className="size-4" />
            ) : (
              <ChevronDown className="size-4" />
            )}
          </Button>
          <span className="text-sm font-semibold text-foreground">
            {group.groupName}
          </span>
          <span className="text-xs text-muted">·</span>
          <Chip size="sm" variant="soft" color="default" className="tabular-nums">
            启用 {group.enabledKeyCount} 个密钥
          </Chip>
          <StrategyChip strategy={group.routingStrategy} />
          {group.fallbackGroupIds.length > 0 && (
            <Chip size="sm" variant="soft" color="accent" className="tabular-nums">
              溢出兜底 {group.fallbackGroupIds.length} 组
            </Chip>
          )}
        </div>

        <div className="flex flex-wrap items-center gap-2 text-xs tabular-nums">
          <span className="rounded-lg bg-surface px-2 py-0.5 font-mono text-muted">
            {group.groupSlug}
          </span>
          {group.inflightCount > 0 && (
            <Chip size="sm" variant="soft" color="accent">
              在途 {group.inflightCount}
            </Chip>
          )}
          {group.queuedCount > 0 && (
            <Chip size="sm" variant="soft" color="warning">
              排队 {group.queuedCount}
            </Chip>
          )}
        </div>
      </div>

      {!collapsed && (
        <>
          {/* Single-key friendly guidance banner */}
          {group.enabledKeyCount === 1 && (
            <div className="border-b border-border/60 bg-accent/5 px-5 py-2 text-xs text-muted">
              当前分组仅启用 1 把密钥，请求固定直达；添加多把密钥后将按策略自动分流
            </div>
          )}

          {/* Three-Column Flow Canvas */}
          <div className="relative p-4 sm:p-5">
            <div
              ref={canvasRef}
              className="relative grid grid-cols-1 items-center gap-6 md:grid-cols-[minmax(190px,0.95fr)_minmax(170px,0.75fr)_minmax(280px,1.5fr)] md:gap-8 lg:gap-12"
            >
              {/* Desktop SVG Bezier Flow Overlay */}
              <svg
                aria-hidden="true"
                data-testid="routing-flow-svg"
                className="pointer-events-none absolute inset-0 hidden h-full w-full overflow-visible md:block"
                viewBox={`0 0 ${svgBox.width} ${svgBox.height}`}
                preserveAspectRatio="none"
              >
                {curves.map((seg) => (
                  <g key={seg.id}>
                    <path
                      d={seg.d}
                      fill="none"
                      stroke={seg.stroke}
                      strokeWidth={seg.strokeWidth}
                      strokeOpacity={seg.opacity}
                      strokeLinecap="round"
                    />
                    {seg.active && (
                      <path
                        d={seg.d}
                        fill="none"
                        stroke="var(--background)"
                        strokeWidth={Math.max(1.5, seg.strokeWidth * 0.65)}
                        strokeOpacity={0.9}
                        strokeLinecap="round"
                        className="routing-flow-line--active"
                      />
                    )}
                  </g>
                ))}
              </svg>

              {/* Left Column: Clients / Access Keys + Requested Model */}
              <div className="relative z-10 flex flex-col gap-2.5">
                <div className="text-[11px] font-medium tracking-wider text-muted">
                  入站客户端 / 请求模型
                </div>
                {visibleClients.length === 0 ? (
                  <div
                    ref={(el) => {
                      leftRefs.current[0] = el;
                    }}
                    className="flex flex-col gap-1.5 rounded-2xl border border-dashed border-border/90 bg-surface-secondary/40 px-4 py-4"
                  >
                    <div className="flex items-center gap-2">
                      <span className="inline-block size-2 rounded-full bg-success" />
                      <span className="text-sm font-medium text-foreground">
                        等待请求进入 · 就绪态
                      </span>
                    </div>
                    <p className="text-xs text-muted">
                      分组 {group.groupName} 已监听流量，有新请求进入时将实时展示来源客户端与模型
                    </p>
                  </div>
                ) : (
                  visibleClients.map((flow, idx) => {
                    const client = resolveClientPresentation(
                      flow.clientAgent,
                      flow.inboundProtocol,
                    );
                    const decision = formatFlowDecision(flow);
                    const maskedClientKey = masker.maskClientKey(flow.clientKeyName);
                    return (
                      <div
                        key={flow.requestId || `${flow.clientKeyId}-${idx}`}
                        ref={(el) => {
                          leftRefs.current[idx] = el;
                        }}
                        className={`flex flex-col gap-2 rounded-2xl border bg-surface px-3.5 py-3 shadow-2xs transition-colors ${
                          decision.isActive
                            ? "border-accent/55 bg-accent/5"
                            : "border-border/80"
                        }`}
                      >
                        <div className="flex items-center justify-between gap-2">
                          <div className="flex min-w-0 items-center gap-2">
                            <span
                              className={`flex size-7 shrink-0 items-center justify-center rounded-xl ${client.accentClass}`}
                            >
                              {client.icon}
                            </span>
                            <div className="min-w-0">
                              <div className="truncate text-xs font-semibold text-foreground">
                                {client.name}
                              </div>
                              {maskedClientKey && (
                                <div className="truncate text-[11px] text-muted">
                                  {maskedClientKey}
                                </div>
                              )}
                            </div>
                          </div>
                          <ProtocolChip protocol={flow.inboundProtocol} />
                        </div>

                        <div className="flex flex-wrap items-center justify-between gap-1.5 rounded-lg bg-surface-secondary/60 px-2.5 py-1.5 text-[11px]">
                          <span className="truncate font-mono text-foreground">
                            {group.groupName} / {flow.requestedModel}
                          </span>
                          {decision.isActive && (
                            <span className="inline-flex items-center gap-1 font-medium text-accent">
                              <span className="inline-block size-1.5 rounded-full bg-accent" />
                              实时
                            </span>
                          )}
                        </div>
                      </div>
                    );
                  })
                )}
              </div>

              {/* Center Column: Vernier Gateway Node */}
              <div className="relative z-10 flex flex-col items-stretch justify-center">
                <div
                  ref={centerRef}
                  className="flex flex-col items-center gap-2.5 rounded-2xl border-2 border-accent/45 bg-surface px-4 py-4 text-center shadow-sm"
                >
                  <VernierLogo className="size-11 drop-shadow-xs" />
                  <div className="space-y-0.5">
                    <div className="text-sm font-semibold tracking-tight text-foreground">
                      Vernier
                    </div>
                    <div
                      className="font-mono text-[11px] text-muted"
                      data-testid="topology-gateway-addr"
                    >
                      {displayAddr}
                    </div>
                  </div>
                  <StrategyChip strategy={group.routingStrategy} />
                  <div className="flex flex-wrap items-center justify-center gap-1.5 pt-0.5 text-[11px] tabular-nums">
                    <span className="rounded-md bg-default/70 px-2 py-0.5 text-foreground">
                      在途 {group.inflightCount}
                    </span>
                    <span
                      className={`rounded-md px-2 py-0.5 ${
                        group.queuedCount > 0
                          ? "bg-warning/20 font-medium text-warning"
                          : "bg-default/70 text-muted"
                      }`}
                    >
                      排队 {group.queuedCount}
                    </span>
                  </div>
                </div>
              </div>

              {/* Right Column: Target Upstream & Key Lanes */}
              <div className="relative z-10 flex flex-col gap-2.5">
                <div className="text-[11px] font-medium tracking-wider text-muted">
                  目标渠道与密钥泳道 ({lanes.length})
                </div>
                {lanes.length === 0 ? (
                  <div className="rounded-2xl border border-dashed border-border p-6 text-center text-xs text-muted">
                    当前分组暂无绑定的上游密钥泳道
                  </div>
                ) : (
                  lanes.map((lane, idx) => {
                    const decision = formatFlowDecision(lane.latestFlow);
                    const clickable = Boolean(lane.latestFlow?.requestId && onSelectRequest);
                    const healthDotClass = !lane.enabled
                      ? "bg-muted"
                      : lane.tier === "healthy"
                        ? "bg-success"
                        : lane.tier === "banned"
                          ? "bg-danger"
                          : "bg-warning";
                    const channelLabel = masker.maskChannel(lane.upstreamName);
                    const keyLabel = masker.maskKey(lane.keyName);
                    const sharePct = Math.round(
                      Math.min(1, Math.max(0, lane.trafficShare)) * 100,
                    );

                    return (
                      <button
                        key={lane.keyId}
                        ref={(el) => {
                          laneRefs.current[idx] = el;
                        }}
                        type="button"
                        disabled={!clickable}
                        data-testid={`topology-lane-${lane.keyId}`}
                        onClick={() => {
                          if (lane.latestFlow?.requestId && onSelectRequest) {
                            onSelectRequest(lane.latestFlow.requestId);
                          }
                        }}
                        className={`group flex w-full flex-col gap-2 rounded-2xl border px-3.5 py-3 text-left transition-all ${
                          decision.isActive
                            ? "border-accent/60 bg-accent/5 shadow-xs"
                            : "border-border/80 bg-surface"
                        } ${
                          clickable
                            ? "cursor-pointer hover:border-accent hover:shadow-sm"
                            : "cursor-default"
                        } ${!lane.enabled ? "opacity-60" : ""}`}
                      >
                        <div className="flex flex-wrap items-center justify-between gap-2">
                          <div className="flex min-w-0 items-center gap-2">
                            <span
                              aria-hidden="true"
                              className={`inline-block size-2.5 shrink-0 rounded-full ${healthDotClass}`}
                            />
                            <span className="truncate text-sm font-semibold text-foreground">
                              {channelLabel}
                            </span>
                            <span className="text-xs text-muted">·</span>
                            <span className="truncate text-xs font-medium text-foreground/85">
                              {keyLabel}
                            </span>
                          </div>

                          <Chip
                            size="sm"
                            variant="soft"
                            color={decision.color}
                            className="font-mono text-[11px] tabular-nums"
                          >
                            {decision.isActive && (
                              <span className="mr-1 inline-block size-1.5 rounded-full bg-current" />
                            )}
                            {decision.text}
                          </Chip>
                        </div>

                        <div className="flex flex-wrap items-center justify-between gap-2 text-[11px] text-muted tabular-nums">
                          <div className="flex flex-wrap items-center gap-1.5">
                            <ProtocolChip protocol={lane.protocol} />
                            {lane.latestFlow?.upstreamModel && (
                              <span className="rounded-md bg-default/75 px-1.5 py-0.5 font-mono text-[11px] text-foreground">
                                {lane.latestFlow.upstreamModel}
                              </span>
                            )}
                            <span className="font-mono">
                              ×{lane.costMultiplier.toFixed(2)}
                            </span>
                            <span>·</span>
                            <span className="font-mono">
                              并发 {lane.activeInflight}/{lane.effectiveLimit}
                            </span>
                            {sharePct > 0 && (
                              <>
                                <span>·</span>
                                <span className="font-mono">占比 {sharePct}%</span>
                              </>
                            )}
                          </div>

                          {clickable && (
                            <span className="font-medium text-accent opacity-80 transition-opacity group-hover:opacity-100">
                              查看轨迹 →
                            </span>
                          )}
                        </div>
                      </button>
                    );
                  })
                )}
              </div>
            </div>
          </div>

          {/* Card Footer Stats Bar */}
          <div className="flex flex-wrap items-center justify-between gap-2 border-t border-border/60 bg-surface-secondary/30 px-5 py-2.5 text-xs tabular-nums">
            <div className="flex flex-wrap items-center gap-4">
              <span className="flex items-center gap-1.5 text-foreground">
                <span className="size-2 rounded-full bg-success" />
                成功 <strong>{group.successCount}</strong>
              </span>
              <span className="flex items-center gap-1.5 text-foreground">
                <span className="size-2 rounded-full bg-accent" />
                进行中 <strong>{group.inflightCount}</strong>
              </span>
              <span className="flex items-center gap-1.5 text-foreground">
                <span className="size-2 rounded-full bg-danger" />
                异常/取消 <strong>{group.errorCount}</strong>
              </span>
            </div>
            <span className="text-[11px] text-muted">
              点击带流记录的泳道即可拉出 ScoreTrace 与 AttemptTrail 详情
            </span>
          </div>
        </>
      )}
    </Card>
  );
}

export interface RoutingFlowCanvasProps {
  gatewayAddr: string;
  groups: TopologyGroup[];
  masked: boolean;
  onSelectRequest?: (requestId: string) => void;
}

export function RoutingFlowCanvas({
  gatewayAddr,
  groups,
  masked,
  onSelectRequest,
}: RoutingFlowCanvasProps) {
  const masker = useMemo(() => createPrivacyMasker(masked), [masked]);

  if (groups.length === 0) {
    return (
      <Card className="flex flex-col items-center justify-center gap-2 border border-dashed border-border bg-surface p-12 text-center">
        <VernierLogo className="size-12 opacity-85" />
        <p className="text-base font-medium text-foreground">暂无可展示的路由分组拓扑</p>
        <p className="text-sm text-muted">
          请先在「上游渠道」与「路由分组」中完成供应商密钥绑定
        </p>
      </Card>
    );
  }

  return (
    <div className="flex flex-col gap-5" data-testid="routing-flow-canvas">
      {groups.map((group) => (
        <TopologyGroupCard
          key={group.groupId}
          group={group}
          gatewayAddr={gatewayAddr}
          masker={masker}
          onSelectRequest={onSelectRequest}
        />
      ))}
    </div>
  );
}
