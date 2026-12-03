import type { components } from "../api/schema";

export type UpdateChannel = components["schemas"]["UpdateChannel"];
export type SelfUpdatePhase = components["schemas"]["SelfUpdatePhase"];
export type ChangelogGroup = components["schemas"]["ChangelogGroup"];
export type ReleaseEntry = components["schemas"]["ReleaseEntry"];
export type RollbackTarget = components["schemas"]["RollbackTarget"];
export type RolledBackNotice = components["schemas"]["RolledBackNotice"];
export type SelfUpdateStatus = components["schemas"]["SelfUpdateStatus"];
export type SystemVersionResponse = components["schemas"]["SystemVersionResponse"];
export type UpdatePreferencesRequest = components["schemas"]["UpdatePreferencesRequest"];
export type StartSystemUpdateRequest = components["schemas"]["StartSystemUpdateRequest"];
export type RollbackSystemUpdateRequest = components["schemas"]["RollbackSystemUpdateRequest"];
export type SystemUpdateActionResponse = components["schemas"]["SystemUpdateActionResponse"];

export const SEEN_VERSION_KEY = "vernier:seen-version";
export const DISMISSED_UPDATE_KEY = "vernier:dismissed-update";

export function readStored(key: string): string | null {
  if (typeof window === "undefined") return null;
  try {
    return window.localStorage.getItem(key);
  } catch {
    return null;
  }
}

export function writeStored(key: string, value: string | null): void {
  if (typeof window === "undefined") return;
  try {
    if (value === null) {
      window.localStorage.removeItem(key);
    } else {
      window.localStorage.setItem(key, value);
    }
  } catch {
    // Ignore storage quota or private browsing errors.
  }
}

export function normalizeVersion(v?: string | null): string {
  if (!v) return "";
  return v.trim().replace(/^v/i, "");
}

export function formatVersionTag(v?: string | null): string {
  const raw = (v ?? "").trim();
  if (!raw) return "dev";
  if (/^dev$/i.test(raw)) return raw;
  return raw.startsWith("v") || raw.startsWith("V") ? `v${raw.slice(1)}` : `v${raw}`;
}

export function isPrerelease(v?: string): boolean {
  if (!v) return false;
  const trimmed = v.trim();
  if (!trimmed) return false;
  const withoutBuild = trimmed.split("+")[0] ?? "";
  return /^v?\d+(?:\.\d+){1,2}-[0-9A-Za-z.-]+$/.test(withoutBuild);
}

export function updateIsBusy(su?: SelfUpdateStatus): boolean {
  if (!su) return false;
  return (
    su.phase === "downloading" ||
    su.phase === "verifying" ||
    su.phase === "backing_up" ||
    su.phase === "restarting"
  );
}

export function shouldRecordInitialSeen(
  data: SystemVersionResponse | undefined,
  storedSeen: string | null,
): boolean {
  if (!data?.version) return false;
  if (storedSeen === null || storedSeen.trim() === "") {
    return true;
  }
  if (normalizeVersion(storedSeen) === normalizeVersion(data.version)) {
    return false;
  }
  return (data.whatsNew?.length ?? 0) === 0;
}

export type AutoModalKind = "whatsnew" | "update" | null;

export function pickAutoModal(
  data: SystemVersionResponse | undefined,
  seen: string | null,
  dismissed: string | null,
): AutoModalKind {
  if (!data || updateIsBusy(data.selfUpdate)) {
    return null;
  }

  if (
    seen !== null &&
    seen.trim() !== "" &&
    normalizeVersion(seen) !== normalizeVersion(data.version) &&
    (data.whatsNew?.length ?? 0) > 0
  ) {
    return "whatsnew";
  }

  const latest = data.latestVersion?.trim();
  if (data.updateAvailable && latest) {
    if (dismissed && normalizeVersion(dismissed) === normalizeVersion(latest)) {
      return null;
    }
    const rolledBackFailed = data.selfUpdate?.rolledBack?.failedVersion;
    if (
      rolledBackFailed &&
      normalizeVersion(rolledBackFailed) === normalizeVersion(latest)
    ) {
      return null;
    }
    return "update";
  }

  return null;
}

export type UpdateStepState = "pending" | "active" | "done" | "error";

export interface UpdateStep {
  id: string;
  label: string;
  detail?: string;
  state: UpdateStepState;
}

export interface UpdateStepsResult {
  steps: UpdateStep[];
  percent: number | null;
}

export function formatBytes(n: number): string {
  if (!Number.isFinite(n) || n <= 0) return "0 B";
  const units = ["B", "KB", "MB", "GB"];
  let value = n;
  let unitIndex = 0;
  while (value >= 1024 && unitIndex < units.length - 1) {
    value /= 1024;
    unitIndex += 1;
  }
  if (unitIndex === 0) {
    return `${Math.round(value)} B`;
  }
  return `${value >= 100 ? value.toFixed(0) : value.toFixed(1)} ${units[unitIndex]}`;
}

export function computeUpdateSteps(
  kind: "update" | "rollback",
  su?: SelfUpdateStatus,
): UpdateStepsResult {
  const phase = su?.phase ?? "idle";

  if (kind === "rollback") {
    const steps: UpdateStep[] = [
      { id: "prepare", label: "准备回退目标与快照", state: "pending" },
      { id: "restart", label: "排空请求并平滑重启", state: "pending" },
    ];

    if (phase === "restarting") {
      steps[0]!.state = "done";
      steps[1]!.state = "active";
      steps[1]!.detail = su?.graceSec
        ? `等待最多 ${su.graceSec}s 排空在途请求并重新拉起服务`
        : "正在排空在途请求并重新拉起服务";
      return { steps, percent: null };
    }

    if (phase === "failed") {
      steps[0]!.state = "error";
      steps[0]!.detail = su?.error;
      return { steps, percent: null };
    }

    steps[0]!.state = "active";
    steps[0]!.detail = "正在切换目标版本槽位并准备数据快照";
    return { steps, percent: null };
  }

  const steps: UpdateStep[] = [
    { id: "download", label: "下载安装包", state: "pending" },
    { id: "verify", label: "校验 SHA-256 与启动预检", state: "pending" },
    { id: "restart", label: "备份数据并平滑重启", state: "pending" },
  ];

  const doneBytes = su?.doneBytes ?? 0;
  const totalBytes = su?.totalBytes ?? 0;

  if (phase === "downloading") {
    steps[0]!.state = "active";
    if (totalBytes > 0) {
      const pct = Math.max(0, Math.min(100, Math.round((doneBytes / totalBytes) * 100)));
      steps[0]!.detail = `${formatBytes(doneBytes)} / ${formatBytes(totalBytes)} (${pct}%)`;
      return { steps, percent: pct };
    }
    if (doneBytes > 0) {
      steps[0]!.detail = `已下载 ${formatBytes(doneBytes)}`;
    }
    return { steps, percent: null };
  }

  if (phase === "verifying") {
    steps[0]!.state = "done";
    steps[1]!.state = "active";
    steps[1]!.detail = "正在校验发布包 SHA-256 摘要并执行 --self-test 预检";
    return { steps, percent: null };
  }

  if (phase === "backing_up") {
    steps[0]!.state = "done";
    steps[1]!.state = "done";
    steps[2]!.state = "active";
    steps[2]!.detail = "正在备份当前 SQLite 数据库快照";
    return { steps, percent: null };
  }

  if (phase === "restarting") {
    steps[0]!.state = "done";
    steps[1]!.state = "done";
    steps[2]!.state = "active";
    steps[2]!.detail = su?.graceSec
      ? `正在排空在途请求（最多 ${su.graceSec}s）并重启网关`
      : "正在排空在途请求并重启网关";
    return { steps, percent: null };
  }

  if (phase === "failed") {
    if (doneBytes > 0 && (totalBytes <= 0 || doneBytes >= totalBytes)) {
      steps[0]!.state = "done";
      steps[1]!.state = "error";
      steps[1]!.detail = su?.error;
    } else {
      steps[0]!.state = "error";
      steps[0]!.detail = su?.error;
    }
    return { steps, percent: null };
  }

  steps[0]!.state = "active";
  return { steps, percent: null };
}

export interface PendingRestart {
  kind: "update" | "rollback";
  target: string;
  startedAt: number;
}

export type RestartOutcome = "waiting" | "done" | "failed" | "rolled_back";

export function evaluateRestartOutcome(
  pending: PendingRestart,
  data?: SystemVersionResponse,
): RestartOutcome {
  if (!data) {
    return "waiting";
  }

  const busy = updateIsBusy(data.selfUpdate);
  const currentNorm = normalizeVersion(data.version);
  const targetNorm = normalizeVersion(pending.target);

  if (targetNorm && currentNorm === targetNorm && !busy) {
    return "done";
  }

  if (data.selfUpdate.phase === "failed") {
    return "failed";
  }

  const rolledBack = data.selfUpdate.rolledBack;
  if (!busy && rolledBack) {
    if (targetNorm && normalizeVersion(rolledBack.failedVersion) === targetNorm) {
      return "rolled_back";
    }
    if (pending.kind === "update" && targetNorm && currentNorm !== targetNorm) {
      return "rolled_back";
    }
  }

  return "waiting";
}
