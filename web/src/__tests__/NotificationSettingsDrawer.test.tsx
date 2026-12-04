// @vitest-environment jsdom
import { beforeEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { NotificationSettingsDrawer } from "../components/shell/NotificationSettingsDrawer";
import { apiClient } from "../api/client";

if (typeof globalThis.CSS === "undefined") {
  // @ts-expect-error polyfill for JSDOM
  globalThis.CSS = {};
}
if (typeof globalThis.CSS.escape !== "function") {
  globalThis.CSS.escape = (val: string) => String(val).replace(/[^a-zA-Z0-9_-]/g, "\\$&");
}

describe("NotificationSettingsDrawer", () => {
  const getSpy = vi.spyOn(apiClient, "GET");
  const putSpy = vi.spyOn(apiClient, "PUT");
  const postSpy = vi.spyOn(apiClient, "POST");

  beforeEach(() => {
    const okResp = new Response(null, { status: 200 });
    getSpy.mockReset();
    putSpy.mockReset();
    postSpy.mockReset();

    getSpy.mockImplementation((async (path: string) => {
      if (path === "/notifications/serverchan-max") {
        return {
          data: {
            enabled: true,
            hasSendKey: true,
            sendKeyHint: "scx-99...cdef",
            sendKeySource: "env",
            uid: "99",
            baseUrl: "",
            resolvedBaseUrl: "https://99.max.ft07.com",
            tags: ["vernier", "prod"],
            notifyOnLow: true,
            notifyOnEmpty: true,
            notifyOnError: true,
            notifyOnRecovered: false,
            cooldownMinutes: 180,
            actionBaseUrl: "",
            lastPushedAt: "2026-12-04T01:10:00Z",
            lastPushId: "push_prev_1",
          },
          error: undefined,
          response: okResp,
        };
      }
      return { data: undefined, error: undefined, response: okResp };
    }) as typeof apiClient.GET);

    putSpy.mockImplementation((async (path: string, opts?: { body?: unknown }) => {
      if (path === "/notifications/serverchan-max") {
        const b = opts?.body as Record<string, unknown>;
        return {
          data: {
            enabled: Boolean(b?.enabled),
            hasSendKey: true,
            sendKeyHint: "scx-99...cdef",
            sendKeySource: "db",
            uid: "99",
            baseUrl: String(b?.baseUrl ?? ""),
            resolvedBaseUrl: String(b?.baseUrl ?? "") || "https://99.max.ft07.com",
            tags: (b?.tags as string[]) ?? [],
            notifyOnLow: Boolean(b?.notifyOnLow),
            notifyOnEmpty: Boolean(b?.notifyOnEmpty),
            notifyOnError: Boolean(b?.notifyOnError),
            notifyOnRecovered: Boolean(b?.notifyOnRecovered),
            cooldownMinutes: Number(b?.cooldownMinutes ?? 180),
            actionBaseUrl: String(b?.actionBaseUrl ?? ""),
          },
          error: undefined,
          response: okResp,
        };
      }
      return { data: undefined, error: undefined, response: okResp };
    }) as typeof apiClient.PUT);

    postSpy.mockImplementation((async (path: string) => {
      if (path === "/notifications/serverchan-max/test") {
        return {
          data: {
            ok: true,
            pushId: "push_new_99",
            messageId: "msg_new_99",
            requestId: "req_new_99",
            message: "测试推送已发送",
          },
          error: undefined,
          response: okResp,
        };
      }
      return { data: undefined, error: undefined, response: okResp };
    }) as typeof apiClient.POST);
  });

  const renderDrawer = () => {
    const qc = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });
    return render(
      <QueryClientProvider client={qc}>
        <NotificationSettingsDrawer isOpen onOpenChange={() => {}} />
      </QueryClientProvider>,
    );
  };

  it("displays env fallback badge, HTTPS warning when actionBaseUrl is empty, saves settings, and triggers test push", async () => {
    renderDrawer();

    expect(await screen.findByText(/环境变量 \(scx-99...cdef\)/)).toBeTruthy();
    expect(screen.getByText(/已识别 UID 99（默认通道 https:\/\/99\.max\.ft07\.com）/)).toBeTruthy();
    expect(screen.getByText(/未配置公网回调域名/)).toBeTruthy();
    expect(screen.getByText("push_prev_1")).toBeTruthy();

    const saveBtn = screen.getByRole("button", { name: "保存设置" });
    fireEvent.click(saveBtn);
    await waitFor(() => {
      expect(putSpy).toHaveBeenCalledWith(
        "/notifications/serverchan-max",
        expect.objectContaining({
          body: expect.objectContaining({
            enabled: true,
            cooldownMinutes: 180,
            tags: ["vernier", "prod"],
          }),
        }),
      );
    });

    const testBtn = screen.getByRole("button", { name: "发送测试推送" });
    fireEvent.click(testBtn);
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith("/notifications/serverchan-max/test");
    });
  });
});
