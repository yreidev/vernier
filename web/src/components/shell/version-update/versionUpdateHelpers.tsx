import { useState } from "react";
import {
  Button,
  Chip,
  Disclosure,
  Spinner,
  Surface,
  toast,
} from "@heroui/react";
import {
  Check,
  CircleCheckFill,
  CircleExclamationFill,
  Copy,
  Terminal,
} from "@gravity-ui/icons";
import { useQuery } from "@tanstack/react-query";
import { apiClient, ApiRequestError, unwrapData } from "../../../api/client";
import { formatVersionTag, normalizeVersion } from "../../../lib/version-update";
import {
  isPrerelease,
  readStored,
  SEEN_VERSION_KEY,
  updateIsBusy,
  type ReleaseEntry,
  type RollbackTarget,
  type SystemVersionResponse,
  type UpdateStep,
} from "../../../lib/version-update";

export const SYSTEM_VERSION_QUERY_KEY = ["system-version"] as const;

export type VersionModalKind = "about" | "update" | null;

export function useSystemVersionQuery(pollingFast = false, enabled = true) {
  return useQuery<SystemVersionResponse>({
    queryKey: SYSTEM_VERSION_QUERY_KEY,
    enabled,
    queryFn: async () => {
      const since = readStored(SEEN_VERSION_KEY) ?? "none";
      const res = await apiClient.GET("/system/version", {
        params: { query: { since } },
      });
      return unwrapData(res);
    },
    refetchInterval: (query) =>
      pollingFast || updateIsBusy(query.state.data?.selfUpdate) ? 1500 : 60_000,
    staleTime: pollingFast ? 0 : 15_000,
    retry: pollingFast ? false : 1,
  });
}

export function getErrorMessage(error: unknown, fallback: string): string {
  if (error instanceof ApiRequestError) {
    return error.detail ? `${error.message}：${error.detail}` : error.message;
  }
  if (error instanceof Error && error.message) {
    return error.message;
  }
  return fallback;
}

export function formatRollbackTargetLabel(target: RollbackTarget): string {
  const ver = formatVersionTag(target.version);
  if (target.kind === "previous_stable") {
    return `上一稳定版 ${ver}（推荐）`;
  }
  if (target.kind === "base") {
    return `初始基础版 ${ver}`;
  }
  return `历史版本槽 ${ver}`;
}

export function pickDefaultRollbackTargetId(targets: RollbackTarget[]): string {
  const preferred = targets.find((t) => t.kind === "previous_stable");
  return preferred?.id ?? targets[0]?.id ?? "";
}

export function buildManualCommands(repoSlug?: string, targetVersion?: string): {
  dockerPull: string;
  dockerCompose: string;
  binaryInstall: string;
} {
  const slug = repoSlug?.trim() || "";
  const imageName = slug ? `ghcr.io/${slug.toLowerCase()}` : "vernier";
  const imageTag = normalizeVersion(targetVersion) || "latest";
  const releaseTag = targetVersion ? formatVersionTag(targetVersion) : "latest";
  const scriptRepo = slug || "<owner>/vernier";
  const repoFlag = slug ? ` --repo ${slug}` : "";

  return {
    dockerPull: `docker pull ${imageName}:${imageTag}`,
    dockerCompose: "docker compose pull && docker compose up -d",
    binaryInstall: `curl -fsSL https://raw.githubusercontent.com/${scriptRepo}/main/scripts/install-linux.sh | sudo bash -s -- --version ${releaseTag}${repoFlag}`,
  };
}

export async function copyTextWithToast(text: string, successMessage: string) {
  try {
    if (typeof navigator !== "undefined" && navigator.clipboard?.writeText) {
      await navigator.clipboard.writeText(text);
      toast.success(successMessage);
      return;
    }
    throw new Error("clipboard unavailable");
  } catch {
    toast.warning("当前浏览器环境无法自动复制，请手动选择复制");
  }
}

export function ReleaseEntriesList({
  entries,
  emptyHint,
}: {
  entries: ReleaseEntry[];
  emptyHint?: string;
}) {
  if (!entries.length) {
    return (
      <div className="rounded-xl border border-border/70 bg-surface-secondary/40 px-4 py-5 text-center text-xs text-muted">
        {emptyHint || "暂无详细更新日志条目"}
      </div>
    );
  }

  return (
    <div className="flex flex-col gap-3">
      {entries.map((entry) => {
        const prerelease = entry.prerelease || isPrerelease(entry.version);
        return (
          <Surface
            key={entry.version}
            variant="secondary"
            className="flex flex-col gap-2.5 rounded-xl border border-border/70 p-3.5"
          >
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex items-center gap-2">
                <span className="font-mono text-sm font-semibold text-foreground">
                  {formatVersionTag(entry.version)}
                </span>
                {prerelease && (
                  <Chip size="sm" variant="soft" color="warning">
                    预发布
                  </Chip>
                )}
              </div>
              {entry.date && (
                <span className="text-xs text-muted tabular-nums">{entry.date}</span>
              )}
            </div>

            {entry.summary && (
              <p className="text-xs leading-relaxed text-foreground/90">{entry.summary}</p>
            )}

            {entry.groups.length > 0 && (
              <div className="flex flex-col gap-2">
                {entry.groups.map((group) => (
                  <div
                    key={`${entry.version}-${group.title}`}
                    className="flex flex-col gap-1"
                  >
                    <span className="text-xs font-medium text-foreground/85">
                      {group.title}
                    </span>
                    <ul className="list-disc space-y-1 pl-4 text-xs leading-relaxed text-muted">
                      {group.items.map((item, idx) => (
                        <li key={idx}>{item}</li>
                      ))}
                    </ul>
                  </div>
                ))}
              </div>
            )}
          </Surface>
        );
      })}
    </div>
  );
}

export function StepChecklist({ steps }: { steps: UpdateStep[] }) {
  return (
    <ol className="flex flex-col gap-2.5">
      {steps.map((step) => (
        <li
          key={step.id}
          className="flex items-start gap-2.5 rounded-xl border border-border/60 bg-surface-secondary/40 px-3 py-2.5 text-xs"
        >
          <span className="mt-0.5 flex size-4 shrink-0 items-center justify-center">
            {step.state === "done" ? (
              <CircleCheckFill className="size-4 text-success" />
            ) : step.state === "error" ? (
              <CircleExclamationFill className="size-4 text-danger" />
            ) : step.state === "active" ? (
              <Spinner size="sm" color="accent" />
            ) : (
              <span className="size-2 rounded-full bg-border" />
            )}
          </span>
          <div className="flex min-w-0 flex-1 flex-col gap-0.5">
            <span
              className={`font-medium ${
                step.state === "error"
                  ? "text-danger"
                  : step.state === "pending"
                    ? "text-muted"
                    : "text-foreground"
              }`}
            >
              {step.label}
            </span>
            {step.detail && (
              <span className="break-words text-[11px] text-muted tabular-nums">
                {step.detail}
              </span>
            )}
          </div>
        </li>
      ))}
    </ol>
  );
}

export function CrashLogForensicsBlock({
  crashLogTail,
  defaultExpanded = true,
}: {
  crashLogTail: string;
  defaultExpanded?: boolean;
}) {
  const [expanded, setExpanded] = useState(defaultExpanded);
  const [copied, setCopied] = useState(false);

  const handleCopy = async () => {
    await copyTextWithToast(crashLogTail, "已复制崩溃日志尾部");
    setCopied(true);
    window.setTimeout(() => setCopied(false), 1800);
  };

  return (
    <Disclosure
      isExpanded={expanded}
      onExpandedChange={setExpanded}
      className="mt-2 rounded-xl border border-border/70 bg-surface px-3 py-2"
    >
      <Disclosure.Heading>
        <div className="flex items-center justify-between gap-2">
          <Disclosure.Trigger className="flex flex-1 items-center justify-between gap-2 text-left text-xs font-medium text-foreground">
            <span className="flex items-center gap-1.5">
              <Terminal className="size-3.5 text-warning" />
              <span>崩溃日志尾部取证</span>
            </span>
            <Disclosure.Indicator />
          </Disclosure.Trigger>
          <Button
            size="sm"
            variant="ghost"
            className="h-6 min-w-0 px-2 text-[11px]"
            onPress={() => void handleCopy()}
          >
            {copied ? <Check className="size-3" /> : <Copy className="size-3" />}
            {copied ? "已复制" : "复制日志"}
          </Button>
        </div>
      </Disclosure.Heading>
      <Disclosure.Content>
        <pre
          data-testid="crash-log-tail"
          className="mt-2 max-h-48 overflow-auto whitespace-pre-wrap break-all rounded-lg bg-surface-secondary/80 p-2.5 font-mono text-[11px] leading-relaxed text-foreground"
        >
          {crashLogTail}
        </pre>
      </Disclosure.Content>
    </Disclosure>
  );
}
