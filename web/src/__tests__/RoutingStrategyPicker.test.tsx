import { afterEach, beforeAll, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { useState } from "react";
import { RoutingStrategyPicker } from "../components/domain/RoutingStrategyPicker";
import { GroupsPage } from "../pages/GroupsPage";
import type { RoutingStrategy } from "../api/client";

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

function ControlledPickerHarness({ initial = "auto_cost" as RoutingStrategy }) {
  const [strategy, setStrategy] = useState<RoutingStrategy>(initial);
  return (
    <div>
      <RoutingStrategyPicker value={strategy} onChange={setStrategy} />
      <output data-testid="selected-strategy">{strategy}</output>
    </div>
  );
}

describe("RoutingStrategyPicker dual-column strategy selector", () => {
  it("renders auto (default) 3 subcards and manual panel with exact visual states", () => {
    render(<ControlledPickerHarness initial="auto_cost" />);

    expect(screen.getByText("自动")).toBeTruthy();
    expect(screen.getByText("默认")).toBeTruthy();
    expect(screen.getByText("价格优先")).toBeTruthy();
    expect(screen.getByText("推荐")).toBeTruthy();
    expect(screen.getByText("成功率优先")).toBeTruthy();
    expect(screen.getByText("首字速度优先")).toBeTruthy();
    expect(screen.getByText("手动")).toBeTruthy();
    expect(screen.getByText("优先级数值越大越先调度")).toBeTruthy();

    const costCard = screen.getByRole("radio", { name: /价格优先/ });
    const manualCard = screen.getByRole("radio", { name: /手动/ });
    expect(costCard.getAttribute("aria-checked")).toBe("true");
    expect(manualCard.getAttribute("aria-checked")).toBe("false");
    expect(screen.getByTestId("strategy-panel-auto").getAttribute("data-active")).toBe(
      "true",
    );

    // Switch to auto_speed
    fireEvent.click(screen.getByRole("radio", { name: /首字速度优先/ }));
    expect(screen.getByTestId("selected-strategy").textContent).toBe("auto_speed");
    expect(
      screen.getByRole("radio", { name: /首字速度优先/ }).getAttribute("aria-checked"),
    ).toBe("true");

    // Switch to manual
    fireEvent.click(manualCard);
    expect(screen.getByTestId("selected-strategy").textContent).toBe("manual");
    expect(manualCard.getAttribute("aria-checked")).toBe("true");
    expect(screen.getByTestId("strategy-panel-auto").getAttribute("data-active")).toBe(
      "false",
    );

    // Switch back to auto_success
    fireEvent.click(screen.getByRole("radio", { name: /成功率优先/ }));
    expect(screen.getByTestId("selected-strategy").textContent).toBe("auto_success");
    expect(screen.getByTestId("strategy-panel-auto").getAttribute("data-active")).toBe(
      "true",
    );
  });

  it("synchronizes auto/manual strategy switch with upstream binding priority & weight fields", async () => {
    const fetchMock = vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (url.includes("/api/admin/groups")) {
        return new Response(
          JSON.stringify({
            items: [
              {
                id: "grp-1",
                slug: "default",
                name: "默认分组",
                description: "生产默认调度分组",
                routingStrategy: "auto_cost",
                allowCrossProtocol: true,
                hedgeEnabled: false,
                firstContentTimeoutMs: 15000,
                maxSwitches: 3,
                outlierMaxEjectionPct: 10,
                stickyEnabled: true,
                enabled: true,
                bindings: [
                  {
                    upstreamId: "up-1",
                    priorityOverride: 10,
                    weightOverride: 80,
                    modelRewrites: {},
                  },
                ],
                updatedAt: "2026-12-02T09:00:00Z",
              },
            ],
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      if (url.includes("/api/admin/upstreams")) {
        return new Response(
          JSON.stringify({
            items: [
              {
                id: "up-1",
                name: "Anthropic Official",
                protocol: "anthropic",
                baseUrl: "https://api.anthropic.com",
                proxyUrl: "",
                authHeader: "",
                extraHeaders: {},
                costMultiplier: 1.0,
                defaultPriority: 100,
                defaultWeight: 100,
                supportedModels: ["claude-sonnet-4-20250514"],
                modelAliases: {},
                probeModel: "",
                enabled: true,
                keys: [],
                createdAt: "2026-12-02T09:00:00Z",
                updatedAt: "2026-12-02T09:00:00Z",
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
      expect(screen.getByTestId("strategy-binding-linkage-banner")).toBeTruthy();
    });

    // Under auto_cost: priority & weight dimmed and ignored
    expect(screen.getByText("当前自动策略下忽略静态优先级与权重")).toBeTruthy();
    expect(
      screen.getByTestId("binding-priority-field-0").getAttribute("data-dimmed"),
    ).toBe("true");
    expect(
      screen.getByTestId("binding-weight-field-0").getAttribute("data-dimmed"),
    ).toBe("true");

    // Click Manual card -> linkage immediately restores active editable priority & weight
    fireEvent.click(screen.getByTestId("strategy-panel-manual"));

    expect(screen.getByText("当前手动策略已启用静态优先级与权重")).toBeTruthy();
    expect(
      screen.getByText(/系统将按优先级数值降序（数值越大越先调度）依次尝试各上游/),
    ).toBeTruthy();
    expect(screen.queryByText(/优先级数字升序/)).toBeNull();
    expect(
      screen.getByTestId("binding-priority-field-0").getAttribute("data-dimmed"),
    ).toBe("false");
    expect(
      screen.getByTestId("binding-weight-field-0").getAttribute("data-dimmed"),
    ).toBe("false");

    expect(fetchMock).toHaveBeenCalled();
  });
});
