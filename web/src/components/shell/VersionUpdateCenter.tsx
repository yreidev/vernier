import { useEffect, useMemo, useRef, useState } from "react";
import {
  Alert,
  AlertDialog,
  Button,
  Chip,
  Disclosure,
  Label,
  ListBox,
  Modal,
  ProgressBar,
  Select,
  Separator,
  Spinner,
  Surface,
  Switch,
  Tooltip,
  toast,
} from "@heroui/react";
import {
  ArrowRotateLeft,
  ArrowUpFromLine,
  ArrowUpRightFromSquare,
  ArrowsRotateRight,
  Check,
  CircleCheckFill,
  CircleExclamationFill,
  Copy,
  Database,
  Rocket,
  ShieldCheck,
  ShieldExclamation,
  Sparkles,
  Tag,
  Terminal,
} from "@gravity-ui/icons";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { apiClient, ApiRequestError, unwrapData } from "../../api/client";
import { formatDateTime } from "../../lib/format";
import {
  computeUpdateSteps,
  DISMISSED_UPDATE_KEY,
  evaluateRestartOutcome,
  formatBytes,
  formatVersionTag,
  isPrerelease,
  normalizeVersion,
  pickAutoModal,
  readStored,
  SEEN_VERSION_KEY,
  shouldRecordInitialSeen,
  updateIsBusy,
  writeStored,
  type PendingRestart,
  type ReleaseEntry,
  type RollbackTarget,
  type RolledBackNotice,
  type SystemVersionResponse,
  type UpdateChannel,
  type UpdatePreferencesRequest,
  type UpdateStep,
} from "../../lib/version-update";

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

function getErrorMessage(error: unknown, fallback: string): string {
  if (error instanceof ApiRequestError) {
    return error.detail ? `${error.message}：${error.detail}` : error.message;
  }
  if (error instanceof Error && error.message) {
    return error.message;
  }
  return fallback;
}

function formatRollbackTargetLabel(target: RollbackTarget): string {
  const ver = formatVersionTag(target.version);
  if (target.kind === "previous_stable") {
    return `上一稳定版 ${ver}（推荐）`;
  }
  if (target.kind === "base") {
    return `初始基础版 ${ver}`;
  }
  return `历史版本槽 ${ver}`;
}

function pickDefaultRollbackTargetId(targets: RollbackTarget[]): string {
  const preferred = targets.find((t) => t.kind === "previous_stable");
  return preferred?.id ?? targets[0]?.id ?? "";
}

function buildManualCommands(repoSlug?: string, targetVersion?: string): {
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

async function copyTextWithToast(text: string, successMessage: string) {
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

function ReleaseEntriesList({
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
                  <div key={`${entry.version}-${group.title}`} className="flex flex-col gap-1">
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

function StepChecklist({ steps }: { steps: UpdateStep[] }) {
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

function CrashLogForensicsBlock({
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

export interface SidebarVersionButtonProps {
  collapsed?: boolean;
  fallbackVersion?: string;
  data?: SystemVersionResponse;
  onOpenAbout?: () => void;
  onOpenUpdate?: () => void;
  onPress?: () => void;
}

export function SidebarVersionButton({
  collapsed = false,
  fallbackVersion,
  data: dataProp,
  onOpenAbout,
  onOpenUpdate,
  onPress,
}: SidebarVersionButtonProps) {
  const versionQuery = useSystemVersionQuery(false, !dataProp);
  const data = dataProp ?? versionQuery.data;

  const versionLabel = formatVersionTag(data?.version || fallbackVersion || "dev");
  const rolledBack = data?.selfUpdate?.rolledBack;
  const updateAvailable = Boolean(data?.updateAvailable && data?.latestVersion);
  const overrideActive = Boolean(data?.selfUpdate?.overrideActive);

  const handleClick = () => {
    if (rolledBack) {
      (onOpenAbout ?? onPress)?.();
      return;
    }
    if (updateAvailable && onOpenUpdate) {
      onOpenUpdate();
      return;
    }
    (onOpenAbout ?? onPress)?.();
  };

  if (collapsed) {
    const tooltipText = rolledBack
      ? `网关版本 ${versionLabel} · 已自动回退`
      : updateAvailable && data?.latestVersion
        ? `网关版本 ${versionLabel} · 新版本 ${formatVersionTag(data.latestVersion)}`
        : `网关版本 ${versionLabel}`;

    return (
      <Tooltip delay={250}>
        <Button
          size="sm"
          variant="ghost"
          isIconOnly
          fullWidth
          aria-label={tooltipText}
          onPress={handleClick}
          className="relative justify-center text-muted hover:text-foreground"
        >
          {rolledBack ? (
            <ShieldExclamation className="size-4 text-warning" />
          ) : (
            <Tag className="size-4" />
          )}
          {(rolledBack || updateAvailable) && (
            <span className="pointer-events-none absolute top-1.5 right-2.5 flex size-2">
              <span
                className={`absolute inline-flex size-full animate-ping rounded-full opacity-75 ${
                  rolledBack ? "bg-warning" : "bg-accent"
                }`}
              />
              <span
                className={`relative inline-flex size-2 rounded-full ${
                  rolledBack ? "bg-warning" : "bg-accent"
                }`}
              />
            </span>
          )}
        </Button>
        <Tooltip.Content placement="right" showArrow>
          <Tooltip.Arrow />
          {tooltipText}
        </Tooltip.Content>
      </Tooltip>
    );
  }

  return (
    <button
      type="button"
      onClick={handleClick}
      aria-label={`网关版本 ${versionLabel}`}
      className="flex w-full flex-col gap-1.5 rounded-xl border border-transparent bg-default/50 px-3 py-2 text-left text-xs transition-colors hover:border-border/70 hover:bg-default/80 focus-visible:ring-2 focus-visible:ring-accent focus-visible:outline-none"
    >
      <div className="flex w-full items-center justify-between gap-2">
        <span className="text-muted">网关版本</span>
        <span className="font-mono font-medium text-foreground">{versionLabel}</span>
      </div>

      {rolledBack ? (
        <div className="flex items-center justify-between gap-1">
          <Chip size="sm" variant="soft" color="warning">
            已自动回退
          </Chip>
          <span className="truncate text-[11px] text-warning">查看取证</span>
        </div>
      ) : updateAvailable && data?.latestVersion ? (
        <div className="flex items-center justify-between gap-1">
          <Chip size="sm" variant="soft" color="accent">
            新版本 {formatVersionTag(data.latestVersion)}
          </Chip>
          <span className="truncate text-[11px] text-accent">点击查看</span>
        </div>
      ) : overrideActive ? (
        <div className="flex items-center justify-between gap-1">
          <Chip size="sm" variant="soft" color="default">
            在线升级
          </Chip>
        </div>
      ) : null}
    </button>
  );
}

export interface AutoRollbackBannerProps {
  onOpenForensics: () => void;
  data?: SystemVersionResponse;
}

export function AutoRollbackBanner({
  onOpenForensics,
  data: dataProp,
}: AutoRollbackBannerProps) {
  const queryClient = useQueryClient();
  const versionQuery = useSystemVersionQuery(false, !dataProp);
  const data = dataProp ?? versionQuery.data;
  const [locallyDismissedAt, setLocallyDismissedAt] = useState<string | null>(null);

  const rolledBack = data?.selfUpdate?.rolledBack;

  const dismissMutation = useMutation({
    mutationFn: async () => {
      const res = await apiClient.POST("/system/update/rollback", {
        body: { dismissNoticeOnly: true },
      });
      return unwrapData(res);
    },
    onSuccess: () => {
      if (rolledBack?.occurredAt) {
        setLocallyDismissedAt(rolledBack.occurredAt);
      }
      queryClient.setQueryData<SystemVersionResponse>(SYSTEM_VERSION_QUERY_KEY, (prev) =>
        prev
          ? {
              ...prev,
              selfUpdate: {
                ...prev.selfUpdate,
                rolledBack: undefined,
              },
            }
          : prev,
      );
      void queryClient.invalidateQueries({ queryKey: SYSTEM_VERSION_QUERY_KEY });
      toast.success("已关闭自动回退提示");
    },
    onError: (err) => {
      toast.danger(getErrorMessage(err, "关闭提示失败"));
    },
  });

  if (!rolledBack || locallyDismissedAt === rolledBack.occurredAt) {
    return null;
  }

  return (
    <Alert status="warning" className="mb-4" data-testid="auto-rollback-banner">
      <Alert.Indicator />
      <Alert.Content>
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div className="flex min-w-0 flex-1 flex-col gap-1">
            <Alert.Title>
              {formatVersionTag(rolledBack.failedVersion)} 启动异常，已自动回退至{" "}
              {formatVersionTag(rolledBack.restoredVersion)}
            </Alert.Title>
            <Alert.Description>
              {rolledBack.reason}
              {rolledBack.databaseRestored ? "（已同步恢复升级前 SQLite 数据快照）" : ""}
            </Alert.Description>
          </div>
          <div className="flex shrink-0 items-center gap-2">
            <Button size="sm" variant="secondary" onPress={onOpenForensics}>
              查看崩溃取证
            </Button>
            <Button
              size="sm"
              variant="ghost"
              isPending={dismissMutation.isPending}
              onPress={() => dismissMutation.mutate()}
            >
              关闭提示
            </Button>
          </div>
        </div>
      </Alert.Content>
    </Alert>
  );
}

export interface VersionUpdateCenterProps {
  manualModal: VersionModalKind;
  onManualModalChange: (modal: VersionModalKind) => void;
}

export function VersionUpdateCenter({
  manualModal,
  onManualModalChange,
}: VersionUpdateCenterProps) {
  const queryClient = useQueryClient();

  const [seenVersion, setSeenVersion] = useState<string | null>(() =>
    readStored(SEEN_VERSION_KEY),
  );
  const [dismissedUpdate, setDismissedUpdate] = useState<string | null>(() =>
    readStored(DISMISSED_UPDATE_KEY),
  );
  const [sessionAutoDismissed, setSessionAutoDismissed] = useState(false);

  const [pendingRestart, setPendingRestart] = useState<PendingRestart | null>(null);
  const [progressOpen, setProgressOpen] = useState(false);
  const [elapsedSec, setElapsedSec] = useState(0);
  const reloadedRef = useRef(false);

  const [confirmUpdateOpen, setConfirmUpdateOpen] = useState(false);
  const [confirmRollbackOpen, setConfirmRollbackOpen] = useState(false);
  const [selectedRollbackTargetId, setSelectedRollbackTargetId] = useState<string>("");
  const [restoreDatabase, setRestoreDatabase] = useState(false);
  const [manualCommandsExpanded, setManualCommandsExpanded] = useState(false);

  const versionQuery = useSystemVersionQuery(progressOpen);
  const data = versionQuery.data;

  // Silently record initial seen version when appropriate.
  useEffect(() => {
    if (!data) return;
    if (shouldRecordInitialSeen(data, seenVersion)) {
      writeStored(SEEN_VERSION_KEY, data.version);
      setSeenVersion(data.version);
    }
  }, [data, seenVersion]);

  // Resume progress modal if backend is already executing an update when loaded.
  useEffect(() => {
    if (!data) return;
    if (updateIsBusy(data.selfUpdate) && !pendingRestart) {
      setPendingRestart({
        kind: "update",
        target: data.selfUpdate.targetVersion || data.latestVersion || "",
        startedAt: Date.now(),
      });
      setProgressOpen(true);
    }
  }, [data, pendingRestart]);

  // Keep default rollback target synchronized with server response.
  const rollbackTargets = data?.selfUpdate.rollbackTargets ?? [];
  const effectiveRollbackTargetId = useMemo(() => {
    if (
      selectedRollbackTargetId &&
      rollbackTargets.some((t) => t.id === selectedRollbackTargetId)
    ) {
      return selectedRollbackTargetId;
    }
    return pickDefaultRollbackTargetId(rollbackTargets);
  }, [rollbackTargets, selectedRollbackTargetId]);

  const selectedRollbackTarget = useMemo(
    () => rollbackTargets.find((t) => t.id === effectiveRollbackTargetId),
    [rollbackTargets, effectiveRollbackTargetId],
  );

  // Evaluate progress modal outcome.
  const restartOutcome = useMemo(() => {
    if (!pendingRestart) return "waiting" as const;
    return evaluateRestartOutcome(pendingRestart, data);
  }, [pendingRestart, data]);

  // Track elapsed seconds while waiting for update/rollback.
  useEffect(() => {
    if (!progressOpen || restartOutcome !== "waiting") return;
    const startedAt = pendingRestart?.startedAt ?? Date.now();
    const updateTimer = () => {
      setElapsedSec(Math.max(0, Math.floor((Date.now() - startedAt) / 1000)));
    };
    updateTimer();
    const timer = window.setInterval(updateTimer, 1000);
    return () => window.clearInterval(timer);
  }, [progressOpen, restartOutcome, pendingRestart?.startedAt]);

  // Auto-reload once upgrade/rollback completes.
  useEffect(() => {
    if (!progressOpen || restartOutcome !== "done" || reloadedRef.current) return;
    reloadedRef.current = true;
    const label = formatVersionTag(data?.version || pendingRestart?.target);
    toast.success(`网关已切换至 ${label}，正在刷新控制台…`);
    const timer = window.setTimeout(() => {
      try {
        window.location.reload();
      } catch {
        // Ignore non-configurable location.reload in test environments.
      }
    }, 900);
    return () => window.clearTimeout(timer);
  }, [progressOpen, restartOutcome, data?.version, pendingRestart?.target]);

  // Mutations
  const checkMutation = useMutation({
    mutationFn: async () => {
      const res = await apiClient.POST("/system/version/check");
      return unwrapData(res);
    },
    onSuccess: (updated) => {
      queryClient.setQueryData(SYSTEM_VERSION_QUERY_KEY, updated);
      if (updated.checkError) {
        toast.warning(`检查版本出错：${updated.checkError}`);
      } else if (updated.updateAvailable && updated.latestVersion) {
        toast.success(`发现新版本 ${formatVersionTag(updated.latestVersion)}`);
      } else {
        toast.success(`当前已是最新版本 ${formatVersionTag(updated.version)}`);
      }
    },
    onError: (err) => {
      toast.danger(getErrorMessage(err, "检查更新失败"));
    },
  });

  const preferencesMutation = useMutation({
    mutationFn: async (body: UpdatePreferencesRequest) => {
      const res = await apiClient.PUT("/system/version/preferences", { body });
      return unwrapData(res);
    },
    onSuccess: (updated, vars) => {
      queryClient.setQueryData(SYSTEM_VERSION_QUERY_KEY, updated);
      if (vars.updateChannel) {
        toast.success(
          vars.updateChannel === "prerelease"
            ? "已切换至测试/预发布版通道"
            : "已切换至稳定版通道",
        );
      } else if (typeof vars.updateCheckEnabled === "boolean") {
        toast.success(
          vars.updateCheckEnabled ? "已开启自动检查更新" : "已关闭自动检查更新",
        );
      }
    },
    onError: (err) => {
      toast.danger(getErrorMessage(err, "保存更新偏好失败"));
    },
  });

  const dismissRollbackNoticeMutation = useMutation({
    mutationFn: async () => {
      const res = await apiClient.POST("/system/update/rollback", {
        body: { dismissNoticeOnly: true },
      });
      return unwrapData(res);
    },
    onSuccess: () => {
      queryClient.setQueryData<SystemVersionResponse>(SYSTEM_VERSION_QUERY_KEY, (prev) =>
        prev
          ? {
              ...prev,
              selfUpdate: {
                ...prev.selfUpdate,
                rolledBack: undefined,
              },
            }
          : prev,
      );
      void queryClient.invalidateQueries({ queryKey: SYSTEM_VERSION_QUERY_KEY });
      toast.success("已清理自动回退失败记录");
    },
    onError: (err) => {
      toast.danger(getErrorMessage(err, "清理失败记录出错"));
    },
  });

  const startUpdateMutation = useMutation({
    mutationFn: async (version: string) => {
      const res = await apiClient.POST("/system/update", {
        body: { version },
      });
      return unwrapData(res);
    },
    onSuccess: (result, version) => {
      const target = result.targetVersion || version;
      reloadedRef.current = false;
      setConfirmUpdateOpen(false);
      onManualModalChange(null);
      setElapsedSec(0);
      setPendingRestart({
        kind: "update",
        target,
        startedAt: Date.now(),
      });
      // Optimistically transition phase to downloading so stale idle/rolledBack data
      // does not prematurely settle evaluateRestartOutcome before the first poll returns.
      queryClient.setQueryData<SystemVersionResponse>(SYSTEM_VERSION_QUERY_KEY, (prev) =>
        prev
          ? {
              ...prev,
              selfUpdate: {
                ...prev.selfUpdate,
                phase: "downloading",
                targetVersion: target,
                doneBytes: 0,
                totalBytes: 0,
                error: undefined,
              },
            }
          : prev,
      );
      setProgressOpen(true);
    },
    onError: (err) => {
      toast.danger(getErrorMessage(err, "启动在线更新失败"));
    },
  });

  const rollbackMutation = useMutation({
    mutationFn: async (params: {
      targetId: string;
      targetVersion: string;
      restoreDatabase: boolean;
    }) => {
      const res = await apiClient.POST("/system/update/rollback", {
        body: {
          target: params.targetId,
          restoreDatabase: params.restoreDatabase,
        },
      });
      return unwrapData(res);
    },
    onSuccess: (result, vars) => {
      const target = result.targetVersion || vars.targetVersion;
      reloadedRef.current = false;
      setConfirmRollbackOpen(false);
      onManualModalChange(null);
      setElapsedSec(0);
      setPendingRestart({
        kind: "rollback",
        target,
        startedAt: Date.now(),
      });
      queryClient.setQueryData<SystemVersionResponse>(SYSTEM_VERSION_QUERY_KEY, (prev) =>
        prev
          ? {
              ...prev,
              selfUpdate: {
                ...prev.selfUpdate,
                phase: "restarting",
                targetVersion: target,
                error: undefined,
              },
            }
          : prev,
      );
      setProgressOpen(true);
    },
    onError: (err) => {
      toast.danger(getErrorMessage(err, "发起版本回退失败"));
    },
  });

  const autoModal = useMemo(() => {
    if (sessionAutoDismissed) return null;
    return pickAutoModal(data, seenVersion, dismissedUpdate);
  }, [data, seenVersion, dismissedUpdate, sessionAutoDismissed]);

  const activeModal: "progress" | "about" | "update" | "whatsnew" | null = progressOpen
    ? "progress"
    : manualModal ?? autoModal;

  const targetLatestVersion = data?.latestVersion || data?.updates[0]?.version || "";
  const manualCommands = useMemo(
    () => buildManualCommands(data?.repoSlug, targetLatestVersion),
    [data?.repoSlug, targetLatestVersion],
  );

  const handleAcknowledgeWhatsNew = () => {
    if (data?.version) {
      writeStored(SEEN_VERSION_KEY, data.version);
      setSeenVersion(data.version);
    }
  };

  const handleCloseUpdateModal = () => {
    if (manualModal === "update") {
      onManualModalChange(null);
    } else {
      setSessionAutoDismissed(true);
    }
  };

  const handleDismissLatestForever = () => {
    if (targetLatestVersion) {
      writeStored(DISMISSED_UPDATE_KEY, targetLatestVersion);
      setDismissedUpdate(targetLatestVersion);
    }
    handleCloseUpdateModal();
    toast("已忽略此版本自动提醒，可随时在侧边栏查看");
  };

  const canCloseProgress =
    restartOutcome === "done" ||
    restartOutcome === "failed" ||
    restartOutcome === "rolled_back";

  const handleCloseProgress = () => {
    setProgressOpen(false);
    setPendingRestart(null);
    void queryClient.invalidateQueries({ queryKey: SYSTEM_VERSION_QUERY_KEY });
  };

  const progressKind = pendingRestart?.kind ?? "update";
  const progressData = useMemo(() => {
    const base = computeUpdateSteps(progressKind, data?.selfUpdate);
    if (restartOutcome === "done") {
      return {
        steps: base.steps.map((s) => ({ ...s, state: "done" as const })),
        percent: 100,
      };
    }
    if (restartOutcome === "rolled_back") {
      return {
        steps: base.steps.map((s, idx) =>
          idx === base.steps.length - 1
            ? {
                ...s,
                state: "error" as const,
                detail: data?.selfUpdate.rolledBack?.reason || "新版本启动异常，已自动回退",
              }
            : { ...s, state: "done" as const },
        ),
        percent: null,
      };
    }
    return base;
  }, [progressKind, data?.selfUpdate, restartOutcome]);

  const rolledBack: RolledBackNotice | undefined = data?.selfUpdate.rolledBack;

  return (
    <>
      {/* 1. Offline WhatsNew Modal */}
      <Modal.Backdrop
        isOpen={activeModal === "whatsnew" && Boolean(data)}
        onOpenChange={(open) => {
          if (!open) handleAcknowledgeWhatsNew();
        }}
        variant="blur"
        isDismissable
      >
        <Modal.Container placement="center" size="lg" scroll="inside">
          <Modal.Dialog aria-label="已更新到新版本">
            <Modal.CloseTrigger />
            <Modal.Header>
              <div className="flex items-center gap-2.5">
                <div className="flex size-9 shrink-0 items-center justify-center rounded-xl bg-accent/15 text-accent">
                  <Sparkles className="size-5" />
                </div>
                <div className="flex flex-wrap items-center gap-2">
                  <Modal.Heading>
                    已更新到 {formatVersionTag(data?.version)}
                  </Modal.Heading>
                  {isPrerelease(data?.version) && (
                    <Chip size="sm" variant="soft" color="warning">
                      预发布
                    </Chip>
                  )}
                </div>
              </div>
            </Modal.Header>
            <Modal.Body className="flex flex-col gap-3">
              <p className="text-xs text-muted">
                以下是自上次访问以来的离线变更说明：
              </p>
              <ReleaseEntriesList entries={data?.whatsNew ?? []} />
            </Modal.Body>
            <Modal.Footer className="flex items-center justify-between gap-2">
              <Button
                size="sm"
                variant="ghost"
                onPress={() => {
                  handleAcknowledgeWhatsNew();
                  onManualModalChange("about");
                }}
              >
                版本管理
              </Button>
              <Button size="sm" variant="primary" onPress={handleAcknowledgeWhatsNew}>
                我知道了
              </Button>
            </Modal.Footer>
          </Modal.Dialog>
        </Modal.Container>
      </Modal.Backdrop>

      {/* 2. Update Available Modal */}
      <Modal.Backdrop
        isOpen={activeModal === "update" && Boolean(data)}
        onOpenChange={(open) => {
          if (!open) handleCloseUpdateModal();
        }}
        variant="blur"
        isDismissable
      >
        <Modal.Container placement="center" size="lg" scroll="inside">
          <Modal.Dialog aria-label="发现新版本">
            <Modal.CloseTrigger />
            <Modal.Header>
              <div className="flex items-center gap-2.5">
                <div className="flex size-9 shrink-0 items-center justify-center rounded-xl bg-accent/15 text-accent">
                  <Rocket className="size-5" />
                </div>
                <div className="flex flex-col gap-0.5">
                  <div className="flex flex-wrap items-center gap-2">
                    <Modal.Heading>
                      发现新版本 {formatVersionTag(targetLatestVersion)}
                    </Modal.Heading>
                    {isPrerelease(targetLatestVersion) && (
                      <Chip size="sm" variant="soft" color="warning">
                        预发布
                      </Chip>
                    )}
                  </div>
                  <p className="text-xs text-muted">
                    当前运行 {formatVersionTag(data?.version)} → 目标版本{" "}
                    {formatVersionTag(targetLatestVersion)}
                  </p>
                </div>
              </div>
            </Modal.Header>
            <Modal.Body className="flex flex-col gap-3.5">
              {data?.selfUpdate.phase === "failed" && (
                <Alert status="danger">
                  <Alert.Indicator />
                  <Alert.Content>
                    <Alert.Title>上次在线更新未能完成</Alert.Title>
                    <Alert.Description>
                      {data.selfUpdate.error || "更新过程中发生错误"}
                      （当前运行中的网关未受影响）
                    </Alert.Description>
                  </Alert.Content>
                </Alert>
              )}

              {data && !data.selfUpdate.supported && data.selfUpdate.unsupportedReason && (
                <Alert status="default">
                  <Alert.Indicator />
                  <Alert.Content>
                    <Alert.Title>当前环境不支持页面一键更新</Alert.Title>
                    <Alert.Description>
                      {data.selfUpdate.unsupportedReason}
                    </Alert.Description>
                  </Alert.Content>
                </Alert>
              )}

              <ReleaseEntriesList
                entries={data?.updates ?? []}
                emptyHint="暂未获取到该版本的详细变更摘要，可点击下方链接查看 Release 说明。"
              />

              <Surface
                variant="secondary"
                className="rounded-xl border border-border/70 p-3"
              >
                <Disclosure
                  isExpanded={
                    manualCommandsExpanded || !data?.selfUpdate.supported
                  }
                  onExpandedChange={setManualCommandsExpanded}
                >
                  <Disclosure.Heading>
                    <Disclosure.Trigger className="flex w-full items-center justify-between gap-2 text-left text-xs font-medium text-foreground">
                      <span className="flex items-center gap-1.5">
                        <Terminal className="size-3.5 text-muted" />
                        <span>手动升级命令（Docker / Compose / 二进制）</span>
                      </span>
                      <Disclosure.Indicator />
                    </Disclosure.Trigger>
                  </Disclosure.Heading>
                  <Disclosure.Content>
                    <div className="mt-3 flex flex-col gap-2.5 text-xs">
                      {(
                        [
                          { label: "Docker 镜像拉取", cmd: manualCommands.dockerPull },
                          { label: "Docker Compose 滚动更新", cmd: manualCommands.dockerCompose },
                          { label: "Linux 二进制替换安装", cmd: manualCommands.binaryInstall },
                        ] as const
                      ).map((item) => (
                        <div key={item.label} className="flex flex-col gap-1">
                          <div className="flex items-center justify-between gap-2">
                            <span className="text-[11px] font-medium text-muted">
                              {item.label}
                            </span>
                            <Button
                              size="sm"
                              variant="ghost"
                              className="h-6 min-w-0 px-2 text-[11px]"
                              onPress={() =>
                                void copyTextWithToast(item.cmd, `已复制「${item.label}」命令`)
                              }
                            >
                              <Copy className="size-3" />
                              复制
                            </Button>
                          </div>
                          <pre className="overflow-x-auto rounded-lg bg-surface px-2.5 py-2 font-mono text-[11px] text-foreground">
                            {item.cmd}
                          </pre>
                        </div>
                      ))}
                    </div>
                  </Disclosure.Content>
                </Disclosure>
              </Surface>
            </Modal.Body>
            <Modal.Footer className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex items-center gap-2">
                {targetLatestVersion && (
                  <Button
                    size="sm"
                    variant="ghost"
                    onPress={handleDismissLatestForever}
                  >
                    忽略此版本
                  </Button>
                )}
                {data?.releaseUrl && (
                  <a
                    href={data.releaseUrl}
                    target="_blank"
                    rel="noopener noreferrer"
                    className="inline-flex items-center gap-1 text-xs font-medium text-accent hover:underline"
                  >
                    <span>Release 详情</span>
                    <ArrowUpRightFromSquare className="size-3.5" />
                  </a>
                )}
              </div>
              <div className="flex items-center gap-2">
                <Button size="sm" variant="secondary" onPress={handleCloseUpdateModal}>
                  关闭
                </Button>
                {data?.selfUpdate.supported && targetLatestVersion && (
                  <Button
                    size="sm"
                    variant="primary"
                    onPress={() => setConfirmUpdateOpen(true)}
                  >
                    <ArrowUpFromLine className="size-3.5" />
                    一键更新到 {formatVersionTag(targetLatestVersion)}
                  </Button>
                )}
              </div>
            </Modal.Footer>
          </Modal.Dialog>
        </Modal.Container>
      </Modal.Backdrop>

      {/* 3. About / Version Management & Rollback Modal */}
      <Modal.Backdrop
        isOpen={activeModal === "about"}
        onOpenChange={(open) => {
          if (!open) onManualModalChange(null);
        }}
        variant="blur"
        isDismissable
      >
        <Modal.Container placement="center" size="lg" scroll="inside">
          <Modal.Dialog aria-label="版本管理与故障回退">
            <Modal.CloseTrigger />
            <Modal.Header>
              <div className="flex items-center gap-2.5">
                <div className="flex size-9 shrink-0 items-center justify-center rounded-xl bg-accent/15 text-accent">
                  <ShieldCheck className="size-5" />
                </div>
                <div className="flex flex-col gap-0.5">
                  <Modal.Heading>版本管理与故障回退</Modal.Heading>
                  <p className="text-xs text-muted">
                    管理在线升级通道、查看崩溃取证日志并执行安全回退
                  </p>
                </div>
              </div>
            </Modal.Header>

            <Modal.Body className="flex flex-col gap-4">
              {versionQuery.isLoading && !data ? (
                <div className="flex items-center justify-center gap-2 py-8 text-sm text-muted">
                  <Spinner size="sm" />
                  <span>正在加载版本与自更新状态…</span>
                </div>
              ) : !data ? (
                <Alert status="danger">
                  <Alert.Indicator />
                  <Alert.Content>
                    <Alert.Title>无法读取版本状态</Alert.Title>
                    <Alert.Description>
                      {getErrorMessage(versionQuery.error, "请稍后重试")}
                    </Alert.Description>
                  </Alert.Content>
                </Alert>
              ) : (
                <>
                  {/* Version info <dl> */}
                  <Surface
                    variant="secondary"
                    className="rounded-xl border border-border/70 p-3.5"
                  >
                    <dl className="grid grid-cols-1 gap-x-4 gap-y-3 text-xs sm:grid-cols-2">
                      <div className="flex flex-col gap-1 sm:col-span-2">
                        <dt className="text-muted">当前运行版本</dt>
                        <dd className="flex flex-wrap items-center gap-1.5">
                          <span className="font-mono text-sm font-semibold text-foreground">
                            {formatVersionTag(data.version)}
                          </span>
                          <Chip
                            size="sm"
                            variant="soft"
                            color={data.selfUpdate.overrideActive ? "accent" : "default"}
                          >
                            {data.selfUpdate.overrideActive ? "在线升级版" : "内置初始版"}
                          </Chip>
                          {data.selfUpdate.supervised && (
                            <Chip size="sm" variant="soft" color="success">
                              看门狗守护中
                            </Chip>
                          )}
                          {isPrerelease(data.version) && (
                            <Chip size="sm" variant="soft" color="warning">
                              预发布
                            </Chip>
                          )}
                        </dd>
                      </div>

                      <div className="flex flex-col gap-0.5">
                        <dt className="text-muted">基础版本</dt>
                        <dd className="font-mono font-medium text-foreground">
                          {formatVersionTag(data.selfUpdate.baseVersion)}
                        </dd>
                      </div>

                      <div className="flex flex-col gap-0.5">
                        <dt className="text-muted">上一稳定版</dt>
                        <dd className="font-mono font-medium text-foreground">
                          {data.selfUpdate.previousStableVersion
                            ? formatVersionTag(data.selfUpdate.previousStableVersion)
                            : "暂无"}
                        </dd>
                      </div>

                      <div className="flex flex-col gap-0.5 sm:col-span-2">
                        <dt className="text-muted">仓库来源</dt>
                        <dd className="break-all font-mono text-foreground">
                          {data.repoSlug ||
                            "未绑定（设置 UPDATE_REPO 后开启在线检查）"}
                        </dd>
                      </div>

                      <div className="flex flex-col gap-0.5 sm:col-span-2">
                        <dt className="text-muted">上次检查时间</dt>
                        <dd className="text-foreground tabular-nums">
                          {data.checkedAt ? formatDateTime(data.checkedAt) : "尚未检查"}
                        </dd>
                        {data.checkError && (
                          <dd className="mt-1 break-all text-danger">
                            检查报错：{data.checkError}
                          </dd>
                        )}
                      </div>
                    </dl>
                  </Surface>

                  {/* Update Preferences */}
                  <Surface
                    variant="secondary"
                    className="flex flex-col gap-3 rounded-xl border border-border/70 p-3.5"
                  >
                    <div className="text-xs font-semibold text-foreground">
                      更新偏好设置
                    </div>

                    <Switch
                      size="sm"
                      isSelected={data.updateCheckEnabled}
                      isDisabled={preferencesMutation.isPending}
                      onChange={(checked) =>
                        preferencesMutation.mutate({ updateCheckEnabled: checked })
                      }
                    >
                      <Switch.Control>
                        <Switch.Thumb />
                      </Switch.Control>
                      <Switch.Content>
                        <Label className="text-xs font-medium">自动检查更新</Label>
                        <span className="text-[11px] text-muted">
                          定期在后台检测新版本并在控制台提醒
                        </span>
                      </Switch.Content>
                    </Switch>

                    <Separator />

                    <Select
                      fullWidth
                      aria-label="更新通道"
                      value={data.updateChannel}
                      isDisabled={preferencesMutation.isPending}
                      onChange={(val) => {
                        if (val) {
                          preferencesMutation.mutate({
                            updateChannel: String(val) as UpdateChannel,
                          });
                        }
                      }}
                    >
                      <Label className="text-xs font-medium">更新通道</Label>
                      <Select.Trigger>
                        <Select.Value />
                        <Select.Indicator />
                      </Select.Trigger>
                      <Select.Popover>
                        <ListBox>
                          <ListBox.Item
                            id="stable"
                            textValue="稳定版（仅正式发版）"
                          >
                            稳定版（仅正式发版）
                            <ListBox.ItemIndicator />
                          </ListBox.Item>
                          <ListBox.Item
                            id="prerelease"
                            textValue="测试/预发布版（含 beta / rc）"
                          >
                            测试/预发布版（含 beta / rc）
                            <ListBox.ItemIndicator />
                          </ListBox.Item>
                        </ListBox>
                      </Select.Popover>
                    </Select>
                  </Surface>

                  {/* Auto-Rollback Forensics Card */}
                  {rolledBack && (
                    <Alert status="warning" data-testid="about-rollback-forensics">
                      <Alert.Indicator />
                      <Alert.Content>
                        <div className="flex flex-col gap-2">
                          <div className="flex flex-wrap items-center justify-between gap-2">
                            <Alert.Title>
                              自动回退取证：{formatVersionTag(rolledBack.failedVersion)} →{" "}
                              {formatVersionTag(rolledBack.restoredVersion)}
                            </Alert.Title>
                            <Button
                              size="sm"
                              variant="secondary"
                              isPending={dismissRollbackNoticeMutation.isPending}
                              onPress={() => dismissRollbackNoticeMutation.mutate()}
                            >
                              清理失败记录
                            </Button>
                          </div>

                          <Alert.Description>
                            <div className="flex flex-col gap-1 text-xs">
                              <span>失败原因：{rolledBack.reason}</span>
                              <span>
                                数据库状态：
                                {rolledBack.databaseRestored
                                  ? "已自动恢复升级前 SQLite 快照"
                                  : "保留当前数据（仅回退二进制）"}
                              </span>
                              <span className="tabular-nums">
                                发生时间：{formatDateTime(rolledBack.occurredAt)}
                              </span>
                            </div>
                          </Alert.Description>

                          {rolledBack.crashLogTail && (
                            <CrashLogForensicsBlock
                              crashLogTail={rolledBack.crashLogTail}
                              defaultExpanded
                            />
                          )}
                        </div>
                      </Alert.Content>
                    </Alert>
                  )}

                  {/* Manual Rollback Section */}
                  {rollbackTargets.length > 0 && (
                    <Surface
                      variant="secondary"
                      className="flex flex-col gap-3 rounded-xl border border-warning/40 p-3.5"
                      data-testid="manual-rollback-section"
                    >
                      <div className="flex items-center gap-2">
                        <ArrowRotateLeft className="size-4 text-warning" />
                        <span className="text-xs font-semibold text-foreground">
                          手动版本回退
                        </span>
                      </div>

                      <Select
                        fullWidth
                        aria-label="选择回退目标"
                        value={effectiveRollbackTargetId}
                        onChange={(val) => {
                          if (val) {
                            setSelectedRollbackTargetId(String(val));
                            setRestoreDatabase(false);
                          }
                        }}
                      >
                        <Label className="text-xs">回退目标版本</Label>
                        <Select.Trigger>
                          <Select.Value />
                          <Select.Indicator />
                        </Select.Trigger>
                        <Select.Popover>
                          <ListBox>
                            {rollbackTargets.map((target) => {
                              const label = formatRollbackTargetLabel(target);
                              return (
                                <ListBox.Item
                                  key={target.id}
                                  id={target.id}
                                  textValue={label}
                                >
                                  {label}
                                  <ListBox.ItemIndicator />
                                </ListBox.Item>
                              );
                            })}
                          </ListBox>
                        </Select.Popover>
                      </Select>

                      {selectedRollbackTarget?.hasDatabaseBackup && (
                        <div className="rounded-xl border border-border/70 bg-surface p-3">
                          <Switch
                            size="sm"
                            isSelected={restoreDatabase}
                            onChange={setRestoreDatabase}
                          >
                            <Switch.Control>
                              <Switch.Thumb />
                            </Switch.Control>
                            <Switch.Content>
                              <Label className="flex items-center gap-1.5 text-xs font-medium">
                                <Database className="size-3.5 text-muted" />
                                <span>同时恢复升级前的 SQLite 数据快照</span>
                              </Label>
                              <span className="mt-0.5 block font-mono text-[11px] text-foreground/80">
                                {selectedRollbackTarget.backupFileName || "sqlite-backup.db"}
                                {typeof selectedRollbackTarget.backupSizeBytes === "number"
                                  ? ` · ${formatBytes(selectedRollbackTarget.backupSizeBytes)}`
                                  : ""}
                                {selectedRollbackTarget.backupCreatedAt
                                  ? ` · ${formatDateTime(selectedRollbackTarget.backupCreatedAt)}`
                                  : ""}
                              </span>
                              <span className="mt-1 block text-[11px] leading-relaxed text-muted">
                                默认仅回退程序以保留期间数据，若跨库结构迁移异常可勾选连库回退。
                              </span>
                            </Switch.Content>
                          </Switch>
                        </div>
                      )}

                      <div className="flex items-center justify-end">
                        <Button
                          size="sm"
                          variant="danger-soft"
                          isDisabled={!selectedRollbackTarget}
                          onPress={() => setConfirmRollbackOpen(true)}
                        >
                          <ArrowRotateLeft className="size-3.5" />
                          回退并平滑重启
                        </Button>
                      </div>
                    </Surface>
                  )}
                </>
              )}
            </Modal.Body>

            <Modal.Footer className="flex flex-wrap items-center justify-between gap-2">
              <Button
                size="sm"
                variant="secondary"
                isPending={checkMutation.isPending}
                onPress={() => checkMutation.mutate()}
              >
                <ArrowsRotateRight className="size-3.5" />
                立即检查
              </Button>

              <div className="flex items-center gap-2">
                {data?.updateAvailable && data.latestVersion && (
                  <Button
                    size="sm"
                    variant="primary"
                    onPress={() => onManualModalChange("update")}
                  >
                    查看新版本
                  </Button>
                )}
                <Button
                  size="sm"
                  variant="ghost"
                  onPress={() => onManualModalChange(null)}
                >
                  关闭
                </Button>
              </div>
            </Modal.Footer>
          </Modal.Dialog>
        </Modal.Container>
      </Modal.Backdrop>

      {/* 4. Non-dismissable Real-Time Progress Modal */}
      <Modal.Backdrop
        isOpen={activeModal === "progress"}
        onOpenChange={(open) => {
          if (!open && canCloseProgress) {
            handleCloseProgress();
          }
        }}
        variant="blur"
        isDismissable={canCloseProgress}
        isKeyboardDismissDisabled={!canCloseProgress}
      >
        <Modal.Container placement="center" size="md">
          <Modal.Dialog
            aria-label={progressKind === "rollback" ? "版本回退进度" : "版本更新进度"}
          >
            <Modal.Header>
              <Modal.Heading>
                {restartOutcome === "done"
                  ? `已切换至 ${formatVersionTag(data?.version || pendingRestart?.target)}`
                  : restartOutcome === "rolled_back"
                    ? "启动异常，已触发看门狗自动回退"
                    : restartOutcome === "failed"
                      ? progressKind === "rollback"
                        ? "版本回退失败"
                        : "在线更新失败"
                      : progressKind === "rollback"
                        ? `正在回退至 ${formatVersionTag(pendingRestart?.target)}`
                        : `正在更新至 ${formatVersionTag(
                            pendingRestart?.target ||
                              data?.selfUpdate.targetVersion ||
                              targetLatestVersion,
                          )}`}
              </Modal.Heading>
            </Modal.Header>

            <Modal.Body className="flex flex-col gap-4">
              <div className="flex flex-col gap-1.5">
                <ProgressBar
                  aria-label="更新执行进度"
                  value={
                    restartOutcome === "done"
                      ? 100
                      : (progressData.percent ?? 0)
                  }
                  isIndeterminate={
                    restartOutcome === "waiting" && progressData.percent === null
                  }
                  size="sm"
                  color={
                    restartOutcome === "failed"
                      ? "danger"
                      : restartOutcome === "rolled_back"
                        ? "warning"
                        : restartOutcome === "done"
                          ? "success"
                          : "accent"
                  }
                >
                  <ProgressBar.Track>
                    <ProgressBar.Fill />
                  </ProgressBar.Track>
                </ProgressBar>

                <div className="flex items-center justify-between text-[11px] text-muted tabular-nums">
                  <span>
                    {data?.selfUpdate.phase === "downloading" &&
                    (data.selfUpdate.doneBytes > 0 || data.selfUpdate.totalBytes > 0)
                      ? data.selfUpdate.totalBytes > 0
                        ? `已下载 ${formatBytes(data.selfUpdate.doneBytes)} / ${formatBytes(
                            data.selfUpdate.totalBytes,
                          )}`
                        : `已下载 ${formatBytes(data.selfUpdate.doneBytes)}`
                      : restartOutcome === "waiting"
                        ? "正在与网关同步实时阶段状态…"
                        : restartOutcome === "done"
                          ? "新版本已通过健康检查"
                          : "流程已结束"}
                  </span>
                  <span>已等待 {elapsedSec}s</span>
                </div>
              </div>

              <StepChecklist steps={progressData.steps} />

              {restartOutcome === "done" && (
                <Alert status="success">
                  <Alert.Indicator />
                  <Alert.Content>
                    <Alert.Title>切换完成，正在刷新页面</Alert.Title>
                    <Alert.Description>
                      网关已稳定运行于{" "}
                      {formatVersionTag(data?.version || pendingRestart?.target)}。
                    </Alert.Description>
                  </Alert.Content>
                </Alert>
              )}

              {restartOutcome === "rolled_back" && (
                <Alert status="warning">
                  <Alert.Indicator />
                  <Alert.Content>
                    <div className="flex flex-col gap-1.5">
                      <Alert.Title>
                        看门狗已自动恢复至{" "}
                        {formatVersionTag(
                          rolledBack?.restoredVersion || data?.version,
                        )}
                      </Alert.Title>
                      <Alert.Description>
                        {rolledBack?.reason || "新版本启动或健康检查超时，服务已自动回退。"}
                      </Alert.Description>
                      {rolledBack?.crashLogTail && (
                        <CrashLogForensicsBlock
                          crashLogTail={rolledBack.crashLogTail}
                          defaultExpanded
                        />
                      )}
                    </div>
                  </Alert.Content>
                </Alert>
              )}

              {restartOutcome === "failed" && (
                <Alert status="danger">
                  <Alert.Indicator />
                  <Alert.Content>
                    <Alert.Title>当前运行中的网关未受影响</Alert.Title>
                    <Alert.Description>
                      {data?.selfUpdate.error || "更新未能完成，请检查网络或安装包校验后重试。"}
                    </Alert.Description>
                  </Alert.Content>
                </Alert>
              )}
            </Modal.Body>

            <Modal.Footer className="flex items-center justify-between gap-2">
              {canCloseProgress ? (
                <>
                  <span className="text-xs text-muted">
                    {restartOutcome === "done" ? "即将自动刷新控制台" : "可安全关闭此窗口"}
                  </span>
                  <div className="flex items-center gap-2">
                    {restartOutcome === "done" && (
                      <Button
                        size="sm"
                        variant="primary"
                        onPress={() => window.location.reload()}
                      >
                        立即刷新
                      </Button>
                    )}
                    <Button size="sm" variant="secondary" onPress={handleCloseProgress}>
                      关闭
                    </Button>
                  </div>
                </>
              ) : (
                <span className="text-xs text-muted">
                  请勿关闭或刷新浏览器，重启期间将自动检测恢复状态…
                </span>
              )}
            </Modal.Footer>
          </Modal.Dialog>
        </Modal.Container>
      </Modal.Backdrop>

      {/* Update Confirmation AlertDialog */}
      <AlertDialog.Backdrop
        isOpen={confirmUpdateOpen}
        onOpenChange={setConfirmUpdateOpen}
        variant="blur"
      >
        <AlertDialog.Container placement="center" size="md">
          <AlertDialog.Dialog aria-label="确认一键更新">
            <AlertDialog.Header>
              <AlertDialog.Icon status="accent" />
              <AlertDialog.Heading>
                确认一键更新到 {formatVersionTag(targetLatestVersion)}？
              </AlertDialog.Heading>
            </AlertDialog.Header>
            <AlertDialog.Body>
              <div className="flex flex-col gap-2 text-xs leading-relaxed text-muted">
                <p>更新引擎将按以下安全流水线执行无损升级：</p>
                <ul className="list-disc space-y-1 pl-4 text-foreground/90">
                  <li>下载发布包并强制校验 SHA-256 完整性摘要；</li>
                  <li>
                    启动切换前执行 <code className="font-mono">--self-test</code>{" "}
                    预检，验证二进制完整性与兼容性；
                  </li>
                  <li>切换前自动备份当前 SQLite 数据库快照以供回退；</li>
                  <li>
                    平滑排空在途请求（最多等待{" "}
                    <span className="font-mono font-medium">
                      {data?.selfUpdate.graceSec ?? 30}s
                    </span>
                    ）后重启服务；
                  </li>
                  <li>
                    看门狗自愈回退保障：若新版本启动崩溃或健康检查失败，将自动回退至上一稳定版本。
                  </li>
                </ul>
              </div>
            </AlertDialog.Body>
            <AlertDialog.Footer className="flex gap-2">
              <Button
                size="sm"
                variant="secondary"
                onPress={() => setConfirmUpdateOpen(false)}
              >
                取消
              </Button>
              <Button
                size="sm"
                variant="primary"
                isPending={startUpdateMutation.isPending}
                onPress={() => {
                  if (targetLatestVersion) {
                    startUpdateMutation.mutate(targetLatestVersion);
                  }
                }}
              >
                确认并开始更新
              </Button>
            </AlertDialog.Footer>
          </AlertDialog.Dialog>
        </AlertDialog.Container>
      </AlertDialog.Backdrop>

      {/* Manual Rollback Confirmation AlertDialog */}
      <AlertDialog.Backdrop
        isOpen={confirmRollbackOpen}
        onOpenChange={setConfirmRollbackOpen}
        variant="blur"
      >
        <AlertDialog.Container placement="center" size="md">
          <AlertDialog.Dialog aria-label="确认版本回退">
            <AlertDialog.Header>
              <AlertDialog.Icon status="warning" />
              <AlertDialog.Heading>
                确认回退至{" "}
                {selectedRollbackTarget
                  ? formatVersionTag(selectedRollbackTarget.version)
                  : "选定版本"}
                ？
              </AlertDialog.Heading>
            </AlertDialog.Header>
            <AlertDialog.Body>
              <div className="flex flex-col gap-2 text-xs leading-relaxed text-muted">
                <p>
                  网关将在最多{" "}
                  <span className="font-mono font-medium text-foreground">
                    {data?.selfUpdate.graceSec ?? 30}s
                  </span>{" "}
                  排空在途请求后平滑重启并切换至目标版本。
                </p>
                {restoreDatabase && selectedRollbackTarget?.hasDatabaseBackup ? (
                  <Alert status="warning">
                    <Alert.Indicator />
                    <Alert.Content>
                      <Alert.Title>已勾选连库回退</Alert.Title>
                      <Alert.Description>
                        将使用快照{" "}
                        <span className="font-mono">
                          {selectedRollbackTarget.backupFileName || "sqlite-backup.db"}
                        </span>{" "}
                        覆盖当前 SQLite 数据库，升级后产生的新配置与日志将丢失。
                      </Alert.Description>
                    </Alert.Content>
                  </Alert>
                ) : (
                  <p className="text-foreground/85">
                    本次仅回退网关程序，当前 SQLite 数据库与配置将完整保留。
                  </p>
                )}
              </div>
            </AlertDialog.Body>
            <AlertDialog.Footer className="flex gap-2">
              <Button
                size="sm"
                variant="secondary"
                onPress={() => setConfirmRollbackOpen(false)}
              >
                取消
              </Button>
              <Button
                size="sm"
                variant="danger"
                isPending={rollbackMutation.isPending}
                onPress={() => {
                  if (selectedRollbackTarget) {
                    rollbackMutation.mutate({
                      targetId: selectedRollbackTarget.id,
                      targetVersion: selectedRollbackTarget.version,
                      restoreDatabase:
                        Boolean(selectedRollbackTarget.hasDatabaseBackup) &&
                        restoreDatabase,
                    });
                  }
                }}
              >
                确认回退并重启
              </Button>
            </AlertDialog.Footer>
          </AlertDialog.Dialog>
        </AlertDialog.Container>
      </AlertDialog.Backdrop>
    </>
  );
}
