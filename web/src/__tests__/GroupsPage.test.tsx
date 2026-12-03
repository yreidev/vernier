// @vitest-environment jsdom
import { afterEach, beforeAll, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { GroupsPage } from "../pages/GroupsPage";

beforeAll(() => {
  if (typeof globalThis.ResizeObserver === "undefined") {
    globalThis.ResizeObserver = class ResizeObserver {
      observe() {}
      unobserve() {}
      disconnect() {}
    };
  }
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

function build35Groups() {
  const items = [
    {
      id: "grp-std",
      slug: "claude-standard",
      name: "claude-standard",
      description: "Claude 标准分组",
      routingStrategy: "auto_cost",
      allowCrossProtocol: true,
      hedgeEnabled: false,
      firstContentTimeoutMs: 15000,
      maxSwitches: 3,
      outlierMaxEjectionPct: 10,
      stickyEnabled: true,
      modelAllowlist: [],
      fallbackGroupIds: [],
      modelFallbacks: {},
      contextFallbacks: {},
      queuePolicy: "block",
      queueMaxSize: 128,
      queueTimeoutMs: 2000,
      stickyWaitMs: 1500,
      effectiveKeyCount: 4,
      enabled: true,
      bindings: [{ upstreamId: "up-ggwk", modelRewrites: {} }],
      keyBindings: [],
      updatedAt: "2026-12-03T12:00:00Z",
    },
    {
      id: "grp-self",
      slug: "self-use",
      name: "自用",
      description: "个人高优分组",
      routingStrategy: "manual",
      allowCrossProtocol: true,
      hedgeEnabled: false,
      firstContentTimeoutMs: 15000,
      maxSwitches: 3,
      outlierMaxEjectionPct: 10,
      stickyEnabled: true,
      modelAllowlist: [],
      fallbackGroupIds: [],
      modelFallbacks: {},
      contextFallbacks: {},
      queuePolicy: "block",
      queueMaxSize: 128,
      queueTimeoutMs: 2000,
      stickyWaitMs: 1500,
      effectiveKeyCount: 1,
      enabled: true,
      bindings: [],
      keyBindings: [],
      updatedAt: "2026-12-03T12:00:00Z",
    },
  ];
  for (let i = 3; i <= 35; i++) {
    const slug = `group-extra-${String(i).padStart(2, "0")}`;
    items.push({
      id: `grp-${i}`,
      slug,
      name: slug,
      description: "",
      routingStrategy: i % 2 === 0 ? "auto_success" : "auto_cost",
      allowCrossProtocol: true,
      hedgeEnabled: false,
      firstContentTimeoutMs: 15000,
      maxSwitches: 3,
      outlierMaxEjectionPct: 10,
      stickyEnabled: true,
      modelAllowlist: [],
      fallbackGroupIds: [],
      modelFallbacks: {},
      contextFallbacks: {},
      queuePolicy: "block",
      queueMaxSize: 128,
      queueTimeoutMs: 2000,
      stickyWaitMs: 1500,
      effectiveKeyCount: 2,
      enabled: true,
      bindings: [],
      keyBindings: [],
      updatedAt: "2026-12-03T12:00:00Z",
    });
  }
  return items;
}

describe("GroupsPage Master-Detail & Two-Factor Cost UI", () => {
  it("renders 35 groups in searchable left rail without duplicate slugs or legacy cost fields", async () => {
    const groups = build35Groups();
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (url.includes("/api/admin/groups")) {
        return new Response(JSON.stringify({ items: groups }), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        });
      }
      if (url.includes("/api/admin/upstreams")) {
        return new Response(
          JSON.stringify({
            items: [
              {
                id: "up-ggwk",
                name: "ggwk1",
                protocol: "openai_chat",
                baseUrl: "https://relay.example.com",
                proxyUrl: "",
                authHeader: "",
                extraHeaders: {},
                costMultiplier: 0.5,
                defaultPriority: 100,
                defaultWeight: 100,
                supportedModels: ["claude-sonnet-4"],
                modelAliases: {},
                probeModel: "",
                enabled: true,
                keys: [
                  {
                    id: "uk-ggwk-1",
                    upstreamId: "up-ggwk",
                    name: "ggwk-逆向分组",
                    secretHint: "sk-***1234",
                    maxConcurrency: 5,
                    rpmLimit: 0,
                    tpmLimit: 0,
                    groupMultiplier: 2.6667,
                    effectiveCostMultiplier: 1.33335,
                    modelAllowlist: [],
                    groupIds: ["grp-self"],
                    upstreamGroup: "逆向",
                    enabled: true,
                    healthScore: 100,
                    tier: "healthy",
                    activeInflight: 0,
                    effectiveLimit: 5,
                    cooldownRemainingSec: 0,
                    outlierEjected: false,
                    blockedModels: [],
                    estTtftMs: 500,
                    estFailureRate: 0,
                    createdAt: "2026-12-03T12:00:00Z",
                  },
                ],
                createdAt: "2026-12-03T12:00:00Z",
                updatedAt: "2026-12-03T12:00:00Z",
              },
            ],
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      return new Response(JSON.stringify({ items: [] }), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      });
    });

    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });

    render(
      <QueryClientProvider client={queryClient}>
        <GroupsPage />
      </QueryClientProvider>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("groups-directory-sidebar")).toBeTruthy();
    });

    // No duplicate "claude-standard (claude-standard)" anywhere
    expect(screen.queryByText(/claude-standard \(claude-standard\)/)).toBeNull();
    // Legacy group/binding multiplier fields are removed
    expect(screen.queryByText("分组成本倍率")).toBeNull();
    expect(screen.queryByText("成本倍率覆盖")).toBeNull();

    expect(screen.getByText("35/35")).toBeTruthy();

    // Filter left directory by Chinese + slug query and switch to "自用"
    const searchInput = screen.getByPlaceholderText("搜索分组名称 / slug…");
    fireEvent.change(searchInput, { target: { value: "自用" } });

    await waitFor(() => {
      expect(screen.getByText("1/35")).toBeTruthy();
      expect(screen.getByTestId("group-nav-item-self-use")).toBeTruthy();
    });

    fireEvent.click(screen.getByTestId("group-nav-item-self-use"));

    await waitFor(() => {
      expect(screen.getByTestId("active-group-title").textContent).toBe("自用 (self-use)");
      expect(screen.getByText(/×1\.3334/)).toBeTruthy();
    });
  });
});
