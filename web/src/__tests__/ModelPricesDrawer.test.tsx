import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { ModelPricesDrawer } from "../components/domain/ModelPricesDrawer";
import { apiClient } from "../api/client";

afterEach(() => {
  cleanup();
});

describe("ModelPricesDrawer", () => {
  const getSpy = vi.spyOn(apiClient, "GET");
  const putSpy = vi.spyOn(apiClient, "PUT");
  const postSpy = vi.spyOn(apiClient, "POST");

  beforeEach(() => {
    const okResp = new Response(null, { status: 200 });
    getSpy.mockReset();
    putSpy.mockReset();
    postSpy.mockReset();

    getSpy.mockImplementation((async (path: string) => {
      if (path === "/model-prices") {
        return {
          data: {
            items: [
              {
                id: "mp_1",
                modelPattern: "gpt-5.6-sol",
                vendor: "openai",
                inputPerMillion: 5,
                outputPerMillion: 30,
                cacheReadRatio: 0.1,
                cacheWriteRatio: 1.25,
                source: "manual",
                updatedAt: "2026-12-05T13:52:00Z",
              },
              {
                id: "mp_2",
                modelPattern: "gpt-6.2-sol",
                vendor: "openai",
                inputPerMillion: 2,
                outputPerMillion: 10,
                cacheReadRatio: 0.05,
                cacheWriteRatio: 1.25,
                source: "catalog",
                updatedAt: "2026-12-05T13:52:00Z",
              },
            ],
          },
          error: undefined,
          response: okResp,
        };
      }
      if (path === "/model-prices/sync-settings") {
        return {
          data: {
            catalogUrl: "https://cch-plus.com/pricing/v1/models.json",
            autoSyncEnabled: true,
            intervalMinutes: 360,
            catalogVersion: "5b8aa7b33c5cc1dd",
            syncedCount: 2368,
            lastSyncedAt: "2026-12-05T13:50:00Z",
            lastSyncStatus: "ok",
            lastSyncMessage: "已同步 2368 个模型单价",
          },
          error: undefined,
          response: okResp,
        };
      }
      return { data: undefined, error: undefined, response: okResp };
    }) as typeof apiClient.GET);

    putSpy.mockImplementation((async (path: string, opts?: { body?: unknown }) => {
      if (path === "/model-prices/sync-settings") {
        const b = opts?.body as Record<string, unknown>;
        return {
          data: {
            catalogUrl: String(b?.catalogUrl ?? ""),
            autoSyncEnabled: Boolean(b?.autoSyncEnabled),
            intervalMinutes: Number(b?.intervalMinutes ?? 360),
            lastSyncStatus: "ok",
          },
          error: undefined,
          response: okResp,
        };
      }
      return { data: undefined, error: undefined, response: okResp };
    }) as typeof apiClient.PUT);

    postSpy.mockImplementation((async (path: string) => {
      if (path === "/model-prices/sync") {
        return {
          data: {
            upsertedCount: 2368,
            removedCount: 0,
            skippedManualCount: 1,
            settings: {
              catalogUrl: "https://cch-plus.com/pricing/v1/models.json",
              autoSyncEnabled: true,
              intervalMinutes: 360,
              catalogVersion: "5b8aa7b33c5cc1dd",
              syncedCount: 2368,
              lastSyncedAt: "2026-12-05T14:00:00Z",
              lastSyncStatus: "ok",
              lastSyncMessage: "已同步 2368 个模型单价（保留 1 条手动覆盖）",
            },
          },
          error: undefined,
          response: okResp,
        };
      }
      return { data: undefined, error: undefined, response: okResp };
    }) as typeof apiClient.POST);
  });

  function renderDrawer() {
    const qc = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });
    return render(
      <QueryClientProvider client={qc}>
        <ModelPricesDrawer isOpen onOpenChange={() => {}} />
      </QueryClientProvider>,
    );
  }

  it("renders CCHP catalog sync status, source badges, search filter, and triggers sync", async () => {
    renderDrawer();

    await waitFor(() => {
      expect(screen.getByText("gpt-5.6-sol")).toBeTruthy();
      expect(screen.getByText("gpt-6.2-sol")).toBeTruthy();
    });

    expect(screen.getByText("已同步 (5b8aa7b3)")).toBeTruthy();
    expect(screen.getAllByText("手动覆盖").length).toBeGreaterThanOrEqual(2);
    expect(screen.getAllByText("目录同步").length).toBeGreaterThanOrEqual(2);
    expect(screen.getByText("×0.05 / ×1.25")).toBeTruthy();

    const searchInput = screen.getByPlaceholderText("输入模型名称关键字搜索...");
    fireEvent.change(searchInput, { target: { value: "6.2" } });

    expect(screen.queryByText("gpt-5.6-sol")).toBeNull();
    expect(screen.getByText("gpt-6.2-sol")).toBeTruthy();

    const urlInput = screen.getByDisplayValue("https://cch-plus.com/pricing/v1/models.json");
    fireEvent.change(urlInput, {
      target: { value: "https://beta.ggapi.cc/api/public/catalog/models" },
    });

    fireEvent.click(screen.getByRole("button", { name: "立即同步" }));

    await waitFor(() => {
      expect(putSpy).toHaveBeenCalledWith("/model-prices/sync-settings", {
        body: {
          catalogUrl: "https://beta.ggapi.cc/api/public/catalog/models",
          autoSyncEnabled: true,
          intervalMinutes: 360,
        },
      });
      expect(postSpy).toHaveBeenCalledWith("/model-prices/sync");
    });
  });
});
