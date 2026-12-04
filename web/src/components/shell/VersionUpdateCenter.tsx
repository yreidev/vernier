import { useEffect, useMemo, useRef, useState } from "react";
import { Alert, Button, Chip, Tooltip, toast } from "@heroui/react";
import { ShieldExclamation, Tag } from "@gravity-ui/icons";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { apiClient, unwrapData } from "../../api/client";
import {
  computeUpdateSteps,
  DISMISSED_UPDATE_KEY,
  evaluateRestartOutcome,
  formatVersionTag,
  pickAutoModal,
  readStored,
  SEEN_VERSION_KEY,
  shouldRecordInitialSeen,
  updateIsBusy,
  writeStored,
  type PendingRestart,
  type RolledBackNotice,
  type SystemVersionResponse,
  type UpdatePreferencesRequest,
} from "../../lib/version-update";
import {
  buildManualCommands,
  getErrorMessage,
  pickDefaultRollbackTargetId,
  SYSTEM_VERSION_QUERY_KEY,
  useSystemVersionQuery,
  type VersionModalKind,
} from "./version-update/versionUpdateHelpers";
import {
  UpdateAvailableModal,
  WhatsNewModal,
} from "./version-update/VersionNotifyModals";
import { AboutVersionModal } from "./version-update/AboutVersionModal";
import { ProgressAndConfirmModals } from "./version-update/ProgressAndConfirmModals";

export { SYSTEM_VERSION_QUERY_KEY, useSystemVersionQuery, type VersionModalKind };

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

  useEffect(() => {
    if (!data) return;
    if (shouldRecordInitialSeen(data, seenVersion)) {
      writeStored(SEEN_VERSION_KEY, data.version);
      setSeenVersion(data.version);
    }
  }, [data, seenVersion]);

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

  const restartOutcome = useMemo(() => {
    if (!pendingRestart) return "waiting" as const;
    return evaluateRestartOutcome(pendingRestart, data);
  }, [pendingRestart, data]);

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
      <WhatsNewModal
        isOpen={activeModal === "whatsnew" && Boolean(data)}
        data={data}
        onAcknowledge={handleAcknowledgeWhatsNew}
        onOpenAbout={() => onManualModalChange("about")}
      />

      <UpdateAvailableModal
        isOpen={activeModal === "update" && Boolean(data)}
        data={data}
        targetLatestVersion={targetLatestVersion}
        manualCommands={manualCommands}
        manualCommandsExpanded={manualCommandsExpanded}
        onManualCommandsExpandedChange={setManualCommandsExpanded}
        onClose={handleCloseUpdateModal}
        onDismissForever={handleDismissLatestForever}
        onStartUpdateConfirm={() => setConfirmUpdateOpen(true)}
      />

      <AboutVersionModal
        isOpen={activeModal === "about"}
        onClose={() => onManualModalChange(null)}
        isLoading={versionQuery.isLoading}
        error={versionQuery.error}
        data={data}
        rolledBack={rolledBack}
        isUpdatingPreferences={preferencesMutation.isPending}
        onUpdatePreferences={(body) => preferencesMutation.mutate(body)}
        isDismissingRollback={dismissRollbackNoticeMutation.isPending}
        onDismissRollback={() => dismissRollbackNoticeMutation.mutate()}
        rollbackTargets={rollbackTargets}
        effectiveRollbackTargetId={effectiveRollbackTargetId}
        onSelectRollbackTargetId={(id) => {
          setSelectedRollbackTargetId(id);
          setRestoreDatabase(false);
        }}
        selectedRollbackTarget={selectedRollbackTarget}
        restoreDatabase={restoreDatabase}
        onRestoreDatabaseChange={setRestoreDatabase}
        onOpenRollbackConfirm={() => setConfirmRollbackOpen(true)}
        isCheckingVersion={checkMutation.isPending}
        onCheckVersion={() => checkMutation.mutate()}
        onViewNewVersion={() => onManualModalChange("update")}
      />

      <ProgressAndConfirmModals
        progressOpen={activeModal === "progress"}
        canCloseProgress={canCloseProgress}
        onCloseProgress={handleCloseProgress}
        progressKind={progressKind}
        restartOutcome={restartOutcome}
        data={data}
        pendingRestart={pendingRestart}
        targetLatestVersion={targetLatestVersion}
        progressData={progressData}
        elapsedSec={elapsedSec}
        rolledBack={rolledBack}
        confirmUpdateOpen={confirmUpdateOpen}
        onConfirmUpdateOpenChange={setConfirmUpdateOpen}
        isStartingUpdate={startUpdateMutation.isPending}
        onConfirmStartUpdate={() => {
          if (targetLatestVersion) {
            startUpdateMutation.mutate(targetLatestVersion);
          }
        }}
        confirmRollbackOpen={confirmRollbackOpen}
        onConfirmRollbackOpenChange={setConfirmRollbackOpen}
        selectedRollbackTarget={selectedRollbackTarget}
        restoreDatabase={restoreDatabase}
        isRollingBack={rollbackMutation.isPending}
        onConfirmRollback={() => {
          if (selectedRollbackTarget) {
            rollbackMutation.mutate({
              targetId: selectedRollbackTarget.id,
              targetVersion: selectedRollbackTarget.version,
              restoreDatabase:
                Boolean(selectedRollbackTarget.hasDatabaseBackup) && restoreDatabase,
            });
          }
        }}
      />
    </>
  );
}
