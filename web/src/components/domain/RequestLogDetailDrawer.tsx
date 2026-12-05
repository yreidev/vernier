import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import {
  Alert,
  Button,
  Chip,
  Drawer,
  Skeleton,
  Surface,
  toast,
} from "@heroui/react";
import { Check, Copy } from "@gravity-ui/icons";
import {
  apiClient,
  unwrapData,
  type RequestLogDetailResponse,
} from "../../api/client";
import {
  CAPABILITY_META,
  computeLogCacheHitRate,
  formatBytes,
  formatCompactNumber,
  formatDateTime,
  formatErrorClassLabel,
  formatMs,
  formatOperationLabel,
  formatRatioPct,
  formatRejectStageLabel,
  formatUsd,
} from "../../lib/format";
import { ProtocolChip, StrategyChip } from "./HealthTierChip";
import { AttemptTrailTimeline } from "./AttemptTrailTimeline";
import { ScoreTraceTable } from "./ScoreTraceTable";

const SENSITIVE_HEADER_PATTERN =
  /^(authorization|x-api-key|api-key|cookie|set-cookie|proxy-authorization|x-goog-api-key)$/i;

function sanitizeHeaders(headers?: Record<string, string>): Record<string, string> | undefined {
  if (!headers) return undefined;
  const out: Record<string, string> = {};
  for (const [k, v] of Object.entries(headers)) {
    out[k] = SENSITIVE_HEADER_PATTERN.test(k.trim()) ? "***REDACTED***" : v;
  }
  return out;
}

function buildSanitizedDiagnosticBundle(detail: RequestLogDetailResponse): string {
  const payload = {
    tool: "Vernier Diagnostic Bundle",
    exportedAt: new Date().toISOString(),
    summary: {
      ...detail.summary,
      clientKeyId: detail.summary.clientKeyId
        ? `${detail.summary.clientKeyId.slice(0, 6)}***`
        : "",
      upstreamKeyId: detail.summary.upstreamKeyId
        ? `${detail.summary.upstreamKeyId.slice(0, 6)}***`
        : "",
    },
    requestShape: detail.requestShape ?? null,
    attemptTrail: detail.attemptTrail.map((att) => ({
      ...att,
      keyId: att.keyId ? `${att.keyId.slice(0, 6)}***` : "",
      forensics: att.forensics
        ? {
            ...att.forensics,
            requestHeaders: sanitizeHeaders(att.forensics.requestHeaders),
            responseHeaders: sanitizeHeaders(att.forensics.responseHeaders),
          }
        : undefined,
    })),
    scoreTrace: detail.scoreTrace.map((trace) => ({
      ...trace,
      keyId: trace.keyId ? `${trace.keyId.slice(0, 6)}***` : "",
    })),
  };
  return JSON.stringify(payload, null, 2);
}

export interface RequestLogDetailDrawerProps {
  logId: string | null;
  onClose: () => void;
}

export function RequestLogDetailDrawer({
  logId,
  onClose,
}: RequestLogDetailDrawerProps) {
  const [copiedBundle, setCopiedBundle] = useState(false);

  const detailQuery = useQuery({
    queryKey: ["log-detail", logId],
    queryFn: async () => {
      const res = await apiClient.GET("/logs/{logId}", {
        params: { path: { logId: logId! } },
      });
      return unwrapData(res);
    },
    enabled: logId !== null,
  });

  const detail = detailQuery.data;
  const activeAttempt = detail
    ? detail.attemptTrail.find((a) => a.won) ??
      detail.attemptTrail[detail.attemptTrail.length - 1]
    : undefined;
  const upstreamLabel =
    activeAttempt?.upstreamName ||
    (detail?.summary.upstreamId ? detail.summary.upstreamId.slice(0, 12) : "");
  const upstreamKeyLabel =
    activeAttempt?.keyName && activeAttempt.keyName !== upstreamLabel
      ? activeAttempt.keyName
      : "";

  const handleCopyDiagnosticBundle = async () => {
    if (!detail) return;
    try {
      const text = buildSanitizedDiagnosticBundle(detail);
      await navigator.clipboard.writeText(text);
      setCopiedBundle(true);
      toast.success("已复制脱敏诊断包到剪贴板");
      window.setTimeout(() => setCopiedBundle(false), 2000);
    } catch {
      toast.warning("剪贴板访问受限，请稍后重试");
    }
  };

  return (
    <Drawer.Backdrop
      isOpen={logId !== null}
      onOpenChange={(open) => {
        if (!open) onClose();
      }}
      variant="blur"
    >
      <Drawer.Content placement="right">
        <Drawer.Dialog
          aria-label="请求详情抽屉"
          className="drawer-dialog drawer-dialog--wide"
        >
          <Drawer.CloseTrigger />
          <Drawer.Header className="border-b border-border/60 pb-3">
            <div className="flex flex-wrap items-center justify-between gap-2 pr-8">
              <Drawer.Heading className="flex flex-wrap items-center gap-2">
                <span>请求详情</span>
                {logId && (
                  <code className="rounded bg-default/70 px-2 py-0.5 font-mono text-xs font-normal text-muted">
                    {logId}
                  </code>
                )}
              </Drawer.Heading>

              {detail && (
                <Button
                  size="sm"
                  variant={copiedBundle ? "primary" : "secondary"}
                  onPress={() => void handleCopyDiagnosticBundle()}
                >
                  {copiedBundle ? (
                    <>
                      <Check className="size-3.5" />
                      已复制诊断包
                    </>
                  ) : (
                    <>
                      <Copy className="size-3.5" />
                      一键复制脱敏诊断包
                    </>
                  )}
                </Button>
              )}
            </div>
          </Drawer.Header>

          <Drawer.Body className="flex flex-col gap-6 py-4">
            {detailQuery.isPending ? (
              <div className="flex flex-col gap-4">
                <Skeleton className="h-[110px] rounded-xl" />
                <Skeleton className="h-[180px] rounded-xl" />
                <Skeleton className="h-[240px] rounded-xl" />
              </div>
            ) : detailQuery.isError ? (
              <Alert status="danger">
                <Alert.Indicator />
                <Alert.Content>
                  <Alert.Title>加载请求详情失败</Alert.Title>
                  <Alert.Description>
                    {(detailQuery.error as Error).message}
                  </Alert.Description>
                </Alert.Content>
              </Alert>
            ) : detail ? (
              <>
                {/* Top Summary Surface */}
                <Surface
                  variant="secondary"
                  className="rounded-2xl border border-border/70 p-4"
                >
                  <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
                    <div className="flex flex-wrap items-center gap-2">
                      <ProtocolChip protocol={detail.summary.inboundProtocol} />
                      {detail.summary.upstreamProtocol && (
                        <>
                          <span className="text-xs text-muted">→</span>
                          <ProtocolChip protocol={detail.summary.upstreamProtocol} />
                        </>
                      )}
                      <Chip
                        size="sm"
                        variant="soft"
                        color={detail.summary.isPassthrough ? "success" : "accent"}
                      >
                        {detail.summary.isPassthrough ? "零拷贝直通" : "跨协议 IR 转换"}
                      </Chip>
                      {detail.summary.operation && (
                        <Chip size="sm" variant="soft" color="default">
                          {formatOperationLabel(detail.summary.operation)}
                        </Chip>
                      )}
                      {upstreamLabel && (
                        <Chip size="sm" variant="soft" color="default">
                          上游：{upstreamLabel}
                          {upstreamKeyLabel ? ` · ${upstreamKeyLabel}` : ""}
                        </Chip>
                      )}
                      {detail.summary.clientAgent && (
                        <Chip size="sm" variant="soft" color="default">
                          {detail.summary.clientAgent}
                        </Chip>
                      )}
                      <StrategyChip strategy={detail.summary.routingStrategy} />
                      <Chip
                        size="sm"
                        variant="soft"
                        color={
                          detail.summary.statusCode >= 200 &&
                          detail.summary.statusCode < 300 &&
                          !detail.summary.errorClass
                            ? "success"
                            : detail.summary.statusCode === 499 ||
                                detail.summary.errorClass === "client_canceled"
                              ? "warning"
                              : "danger"
                        }
                        className="font-mono"
                      >
                        HTTP {detail.summary.statusCode || "ERR"}
                      </Chip>
                      {detail.summary.rejectStage && (
                        <Chip
                          size="sm"
                          variant="primary"
                          color="warning"
                          data-testid="reject-stage-badge"
                        >
                          拦截阶段：{formatRejectStageLabel(detail.summary.rejectStage)}
                        </Chip>
                      )}
                    </div>
                    <span className="text-xs text-muted tabular-nums">
                      {formatDateTime(detail.summary.createdAt)}
                    </span>
                  </div>

                  <div className="grid grid-cols-2 gap-3 text-xs sm:grid-cols-4">
                    <div className="rounded-xl bg-surface p-3">
                      <div className="text-muted">模型映射</div>
                      <div className="mt-1 font-mono font-semibold text-foreground">
                        {detail.summary.requestedModel}
                      </div>
                      {detail.summary.upstreamModel &&
                        detail.summary.upstreamModel !==
                          detail.summary.requestedModel && (
                          <div className="font-mono text-[11px] text-muted">
                            → {detail.summary.upstreamModel}
                          </div>
                        )}
                    </div>

                    <div className="rounded-xl bg-surface p-3 tabular-nums">
                      <div className="text-muted">TTFT / 总耗时</div>
                      <div className="mt-1 font-mono text-sm font-semibold text-foreground">
                        {formatMs(detail.summary.ttftMs)}
                      </div>
                      <div className="font-mono text-[11px] text-muted">
                        总计 {formatMs(detail.summary.totalMs)}
                      </div>
                    </div>

                    <div className="rounded-xl bg-surface p-3 tabular-nums">
                      <div className="text-muted">Token 构成</div>
                      <div className="mt-1 font-mono font-semibold text-foreground">
                        入 {formatCompactNumber(detail.summary.inputTokens)} · 出{" "}
                        {formatCompactNumber(detail.summary.outputTokens)}
                      </div>
                      <div className="font-mono text-[11px] text-success">
                        缓存读 {formatCompactNumber(detail.summary.cacheReadTokens)}
                        {(() => {
                          const rate = computeLogCacheHitRate(detail.summary);
                          if (rate === null) return "";
                          return ` (${rate > 0 ? formatRatioPct(rate, 1) : "0%"})`;
                        })()}{" "}
                        · 写 {formatCompactNumber(detail.summary.cacheWriteTokens)}
                      </div>
                    </div>

                    <div className="rounded-xl bg-surface p-3 tabular-nums">
                      <div className="text-muted">参考估算成本</div>
                      <div className="mt-1 font-mono text-sm font-semibold text-foreground">
                        {formatUsd(detail.summary.estimatedCostUsd)}
                      </div>
                      <div className="text-[11px] text-muted">
                        尝试 {detail.summary.attempts} 次
                        {detail.summary.hedged
                          ? detail.summary.hedgeWon
                            ? " · Hedge 胜出"
                            : " · 触发 Hedge"
                          : ""}
                      </div>
                    </div>
                  </div>

                  {(detail.summary.errorClass || detail.summary.errorMessage) && (
                    <Alert
                      status={
                        detail.summary.statusCode === 499 ||
                        detail.summary.errorClass === "client_canceled"
                          ? "warning"
                          : "danger"
                      }
                      className="mt-3"
                    >
                      <Alert.Indicator />
                      <Alert.Content>
                        <Alert.Title>
                          错误分类：
                          {formatErrorClassLabel(detail.summary.errorClass) ||
                            detail.summary.errorClass ||
                            "未知异常"}
                        </Alert.Title>
                        <Alert.Description>
                          {detail.summary.errorMessage || "请求执行失败"}
                        </Alert.Description>
                      </Alert.Content>
                    </Alert>
                  )}
                </Surface>

                {/* Request Shape Skeleton */}
                {detail.requestShape && (
                  <Surface
                    variant="secondary"
                    className="rounded-2xl border border-border/70 p-4"
                    data-testid="request-shape-section"
                  >
                    <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
                      <div>
                        <h3 className="text-sm font-semibold text-foreground">
                          请求结构骨架
                        </h3>
                        <p className="text-xs text-muted">
                          记录脱敏后的载荷体积、消息数量、识别到的能力需求与顶层参数键
                        </p>
                      </div>
                      <Chip
                        size="sm"
                        variant="soft"
                        color={detail.requestShape.stream ? "accent" : "default"}
                      >
                        {detail.requestShape.stream ? "流式 SSE" : "非流式响应"}
                      </Chip>
                    </div>

                    <div className="grid grid-cols-1 gap-3 text-xs sm:grid-cols-3">
                      <div className="rounded-xl bg-surface p-3 tabular-nums">
                        <div className="text-muted">请求体积 / 消息数</div>
                        <div className="mt-1 font-mono font-semibold text-foreground">
                          {formatBytes(detail.requestShape.bodyBytes)} ·{" "}
                          {detail.requestShape.messageCount} 条消息
                        </div>
                      </div>

                      <div className="rounded-xl bg-surface p-3">
                        <div className="text-muted">检测到的能力需求</div>
                        <div className="mt-1.5 flex flex-wrap gap-1">
                          {(detail.requestShape.capabilities ?? []).length === 0 ? (
                            <span className="text-muted">标准纯文本请求</span>
                          ) : (
                            (detail.requestShape.capabilities ?? []).map((cap) => (
                              <Chip key={cap} size="sm" variant="soft" color="accent">
                                {CAPABILITY_META[cap]?.label ?? cap}
                              </Chip>
                            ))
                          )}
                        </div>
                      </div>

                      <div className="rounded-xl bg-surface p-3">
                        <div className="text-muted">顶层参数键</div>
                        <div className="mt-1.5 flex flex-wrap gap-1">
                          {(detail.requestShape.topLevelKeys ?? []).length === 0 ? (
                            <span className="text-muted">未记录</span>
                          ) : (
                            (detail.requestShape.topLevelKeys ?? []).map((k) => (
                              <code
                                key={k}
                                className="rounded bg-default/70 px-1.5 py-0.5 font-mono text-[11px] text-foreground"
                              >
                                {k}
                              </code>
                            ))
                          )}
                        </div>
                      </div>
                    </div>
                  </Surface>
                )}

                {/* Attempt Trail Timeline */}
                <section className="flex flex-col gap-3">
                  <div className="flex items-center justify-between">
                    <div>
                      <h3 className="text-sm font-semibold text-foreground">
                        转发尝试轨迹
                      </h3>
                      <p className="text-xs text-muted">
                        按时间顺序记录每次上游尝试、排队耗时、签名净化、命中错误规则与失败法医快照
                      </p>
                    </div>
                    <Chip size="sm" variant="soft" className="tabular-nums">
                      {detail.attemptTrail.length} 次尝试
                    </Chip>
                  </div>
                  <AttemptTrailTimeline attempts={detail.attemptTrail} />
                </section>

                {/* ScoreTrace Decision Breakdown Table */}
                <section className="flex flex-col gap-3">
                  <div className="flex items-center justify-between">
                    <div>
                      <h3 className="text-sm font-semibold text-foreground">
                        候选密钥评分明细
                      </h3>
                      <p className="text-xs text-muted">
                        记录本次请求选路瞬间各候选密钥的健康评分、并发负载、折算单价与选中概率
                      </p>
                    </div>
                    <Chip size="sm" variant="soft" className="tabular-nums">
                      {detail.scoreTrace.length} 个候选
                    </Chip>
                  </div>
                  <ScoreTraceTable
                    candidates={detail.scoreTrace}
                    emptyMessage="该请求未记录候选打分快照"
                  />
                </section>
              </>
            ) : null}
          </Drawer.Body>
          <Drawer.Footer>
            <Button slot="close" variant="secondary">
              关闭
            </Button>
          </Drawer.Footer>
        </Drawer.Dialog>
      </Drawer.Content>
    </Drawer.Backdrop>
  );
}
