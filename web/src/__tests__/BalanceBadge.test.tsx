// @vitest-environment jsdom
import { describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen } from "@testing-library/react";
import { BalanceBadge } from "../components/domain/BalanceBadge";

if (typeof globalThis.CSS === "undefined") {
  // @ts-expect-error polyfill for JSDOM
  globalThis.CSS = {};
}
if (typeof globalThis.CSS.escape !== "function") {
  globalThis.CSS.escape = (val: string) => String(val).replace(/[^a-zA-Z0-9_-]/g, "\\$&");
}

describe("BalanceBadge", () => {
  it("renders native USD/CNY amounts and unlimited status accurately", () => {
    const { rerender } = render(
      <BalanceBadge
        targetName="sub2-relay"
        snapshot={{
          status: "ok",
          source: "sub2api",
          scope: "account",
          amount: 12.34,
          currency: "USD",
          checkedAt: "2026-12-04T01:00:00Z",
          lastSuccessAt: "2026-12-04T01:00:00Z",
        }}
      />,
    );
    expect(screen.getByText("$12.34")).toBeTruthy();

    rerender(
      <BalanceBadge
        targetName="deepseek"
        snapshot={{
          status: "ok",
          source: "deepseek",
          scope: "account",
          amount: 48.5,
          currency: "CNY",
        }}
      />,
    );
    expect(screen.getByText("¥48.50")).toBeTruthy();

    rerender(
      <BalanceBadge
        targetName="newapi-relay"
        snapshot={{
          status: "unlimited",
          source: "new_api",
          scope: "key",
          unlimited: true,
        }}
      />,
    );
    expect(screen.getByText("不限额")).toBeTruthy();
  });

  it("retains stale balance display on error and opens CCH multi-window details", async () => {
    const onRefresh = vi.fn();
    render(
      <BalanceBadge
        targetName="cc2"
        onRefresh={onRefresh}
        snapshot={{
          status: "error",
          source: "cch",
          scope: "key",
          amount: 8.51,
          currency: "USD",
          used: 11.49,
          error: "HTTP 503 usage temporarily disabled",
          windows: [
            { name: "key:5h", used: 5, limit: 20, remaining: 15, unit: "USD" },
            { name: "key:total", used: 11.49, limit: 20, remaining: 8.51, unit: "USD" },
          ],
          checkedAt: "2026-12-04T01:05:00Z",
          lastSuccessAt: "2026-12-04T01:00:00Z",
        }}
      />,
    );

    expect(screen.getByText("异常 (旧 $8.51)")).toBeTruthy();

    const trigger = screen.getByRole("button", { name: /查看 cc2 余额详情/ });
    fireEvent.click(trigger);

    expect(await screen.findByText(/分窗口限额明细/)).toBeTruthy();
    expect(screen.getByText("key:5h")).toBeTruthy();
    expect(screen.getByText(/HTTP 503 usage temporarily disabled/)).toBeTruthy();

    const refreshBtn = screen.getByRole("button", { name: /立即刷新余额/ });
    fireEvent.click(refreshBtn);
    expect(onRefresh).toHaveBeenCalledTimes(1);
  });
});
