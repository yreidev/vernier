// @vitest-environment jsdom
import { afterEach, beforeAll, describe, expect, it } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { useState } from "react";
import type { RouteGroupView } from "../api/client";
import { GroupMultiSelectField } from "../components/domain/GroupMultiSelectField";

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
});

function buildMockGroups(count: number): RouteGroupView[] {
  const list: RouteGroupView[] = [
    {
      id: "grp-std",
      slug: "claude-standard",
      name: "claude-standard",
      description: "",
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
      bindings: [],
      keyBindings: [],
      updatedAt: "2026-12-03T12:00:00Z",
    },
    {
      id: "grp-self",
      slug: "self-use",
      name: "自用",
      description: "",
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
      effectiveKeyCount: 2,
      enabled: true,
      bindings: [],
      keyBindings: [],
      updatedAt: "2026-12-03T12:00:00Z",
    },
  ];
  for (let i = list.length + 1; i <= count; i++) {
    const slug = i === 3 ? "grok-heavy" : `pool-tier-${String(i).padStart(2, "0")}`;
    list.push({
      id: `grp-${i}`,
      slug,
      name: slug,
      description: "",
      routingStrategy: i % 3 === 0 ? "manual" : "auto_cost",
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
      effectiveKeyCount: i % 5,
      enabled: true,
      bindings: [],
      keyBindings: [],
      updatedAt: "2026-12-03T12:00:00Z",
    });
  }
  return list;
}

function Harness({ groups }: { groups: RouteGroupView[] }) {
  const [selected, setSelected] = useState<string[]>([]);
  return (
    <GroupMultiSelectField
      groups={groups}
      value={selected}
      onChange={setSelected}
      label="所属路由分组"
      emptySelectionText="跟随渠道"
      clearButtonLabel="清空选择"
    />
  );
}

describe("GroupMultiSelectField scalable multi-group selector", () => {
  it("renders 35 groups in a scrollable searchable container and supports select/clear", async () => {
    const groups = buildMockGroups(35);
    render(<Harness groups={groups} />);

    expect(screen.getByTestId("group-multi-select-count").textContent).toBe(
      "跟随渠道 · 共 35 个分组",
    );
    expect(screen.queryByText("claude-standard (claude-standard)")).toBeNull();

    const searchInput = screen.getByPlaceholderText("按分组名称或标识实时筛选…");
    expect(searchInput).toBeTruthy();

    fireEvent.change(searchInput, { target: { value: "grok-heavy" } });
    await waitFor(() => {
      const list = screen.getByTestId("group-multi-select-list");
      expect(list.textContent).toContain("grok-heavy");
      expect(list.textContent).not.toContain("pool-tier-15");
    });

    fireEvent.click(screen.getByRole("checkbox", { name: /grok-heavy/ }));
    expect(screen.getByTestId("group-multi-select-count").textContent).toBe(
      "已选 1 / 共 35 个分组",
    );

    fireEvent.click(screen.getByRole("button", { name: "清空选择" }));
    expect(screen.getByTestId("group-multi-select-count").textContent).toBe(
      "跟随渠道 · 共 35 个分组",
    );
  });
});
