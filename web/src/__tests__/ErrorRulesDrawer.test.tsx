import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { ErrorRulesDrawer } from "../components/domain/ErrorRulesDrawer";
import { apiClient } from "../api/client";

afterEach(() => {
  cleanup();
});

describe("ErrorRulesDrawer priority ordering", () => {
  const getSpy = vi.spyOn(apiClient, "GET");

  beforeEach(() => {
    const okResp = new Response(null, { status: 200 });
    getSpy.mockReset();

    getSpy.mockImplementation((async (path: string) => {
      if (path === "/error-rules") {
        return {
          data: {
            items: [
              {
                id: "er_low",
                name: "低优规则",
                priority: 50,
                enabled: true,
                scopeProtocol: "",
                scopeUpstreamId: "",
                statusCodes: [500],
                keywordPattern: "overloaded",
                action: "retry_switch",
                overrideStatusCode: 0,
                cooldownSeconds: 0,
                updatedAt: "2026-12-06T01:00:00Z",
              },
              {
                id: "er_high",
                name: "内容安全风控原样透传",
                priority: 200,
                enabled: true,
                scopeProtocol: "",
                scopeUpstreamId: "",
                statusCodes: [400],
                keywordPattern: "content_policy_violation",
                action: "passthrough_stop",
                overrideStatusCode: 0,
                cooldownSeconds: 0,
                updatedAt: "2026-12-06T01:00:00Z",
              },
              {
                id: "er_mid",
                name: "上下文超限触发大窗口兜底",
                priority: 190,
                enabled: true,
                scopeProtocol: "",
                scopeUpstreamId: "",
                statusCodes: [400],
                keywordPattern: "context_length_exceeded",
                action: "context_exceeded",
                overrideStatusCode: 0,
                cooldownSeconds: 0,
                updatedAt: "2026-12-06T01:00:00Z",
              },
            ],
          },
          error: undefined,
          response: okResp,
        };
      }
      return { data: undefined, error: undefined, response: okResp };
    }) as never);
  });

  it("labels priority descending and renders rules sorted by priority DESC", async () => {
    const qc = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });

    render(
      <QueryClientProvider client={qc}>
        <ErrorRulesDrawer isOpen onOpenChange={() => {}} upstreams={[]} />
      </QueryClientProvider>,
    );

    expect(screen.getByText("优先级（越大越优先）")).toBeTruthy();
    expect(screen.queryByText(/越小越优先/)).toBeNull();

    const table = await waitFor(() =>
      within(screen.getByLabelText("错误治理规则列表")),
    );
    await waitFor(() => {
      const badges = table
        .getAllByText(/^P\d+$/)
        .map((el) => el.textContent?.trim());
      expect(badges).toEqual(["P200", "P190", "P50"]);
    });

    fireEvent.click(screen.getByRole("button", { name: "内容审查原样透传" }));
    await waitFor(() => {
      expect(screen.getByDisplayValue("200")).toBeTruthy();
    });
  });
});
