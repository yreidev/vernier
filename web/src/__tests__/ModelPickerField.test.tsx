// @vitest-environment jsdom
import { afterEach, beforeAll, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { useState } from "react";
import { ModelPickerField } from "../components/domain/ModelPickerField";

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

const SAMPLE_MODELS = [
  "claude-sonnet-4-20250514",
  "claude-3-5-haiku-latest",
  "gpt-4o",
  "o3-mini",
  "gemini-2.5-pro",
  "deepseek-chat",
];

function PickerTestHarness({
  initialValue = ["claude-sonnet-4-20250514"],
  initialExclusions = [] as string[],
  withExclusions = true,
  withFetch = false,
}: {
  initialValue?: string[];
  initialExclusions?: string[];
  withExclusions?: boolean;
  withFetch?: boolean;
}) {
  const [selected, setSelected] = useState<string[]>(initialValue);
  const [exclusions, setExclusions] = useState<string[]>(initialExclusions);

  return (
    <div>
      <ModelPickerField
        label="允许模型"
        value={selected}
        onChange={setSelected}
        availableModels={SAMPLE_MODELS}
        exclusions={withExclusions ? exclusions : undefined}
        onExclusionsChange={withExclusions ? setExclusions : undefined}
        fetchSource={withFetch ? { upstreamId: "up-1" } : undefined}
        emptySelectionText="留空表示继承所属渠道模型"
      />
      <output data-testid="selected-output">{selected.join(",")}</output>
      <output data-testid="exclusions-output">{exclusions.join(",")}</output>
    </div>
  );
}

describe("ModelPickerField", () => {
  it("supports keyword filtering, vendor quick filters, select filtered, and deselect filtered", () => {
    render(<PickerTestHarness initialValue={[]} withExclusions={false} />);

    expect(screen.getByText("已选 0 / 共 6")).toBeTruthy();
    expect(screen.getByText("留空表示继承所属渠道模型")).toBeTruthy();

    // Filter by Claude vendor button
    fireEvent.click(screen.getByRole("button", { name: "Claude" }));
    expect(screen.getByRole("button", { name: "全选当前筛选 (2)" })).toBeTruthy();

    // Select all currently filtered Claude models
    fireEvent.click(screen.getByRole("button", { name: "全选当前筛选 (2)" }));
    expect(screen.getByTestId("selected-output").textContent).toBe(
      "claude-3-5-haiku-latest,claude-sonnet-4-20250514",
    );
    expect(screen.getByText("已选 2 / 共 6")).toBeTruthy();

    // Switch back to All and filter by keyword "o3"
    fireEvent.click(screen.getByRole("button", { name: "全部" }));
    const searchInput = screen.getByPlaceholderText("按模型名称关键词实时筛选…");
    fireEvent.change(searchInput, { target: { value: "o3" } });
    expect(screen.getByRole("button", { name: "全选当前筛选 (1)" })).toBeTruthy();

    // Select filtered o3-mini (preserving previously selected Claude models)
    fireEvent.click(screen.getByRole("button", { name: "全选当前筛选 (1)" }));
    expect(screen.getByTestId("selected-output").textContent).toBe(
      "claude-3-5-haiku-latest,claude-sonnet-4-20250514,o3-mini",
    );

    // Deselect currently filtered ("o3-mini") while keeping Claude models intact
    fireEvent.click(screen.getByRole("button", { name: "取消当前筛选" }));
    expect(screen.getByTestId("selected-output").textContent).toBe(
      "claude-3-5-haiku-latest,claude-sonnet-4-20250514",
    );
  });

  it("records unchecked models into exclusions memory and allows restoring them", () => {
    render(
      <PickerTestHarness
        initialValue={["claude-sonnet-4-20250514", "gpt-4o"]}
        initialExclusions={[]}
        withExclusions
      />,
    );

    // Uncheck gpt-4o via candidate checkbox
    const gptCheckbox = screen.getByRole("checkbox", { name: /gpt-4o/ });
    fireEvent.click(gptCheckbox);

    expect(screen.getByTestId("selected-output").textContent).toBe(
      "claude-sonnet-4-20250514",
    );
    expect(screen.getByTestId("exclusions-output").textContent).toBe("gpt-4o");
    expect(screen.getByTestId("model-sync-exclusions-panel")).toBeTruthy();

    // Filter to claude and deselect filtered -> adds claude-sonnet-4-20250514 to exclusions
    fireEvent.click(screen.getByRole("button", { name: "Claude" }));
    fireEvent.click(screen.getByRole("button", { name: "取消当前筛选" }));
    expect(screen.getByTestId("selected-output").textContent).toBe("");
    expect(screen.getByTestId("exclusions-output").textContent).toContain("gpt-4o");
    expect(screen.getByTestId("exclusions-output").textContent).toContain(
      "claude-sonnet-4-20250514",
    );

    // Restore gpt-4o from exclusions panel
    fireEvent.click(screen.getByRole("button", { name: "恢复同步模型 gpt-4o" }));
    expect(screen.getByTestId("selected-output").textContent).toBe("gpt-4o");
    expect(screen.getByTestId("exclusions-output").textContent).not.toContain("gpt-4o");
  });

  it("merges upstream fetched models into candidates without overwriting existing selection and supports wildcard input", async () => {
    vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(
      new Response(
        JSON.stringify({
          models: ["claude-opus-4-1", "gpt-4o"],
          source: "upstream",
        }),
        { status: 200, headers: { "Content-Type": "application/json" } },
      ),
    );

    render(
      <PickerTestHarness
        initialValue={["claude-sonnet-4-20250514"]}
        withExclusions={false}
        withFetch
      />,
    );

    fireEvent.click(screen.getByRole("button", { name: "从上游获取模型" }));

    await waitFor(() => {
      expect(
        screen.getByText("已获取 2 个上游模型，请勾选需要的模型"),
      ).toBeTruthy();
    });

    // Existing selection is preserved untouched, candidate count increased from 6 to 7
    expect(screen.getByTestId("selected-output").textContent).toBe(
      "claude-sonnet-4-20250514",
    );
    expect(screen.getByText("已选 1 / 共 7")).toBeTruthy();

    // Add custom wildcard via Enter key
    const manualInput = screen.getByPlaceholderText(
      "输入自定义模型名或 claude-sonnet-* 通配规则，按回车添加",
    );
    fireEvent.change(manualInput, { target: { value: "claude-sonnet-*" } });
    fireEvent.keyDown(manualInput, { key: "Enter", code: "Enter" });

    expect(screen.getByTestId("selected-output").textContent).toBe(
      "claude-sonnet-4-20250514,claude-sonnet-*",
    );
  });
});
