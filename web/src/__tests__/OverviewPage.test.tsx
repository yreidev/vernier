import { afterEach, describe, expect, it, vi, beforeEach } from "vitest";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { OverviewPage } from "../pages/OverviewPage";
import { apiClient } from "../api/client";

describe("OverviewPage empty window and populated KPI display", () => {
  const getSpy = vi.spyOn(apiClient, "GET");

  beforeEach(() => {
    getSpy.mockReset();
  });

  afterEach(() => {
    cleanup();
  });

  it("renders neutral placeholders instead of false 100% error alarm when totalRequests is 0", async () => {
    const okResp = new Response(null, { status: 200 });
    getSpy.mockResolvedValue({
      data: {
        windowMinutes: 60,
        totalRequests: 0,
        successRate: 0,
        activeInflight: 0,
        queuedRequests: 0,
        clusterMode: "redis",
        redisHealthy: true,
        ttftP50Ms: 0,
        ttftP95Ms: 0,
        avgTps: 0,
        cacheHitRate: 0,
        hedgeRate: 0,
        hedgeWinRate: 0,
        retryBudgetActiveRatio: 0,
        series: [],
        keyMatrix: [],
      },
      error: undefined,
      response: okResp,
    } as never);

    const qc = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });

    render(
      <QueryClientProvider client={qc}>
        <OverviewPage onNavigate={() => {}} />
      </QueryClientProvider>,
    );

    await waitFor(() => {
      expect(screen.getByText("暂无请求")).toBeTruthy();
      expect(screen.getByText("P95 —")).toBeTruthy();
      expect(screen.getByText("对冲胜率 —")).toBeTruthy();
    });

    expect(screen.queryByText(/错误 100\.0%/)).toBeNull();
  });
});
