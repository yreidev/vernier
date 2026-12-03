// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  computeUpdateSteps,
  DISMISSED_UPDATE_KEY,
  evaluateRestartOutcome,
  formatBytes,
  isPrerelease,
  pickAutoModal,
  readStored,
  SEEN_VERSION_KEY,
  shouldRecordInitialSeen,
  updateIsBusy,
  writeStored,
  type SystemVersionResponse,
} from "../lib/version-update";
import {
  AutoRollbackBanner,
  SidebarVersionButton,
  VersionUpdateCenter,
} from "../components/shell/VersionUpdateCenter";

if (typeof globalThis.CSS === "undefined") {
  (globalThis as unknown as { CSS: { escape: (v: string) => string } }).CSS = {
    escape: (v: string) => v.replace(/([^\w-])/g, "\\$1"),
  };
}

function makeVersionFixture(
  overrides: Partial<SystemVersionResponse> = {},
): SystemVersionResponse {
  return {
    version: "0.1.9",
    repoSlug: "acme/vernier",
    releaseBaseUrl: "https://github.com/acme/vernier/releases",
    updateCheckEnabled: true,
    updateChannel: "stable",
    latestVersion: "0.2.0",
    updateAvailable: false,
    updates: [],
    whatsNew: [],
    checkedAt: "2026-12-02T14:00:00Z",
    selfUpdate: {
      supported: true,
      supervised: true,
      baseVersion: "0.1.0",
      runningVersion: "0.1.9",
      overrideActive: true,
      previousStableVersion: "0.1.8",
      phase: "idle",
      doneBytes: 0,
      totalBytes: 0,
      graceSec: 30,
      rollbackTargets: [],
    },
    ...overrides,
  };
}

function createTestQueryClient() {
  return new QueryClient({
    defaultOptions: {
      queries: { retry: false },
      mutations: { retry: false },
    },
  });
}

beforeEach(() => {
  window.localStorage.clear();
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("version-update pure helpers", () => {
  it("detects prerelease versions and formats byte sizes cleanly", () => {
    expect(isPrerelease("0.2.0-beta.1")).toBe(true);
    expect(isPrerelease("v1.0.0-rc.2+build.9")).toBe(true);
    expect(isPrerelease("0.2.0")).toBe(false);
    expect(isPrerelease("0.2.0+build.1")).toBe(false);
    expect(isPrerelease("dev")).toBe(false);
    expect(isPrerelease(undefined)).toBe(false);

    expect(formatBytes(0)).toBe("0 B");
    expect(formatBytes(512)).toBe("512 B");
    expect(formatBytes(1536)).toBe("1.5 KB");
    expect(formatBytes(12 * 1024 * 1024)).toBe("12.0 MB");

    writeStored(SEEN_VERSION_KEY, "0.1.9");
    expect(readStored(SEEN_VERSION_KEY)).toBe("0.1.9");
    writeStored(SEEN_VERSION_KEY, null);
    expect(readStored(SEEN_VERSION_KEY)).toBeNull();
  });

  it("handles shouldRecordInitialSeen for first visit, empty whatsNew, and real upgrades", () => {
    const withWhatsNew = makeVersionFixture({
      version: "0.2.0",
      whatsNew: [
        {
          version: "0.2.0",
          prerelease: false,
          groups: [{ title: "新特性", items: ["支持自动回退看门狗"] }],
        },
      ],
    });
    const emptyWhatsNew = makeVersionFixture({
      version: "0.2.0",
      whatsNew: [],
    });

    // First visit silently records current version even if whatsNew is non-empty
    expect(shouldRecordInitialSeen(withWhatsNew, null)).toBe(true);
    // Already seen current version -> no write needed
    expect(shouldRecordInitialSeen(withWhatsNew, "0.2.0")).toBe(false);
    // Upgraded from older seen version AND whatsNew has items -> do not silently suppress
    expect(shouldRecordInitialSeen(withWhatsNew, "0.1.9")).toBe(false);
    // Upgraded from older seen version BUT whatsNew is empty -> silently record
    expect(shouldRecordInitialSeen(emptyWhatsNew, "0.1.9")).toBe(true);
  });

  it("picks auto modal with whatsnew priority, dismissed suppression, and rollback guard", () => {
    const upgradedAndUpdateAvail = makeVersionFixture({
      version: "0.2.0",
      latestVersion: "0.3.0",
      updateAvailable: true,
      whatsNew: [
        {
          version: "0.2.0",
          prerelease: false,
          groups: [{ title: "改进", items: ["优化流式转发"] }],
        },
      ],
    });

    // Seen older version + whatsNew -> whatsnew takes priority
    expect(pickAutoModal(upgradedAndUpdateAvail, "0.1.9", null)).toBe("whatsnew");
    // Seen current version + update available -> update modal
    expect(pickAutoModal(upgradedAndUpdateAvail, "0.2.0", null)).toBe("update");
    // Dismissed latest version -> suppressed
    expect(pickAutoModal(upgradedAndUpdateAvail, "0.2.0", "0.3.0")).toBeNull();
    // Busy selfUpdate -> null
    expect(
      pickAutoModal(
        makeVersionFixture({
          updateAvailable: true,
          latestVersion: "0.3.0",
          selfUpdate: {
            ...makeVersionFixture().selfUpdate,
            phase: "downloading",
          },
        }),
        "0.1.9",
        null,
      ),
    ).toBeNull();
    expect(updateIsBusy({ ...makeVersionFixture().selfUpdate, phase: "restarting" })).toBe(
      true,
    );
    expect(updateIsBusy({ ...makeVersionFixture().selfUpdate, phase: "idle" })).toBe(false);

    // Rolled-back failedVersion matches latestVersion -> suppress auto nag
    const rolledBackSameLatest = makeVersionFixture({
      version: "0.1.9",
      latestVersion: "0.2.0",
      updateAvailable: true,
      selfUpdate: {
        ...makeVersionFixture().selfUpdate,
        rolledBack: {
          failedVersion: "0.2.0",
          restoredVersion: "0.1.9",
          reason: "healthz timeout",
          databaseRestored: false,
          occurredAt: "2026-12-02T14:10:00Z",
        },
      },
    });
    expect(pickAutoModal(rolledBackSameLatest, "0.1.9", null)).toBeNull();
  });

  it("evaluates restart outcomes for waiting, done, failed, and rolled_back", () => {
    const pendingUpdate = {
      kind: "update" as const,
      target: "0.2.0",
      startedAt: 1_700_000_000_000,
    };

    expect(evaluateRestartOutcome(pendingUpdate, undefined)).toBe("waiting");

    expect(
      evaluateRestartOutcome(
        pendingUpdate,
        makeVersionFixture({
          version: "0.1.9",
          selfUpdate: {
            ...makeVersionFixture().selfUpdate,
            phase: "restarting",
          },
        }),
      ),
    ).toBe("waiting");

    expect(
      evaluateRestartOutcome(
        pendingUpdate,
        makeVersionFixture({
          version: "0.2.0",
          selfUpdate: {
            ...makeVersionFixture().selfUpdate,
            phase: "idle",
          },
        }),
      ),
    ).toBe("done");

    expect(
      evaluateRestartOutcome(
        pendingUpdate,
        makeVersionFixture({
          version: "0.1.9",
          selfUpdate: {
            ...makeVersionFixture().selfUpdate,
            phase: "failed",
            error: "sha256 mismatch",
          },
        }),
      ),
    ).toBe("failed");

    expect(
      evaluateRestartOutcome(
        pendingUpdate,
        makeVersionFixture({
          version: "0.1.9",
          selfUpdate: {
            ...makeVersionFixture().selfUpdate,
            phase: "idle",
            rolledBack: {
              failedVersion: "0.2.0",
              restoredVersion: "0.1.9",
              reason: "panic on startup",
              crashLogTail: "panic: sqlite schema",
              databaseRestored: true,
              occurredAt: "2026-12-02T14:15:00Z",
            },
          },
        }),
      ),
    ).toBe("rolled_back");

    // Also covers rollback target completion
    expect(
      evaluateRestartOutcome(
        { kind: "rollback", target: "0.1.8", startedAt: 1_700_000_000_000 },
        makeVersionFixture({
          version: "0.1.8",
          selfUpdate: {
            ...makeVersionFixture().selfUpdate,
            phase: "idle",
          },
        }),
      ),
    ).toBe("done");
  });

  it("computes update and rollback steps with exact labels and percentages", () => {
    const baseSu = makeVersionFixture().selfUpdate;

    const dl = computeUpdateSteps("update", {
      ...baseSu,
      phase: "downloading",
      doneBytes: 5 * 1024 * 1024,
      totalBytes: 10 * 1024 * 1024,
    });
    expect(dl.steps.map((s) => s.label)).toEqual([
      "下载安装包",
      "校验 SHA-256 与启动预检",
      "备份数据并平滑重启",
    ]);
    expect(dl.steps.map((s) => s.state)).toEqual(["active", "pending", "pending"]);
    expect(dl.percent).toBe(50);

    const verifying = computeUpdateSteps("update", { ...baseSu, phase: "verifying" });
    expect(verifying.steps.map((s) => s.state)).toEqual(["done", "active", "pending"]);
    expect(verifying.percent).toBeNull();

    const restarting = computeUpdateSteps("update", { ...baseSu, phase: "restarting" });
    expect(restarting.steps.map((s) => s.state)).toEqual(["done", "done", "active"]);
    expect(restarting.percent).toBeNull();

    const rbRestarting = computeUpdateSteps("rollback", { ...baseSu, phase: "restarting" });
    expect(rbRestarting.steps.map((s) => s.label)).toEqual([
      "准备回退目标与快照",
      "排空请求并平滑重启",
    ]);
    expect(rbRestarting.steps.map((s) => s.state)).toEqual(["done", "active"]);
    expect(rbRestarting.percent).toBeNull();
  });
});

describe("SidebarVersionButton and AutoRollbackBanner", () => {
  it("displays 新版本 badge when updateAvailable is true and triggers onOpenUpdate", () => {
    const queryClient = createTestQueryClient();
    const onOpenUpdate = vi.fn();
    const data = makeVersionFixture({
      version: "0.1.9",
      latestVersion: "0.2.0",
      updateAvailable: true,
    });

    render(
      <QueryClientProvider client={queryClient}>
        <SidebarVersionButton
          collapsed={false}
          data={data}
          onOpenUpdate={onOpenUpdate}
        />
      </QueryClientProvider>,
    );

    expect(screen.getByText("网关版本")).toBeTruthy();
    expect(screen.getByText("v0.1.9")).toBeTruthy();
    expect(screen.getByText("新版本 v0.2.0")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "网关版本 v0.1.9" }));
    expect(onOpenUpdate).toHaveBeenCalledTimes(1);
  });

  it("displays 已自动回退 badge with higher priority when rolledBack is present", () => {
    const queryClient = createTestQueryClient();
    const onOpenAbout = vi.fn();
    const data = makeVersionFixture({
      version: "0.1.9",
      latestVersion: "0.2.0",
      updateAvailable: true,
      selfUpdate: {
        ...makeVersionFixture().selfUpdate,
        rolledBack: {
          failedVersion: "0.2.0",
          restoredVersion: "0.1.9",
          reason: "startup crash",
          databaseRestored: false,
          occurredAt: "2026-12-02T14:20:00Z",
        },
      },
    });

    render(
      <QueryClientProvider client={queryClient}>
        <SidebarVersionButton
          collapsed={false}
          data={data}
          onOpenAbout={onOpenAbout}
        />
      </QueryClientProvider>,
    );

    expect(screen.getByText("已自动回退")).toBeTruthy();
    expect(screen.queryByText("新版本 v0.2.0")).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: "网关版本 v0.1.9" }));
    expect(onOpenAbout).toHaveBeenCalledTimes(1);
  });

  it("renders AutoRollbackBanner and dismisses notice via POST /system/update/rollback", async () => {
    const queryClient = createTestQueryClient();
    const onOpenForensics = vi.fn();
    const fetchSpy = vi.spyOn(globalThis, "fetch").mockResolvedValue(
      new Response(JSON.stringify({ ok: true, restarting: false }), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      }),
    );

    const data = makeVersionFixture({
      selfUpdate: {
        ...makeVersionFixture().selfUpdate,
        rolledBack: {
          failedVersion: "0.2.0",
          restoredVersion: "0.1.9",
          reason: "healthz 探活超时",
          databaseRestored: true,
          occurredAt: "2026-12-02T14:20:00Z",
        },
      },
    });

    render(
      <QueryClientProvider client={queryClient}>
        <AutoRollbackBanner data={data} onOpenForensics={onOpenForensics} />
      </QueryClientProvider>,
    );

    expect(screen.getByText("v0.2.0 启动异常，已自动回退至 v0.1.9")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "查看崩溃取证" }));
    expect(onOpenForensics).toHaveBeenCalledTimes(1);

    fireEvent.click(screen.getByRole("button", { name: "关闭提示" }));
    await waitFor(() => {
      expect(fetchSpy).toHaveBeenCalled();
    });
    const req = fetchSpy.mock.calls[0]?.[0] as Request;
    expect(req.url).toContain("/system/update/rollback");
    const reqBody = JSON.parse(await req.clone().text()) as { dismissNoticeOnly?: boolean };
    expect(reqBody.dismissNoticeOnly).toBe(true);
  });
});

describe("VersionUpdateCenter about modal", () => {
  it("renders channel selector, auto-rollback forensics with crashLogTail, and manual rollback target + SQLite backup toggle", async () => {
    writeStored(SEEN_VERSION_KEY, "0.1.9");
    writeStored(DISMISSED_UPDATE_KEY, "0.2.0");

    const responseFixture = makeVersionFixture({
      version: "0.1.9",
      updateChannel: "stable",
      updateCheckEnabled: true,
      updateAvailable: true,
      latestVersion: "0.2.0",
      selfUpdate: {
        supported: true,
        supervised: true,
        baseVersion: "0.1.0",
        runningVersion: "0.1.9",
        overrideActive: true,
        previousStableVersion: "0.1.8",
        phase: "idle",
        doneBytes: 0,
        totalBytes: 0,
        graceSec: 30,
        rolledBack: {
          failedVersion: "0.2.0",
          restoredVersion: "0.1.9",
          reason: "迁移 v12 索引冲突导致退出码 2",
          crashLogTail: "FATAL migrate: duplicate column name: channel_weight\nexit status 2",
          databaseRestored: true,
          occurredAt: "2026-12-02T14:25:00Z",
        },
        rollbackTargets: [
          {
            id: "previous_stable",
            version: "0.1.8",
            kind: "previous_stable",
            hasDatabaseBackup: true,
            backupFileName: "vernier-pre-0.1.9.db.bak",
            backupSizeBytes: 2 * 1024 * 1024,
            backupCreatedAt: "2026-12-01T10:00:00Z",
          },
          {
            id: "base",
            version: "0.1.0",
            kind: "base",
            hasDatabaseBackup: false,
          },
        ],
      },
    });

    const fetchSpy = vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
      const url =
        typeof input === "string"
          ? input
          : input instanceof URL
            ? input.toString()
            : input.url;
      if (url.includes("/system/version/preferences")) {
        return new Response(
          JSON.stringify({ ...responseFixture, updateChannel: "prerelease" }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      if (url.includes("/system/version")) {
        return new Response(JSON.stringify(responseFixture), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        });
      }
      return new Response(JSON.stringify({ ok: true, restarting: false }), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      });
    });

    const queryClient = createTestQueryClient();
    const onManualModalChange = vi.fn();

    render(
      <QueryClientProvider client={queryClient}>
        <VersionUpdateCenter
          manualModal="about"
          onManualModalChange={onManualModalChange}
        />
      </QueryClientProvider>,
    );

    // Wait for modal heading & version metadata
    expect(await screen.findByText("版本管理与故障回退")).toBeTruthy();
    expect(await screen.findByText("在线升级版")).toBeTruthy();
    expect(screen.getByText("看门狗守护中")).toBeTruthy();
    expect(screen.getByText("acme/vernier")).toBeTruthy();

    // Update channel selector displays stable option and switches to prerelease via PUT
    expect(screen.getByText("更新通道")).toBeTruthy();
    const channelButton = screen.getByRole("button", { name: /稳定版（仅正式发版）/ });
    expect(channelButton).toBeTruthy();
    fireEvent.click(channelButton);
    const prereleaseOpt = await screen.findByRole("option", {
      name: "测试/预发布版（含 beta / rc）",
    });
    fireEvent.click(prereleaseOpt);

    await waitFor(() => {
      const prefCall = fetchSpy.mock.calls.find(([input]) => {
        const u =
          typeof input === "string"
            ? input
            : input instanceof URL
              ? input.toString()
              : input.url;
        return u.includes("/system/version/preferences");
      });
      expect(prefCall).toBeTruthy();
    });

    // Auto-rollback forensics card + crashLogTail
    expect(screen.getByTestId("about-rollback-forensics")).toBeTruthy();
    expect(screen.getByText(/迁移 v12 索引冲突导致退出码 2/)).toBeTruthy();
    const crashPre = screen.getByTestId("crash-log-tail");
    expect(crashPre.textContent).toContain("duplicate column name: channel_weight");

    // Manual rollback target selector + SQLite backup toggle
    expect(screen.getByTestId("manual-rollback-section")).toBeTruthy();
    const rollbackTargetTrigger = screen.getByRole("button", {
      name: /上一稳定版 v0\.1\.8（推荐）/,
    });
    expect(rollbackTargetTrigger).toBeTruthy();
    expect(screen.getByText("同时恢复升级前的 SQLite 数据快照")).toBeTruthy();
    expect(screen.getByText(/vernier-pre-0\.1\.9\.db\.bak/)).toBeTruthy();
    expect(screen.getByText(/2\.0 MB/)).toBeTruthy();

    const dbSwitch = screen.getByRole("switch", {
      name: /同时恢复升级前的 SQLite 数据快照/,
    }) as HTMLInputElement;
    expect(dbSwitch.checked).toBe(false);
    fireEvent.click(dbSwitch);
    expect(dbSwitch.checked).toBe(true);
  });
});
