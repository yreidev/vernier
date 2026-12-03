import { useState } from "react";
import { Button, Chip, Disclosure, Surface, toast } from "@heroui/react";
import { Check, Copy } from "@gravity-ui/icons";
import type { AttemptForensics, AttemptRecord } from "../../api/client";
import { formatErrorClassLabel, formatMs } from "../../lib/format";

export interface AttemptTrailTimelineProps {
  attempts: AttemptRecord[];
}

function formatGateVerdict(verdict?: string): string {
  if (!verdict || verdict === "pass" || verdict === "valid") return "校验通过";
  if (verdict === "embedded_error") return "拦截流内错误";
  if (verdict === "empty_stream") return "拦截空响应流";
  if (verdict === "rate_limited") return "触发上游限流";
  if (verdict === "client_canceled") return "客户端主动取消";
  if (verdict === "stream_aborted") return "流式中断";
  return verdict;
}

function formatRawBody(raw: string): string {
  const trimmed = raw.trim();
  if (!trimmed) return "";
  if (trimmed.startsWith("{") || trimmed.startsWith("[")) {
    try {
      return JSON.stringify(JSON.parse(trimmed), null, 2);
    } catch {
      return trimmed;
    }
  }
  return trimmed;
}

function hasForensicsContent(forensics?: AttemptForensics): boolean {
  if (!forensics) return false;
  return Boolean(
    forensics.targetUrl ||
      forensics.rawErrorBody ||
      (forensics.responseHeaders && Object.keys(forensics.responseHeaders).length > 0) ||
      (forensics.requestHeaders && Object.keys(forensics.requestHeaders).length > 0),
  );
}

function ForensicsSnapshotPanel({ forensics }: { forensics: AttemptForensics }) {
  const [expanded, setExpanded] = useState(false);
  const [copiedBody, setCopiedBody] = useState(false);

  const reqHeaders = Object.entries(forensics.requestHeaders ?? {});
  const respHeaders = Object.entries(forensics.responseHeaders ?? {});
  const formattedBody = forensics.rawErrorBody
    ? formatRawBody(forensics.rawErrorBody)
    : "";

  const handleCopyBody = async () => {
    if (!formattedBody) return;
    try {
      await navigator.clipboard.writeText(formattedBody);
      setCopiedBody(true);
      toast.success("已复制原始错误响应");
      window.setTimeout(() => setCopiedBody(false), 1800);
    } catch {
      toast.warning("请手动复制错误响应内容");
    }
  };

  return (
    <Disclosure
      isExpanded={expanded}
      onExpandedChange={setExpanded}
      className="mt-2.5 rounded-xl border border-border/70 bg-surface px-3 py-2"
    >
      <Disclosure.Heading>
        <Disclosure.Trigger className="flex w-full items-center justify-between gap-2 text-left text-xs font-medium text-foreground">
          <span className="flex items-center gap-2">
            <span>失败现场法医快照</span>
            {forensics.targetUrl && (
              <span className="hidden max-w-[320px] truncate font-mono text-[11px] font-normal text-muted sm:inline">
                {forensics.targetUrl}
              </span>
            )}
          </span>
          <Disclosure.Indicator />
        </Disclosure.Trigger>
      </Disclosure.Heading>
      <Disclosure.Content>
        <div className="mt-2.5 flex flex-col gap-3 border-t border-border/60 pt-2.5 text-xs">
          {forensics.targetUrl && (
            <div className="flex flex-col gap-1">
              <span className="text-[11px] font-medium text-muted">脱敏目标 URL</span>
              <code className="block break-all rounded-lg bg-surface-secondary/70 px-2.5 py-1.5 font-mono text-[11px] text-foreground">
                {forensics.targetUrl}
              </code>
            </div>
          )}

          {respHeaders.length > 0 && (
            <div className="flex flex-col gap-1">
              <span className="text-[11px] font-medium text-muted">
                追踪响应头 ({respHeaders.length})
              </span>
              <div className="grid grid-cols-1 gap-1 rounded-lg bg-surface-secondary/60 p-2 font-mono text-[11px] sm:grid-cols-2">
                {respHeaders.map(([k, v]) => (
                  <div key={k} className="truncate">
                    <span className="text-muted">{k}: </span>
                    <span className="text-foreground">{v}</span>
                  </div>
                ))}
              </div>
            </div>
          )}

          {reqHeaders.length > 0 && (
            <div className="flex flex-col gap-1">
              <span className="text-[11px] font-medium text-muted">
                脱敏请求头 ({reqHeaders.length})
              </span>
              <div className="grid grid-cols-1 gap-1 rounded-lg bg-surface-secondary/60 p-2 font-mono text-[11px] sm:grid-cols-2">
                {reqHeaders.map(([k, v]) => (
                  <div key={k} className="truncate">
                    <span className="text-muted">{k}: </span>
                    <span className="text-foreground">{v}</span>
                  </div>
                ))}
              </div>
            </div>
          )}

          {formattedBody && (
            <div className="flex flex-col gap-1">
              <div className="flex items-center justify-between gap-2">
                <span className="text-[11px] font-medium text-muted">
                  原始错误响应内容
                </span>
                <Button
                  size="sm"
                  variant="ghost"
                  className="h-6 px-2 text-[11px]"
                  onPress={() => void handleCopyBody()}
                >
                  {copiedBody ? (
                    <>
                      <Check className="size-3" />
                      已复制
                    </>
                  ) : (
                    <>
                      <Copy className="size-3" />
                      复制
                    </>
                  )}
                </Button>
              </div>
              <pre className="max-h-56 overflow-auto rounded-lg border border-danger/20 bg-surface-secondary/80 p-2.5 font-mono text-[11px] leading-relaxed whitespace-pre-wrap break-all text-foreground">
                {formattedBody}
              </pre>
            </div>
          )}
        </div>
      </Disclosure.Content>
    </Disclosure>
  );
}

export function AttemptTrailTimeline({ attempts }: AttemptTrailTimelineProps) {
  if (attempts.length === 0) {
    return (
      <div className="rounded-xl border border-dashed border-border p-6 text-center text-sm text-muted">
        暂无上游尝试记录
      </div>
    );
  }

  return (
    <div className="attempt-timeline" data-testid="attempt-trail-timeline">
      {attempts.map((item) => {
        const isSuccess =
          item.statusCode >= 200 && item.statusCode < 300 && !item.errorClass;
        const isCanceled = item.statusCode === 499 || item.errorClass === "client_canceled";
        const nodeColorClass = item.won
          ? "bg-success"
          : isSuccess
            ? "bg-accent"
            : isCanceled
              ? "bg-warning"
              : "bg-danger";

        return (
          <Surface
            key={`${item.attempt}-${item.keyId}`}
            variant="secondary"
            className="relative rounded-xl border border-border/70 p-3.5"
          >
            <span
              aria-hidden="true"
              className={`attempt-timeline__node ${nodeColorClass}`}
            />

            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex flex-wrap items-center gap-2">
                <Chip size="sm" variant="soft" color="default">
                  第 {item.attempt} 次尝试
                </Chip>
                <span className="text-sm font-semibold text-foreground">
                  {item.keyName}
                </span>
                <span className="text-xs text-muted">· {item.upstreamName}</span>
                <span className="rounded bg-default/70 px-1.5 py-0.5 font-mono text-[11px] text-foreground">
                  {item.upstreamModel}
                </span>
              </div>

              <div className="flex flex-wrap items-center gap-1.5">
                {item.queuedMs != null && item.queuedMs > 0 && (
                  <Chip
                    size="sm"
                    variant="soft"
                    color="warning"
                    className="font-mono tabular-nums"
                  >
                    排队 {formatMs(item.queuedMs)}
                  </Chip>
                )}
                {item.sanitizedSignature && (
                  <Chip size="sm" variant="soft" color="accent">
                    已净化异主签名
                  </Chip>
                )}
                {item.hedgedBranch && (
                  <Chip size="sm" variant="soft" color="warning">
                    并发对冲分支
                  </Chip>
                )}
                {item.won && (
                  <Chip size="sm" variant="soft" color="success">
                    最终采用
                  </Chip>
                )}
                <Chip
                  size="sm"
                  variant="soft"
                  color={isSuccess ? "success" : isCanceled ? "warning" : "danger"}
                  className="font-mono"
                >
                  HTTP {item.statusCode || "ERR"}
                </Chip>
              </div>
            </div>

            <div className="mt-2.5 flex flex-wrap items-center gap-x-5 gap-y-1 text-xs text-muted tabular-nums">
              <span>
                首字耗时:{" "}
                <strong className="font-mono text-foreground">
                  {formatMs(item.ttftMs)}
                </strong>
              </span>
              <span>
                总耗时:{" "}
                <strong className="font-mono text-foreground">
                  {formatMs(item.latencyMs)}
                </strong>
              </span>
              <span>
                响应校验:{" "}
                <strong className="text-foreground">
                  {formatGateVerdict(item.gateVerdict)}
                </strong>
              </span>
              {item.fallbackReason && (
                <span>
                  回退原因:{" "}
                  <strong className="text-warning">{item.fallbackReason}</strong>
                </span>
              )}
              {item.matchedErrorRule && (
                <span>
                  命中错误规则:{" "}
                  <strong className="text-danger">{item.matchedErrorRule}</strong>
                </span>
              )}
            </div>

            {(item.errorClass || item.errorMessage) && (
              <div className="mt-2.5 rounded-lg border border-danger/25 bg-danger/5 px-3 py-2 text-xs text-danger">
                {item.errorClass && (
                  <span className="mr-2 font-mono font-semibold">
                    [{item.errorClass}]
                    {formatErrorClassLabel(item.errorClass) !== item.errorClass
                      ? ` ${formatErrorClassLabel(item.errorClass)}`
                      : ""}
                  </span>
                )}
                <span>{item.errorMessage || "上游返回异常"}</span>
              </div>
            )}

            {hasForensicsContent(item.forensics) && (
              <ForensicsSnapshotPanel forensics={item.forensics!} />
            )}
          </Surface>
        );
      })}
    </div>
  );
}
