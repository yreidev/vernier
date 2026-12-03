// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { useState } from "react";
import { UnsavedChangesBar } from "../components/common/UnsavedChangesBar";
import { useUnsavedGuard } from "../lib/useUnsavedGuard";

if (typeof globalThis.CSS === "undefined") {
  (globalThis as unknown as { CSS: { escape: (v: string) => string } }).CSS = {
    escape: (v: string) => v.replace(/([^\w-])/g, "\\$1"),
  };
}

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

function GuardTestHarness({
  saveResult = true,
}: {
  saveResult?: boolean;
}) {
  const [tab, setTab] = useState("tab-a");
  const [dirty, setDirty] = useState(true);
  const [savedCount, setSavedCount] = useState(0);
  const [discardedCount, setDiscardedCount] = useState(0);

  const guard = useUnsavedGuard({
    isDirty: dirty,
    onSave: async () => {
      if (!saveResult) return false;
      setSavedCount((c) => c + 1);
      setDirty(false);
      return true;
    },
    onDiscard: () => {
      setDiscardedCount((c) => c + 1);
      setDirty(false);
    },
  });

  return (
    <div>
      <output data-testid="active-tab">{tab}</output>
      <output data-testid="saved-count">{savedCount}</output>
      <output data-testid="discarded-count">{discardedCount}</output>
      <button
        type="button"
        onClick={() => guard.confirmOrRun(() => setTab("tab-b"))}
      >
        切换到分组 B
      </button>
      <UnsavedChangesBar
        isDirty={dirty}
        onDiscard={() => {
          setDiscardedCount((c) => c + 1);
          setDirty(false);
        }}
        onSave={() => {
          setSavedCount((c) => c + 1);
          setDirty(false);
        }}
      />
      {guard.guardDialog}
    </div>
  );
}

describe("UnsavedChangesBar and useUnsavedGuard", () => {
  it("shows floating bar when dirty and triggers discard and save callbacks", () => {
    const onSave = vi.fn();
    const onDiscard = vi.fn();

    const { rerender } = render(
      <UnsavedChangesBar isDirty={false} onSave={onSave} onDiscard={onDiscard} />,
    );
    expect(screen.queryByTestId("unsaved-changes-bar")).toBeNull();

    rerender(
      <UnsavedChangesBar isDirty onSave={onSave} onDiscard={onDiscard} />,
    );
    expect(screen.getByTestId("unsaved-changes-bar")).toBeTruthy();
    expect(screen.getByText("当前页面有未保存的配置更改")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "放弃修改" }));
    expect(onDiscard).toHaveBeenCalledTimes(1);

    fireEvent.click(screen.getByRole("button", { name: "保存更改" }));
    expect(onSave).toHaveBeenCalledTimes(1);
  });

  it("renders inline drawer bar variant when dirty", () => {
    const onSave = vi.fn();
    const onDiscard = vi.fn();

    render(
      <UnsavedChangesBar
        variant="inline"
        isDirty
        message="抽屉存在未保存修改"
        onSave={onSave}
        onDiscard={onDiscard}
      />,
    );

    expect(screen.getByText("抽屉存在未保存修改")).toBeTruthy();
    expect(screen.getByRole("button", { name: "保存更改" })).toBeTruthy();
  });

  it("blocks in-page tab switch and supports continue, discard-and-leave, and save-and-leave", async () => {
    render(<GuardTestHarness />);

    // Attempt switching to tab-b while dirty -> AlertDialog appears
    fireEvent.click(screen.getByRole("button", { name: "切换到分组 B" }));

    expect(await screen.findByText("有未保存的配置更改")).toBeTruthy();
    expect(screen.getByTestId("active-tab").textContent).toBe("tab-a");

    // Click "继续编辑" -> stays on tab-a
    fireEvent.click(screen.getByRole("button", { name: "继续编辑" }));
    expect(screen.getByTestId("active-tab").textContent).toBe("tab-a");

    // Attempt again and click "放弃并离开" -> discards and switches to tab-b
    fireEvent.click(screen.getByRole("button", { name: "切换到分组 B" }));
    expect(await screen.findByText("有未保存的配置更改")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "放弃并离开" }));

    await waitFor(() => {
      expect(screen.getByTestId("active-tab").textContent).toBe("tab-b");
    });
    expect(screen.getByTestId("discarded-count").textContent).toBe("1");
  });

  it("saves and proceeds when clicking save-and-leave", async () => {
    render(<GuardTestHarness saveResult />);

    fireEvent.click(screen.getByRole("button", { name: "切换到分组 B" }));
    expect(await screen.findByText("有未保存的配置更改")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "保存并离开" }));

    await waitFor(() => {
      expect(screen.getByTestId("active-tab").textContent).toBe("tab-b");
    });
    expect(screen.getByTestId("saved-count").textContent).toBe("1");
  });
});
