import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { NotificationSettingsDrawer } from "../components/shell/NotificationSettingsDrawer";
import { apiClient } from "../api/client";

afterEach(() => {
  cleanup();
});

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

  it("toggles switches by clicking Switch.Control track directly inside Switch.Content (HeroUI v3.2)", async () => {
    const okResp = new Response(null, { status: 200 });
    getSpy.mockImplementation((async (path: string) => {
      if (path === "/notifications/serverchan-max") {
        return {
          data: {
            enabled: false,
            hasSendKey: true,
            sendKeyHint: "scx-10...zBPe",
            sendKeySource: "db",
            uid: "10406",
            baseUrl: "",
            resolvedBaseUrl: "https://10406.max.ft07.com",
            tags: [],
            notifyOnLow: true,
            notifyOnEmpty: true,
            notifyOnError: false,
            notifyOnRecovered: true,
            cooldownMinutes: 360,
            actionBaseUrl: "",
          },
          error: undefined,
          response: okResp,
        };
      }
      return { data: undefined, error: undefined, response: okResp };
    }) as typeof apiClient.GET);

    renderDrawer();

    const pressControl = (el: Element) => {
      fireEvent.pointerDown(el, {
        button: 0,
        pointerId: 1,
        pointerType: "mouse",
        width: 1,
        height: 1,
      });
      fireEvent.mouseDown(el, { button: 0, detail: 1 });
      fireEvent.pointerUp(el, {
        button: 0,
        pointerId: 1,
        pointerType: "mouse",
        width: 1,
        height: 1,
      });
      fireEvent.mouseUp(el, { button: 0, detail: 1 });
      fireEvent.click(el, { button: 0, detail: 1 });
    };

    const enableSwitch = (await screen.findByRole("switch", {
      name: /启用 Server酱 Max 推送/,
    })) as HTMLInputElement;
    expect(enableSwitch.checked).toBe(false);

    const enableControl = enableSwitch
      .closest('[data-slot="switch"]')
      ?.querySelector('[data-slot="switch-content"] [data-slot="switch-control"]');
    expect(enableControl).toBeTruthy();
    // Clicking the visual track span (inside Switch.Content label) must toggle the input.
    pressControl(enableControl!);
    expect(enableSwitch.checked).toBe(true);

    const errSwitch = screen.getByRole("switch", {
      name: /余额查询连续异常/,
    }) as HTMLInputElement;
    expect(errSwitch.checked).toBe(false);
    const errControl = errSwitch
      .closest('[data-slot="switch"]')
      ?.querySelector('[data-slot="switch-content"] [data-slot="switch-control"]');
    expect(errControl).toBeTruthy();
    pressControl(errControl!);
    expect(errSwitch.checked).toBe(true);

    fireEvent.click(screen.getByRole("button", { name: "保存设置" }));
    await waitFor(() => {
      expect(putSpy).toHaveBeenCalledWith(
        "/notifications/serverchan-max",
        expect.objectContaining({
          body: expect.objectContaining({
            enabled: true,
            notifyOnError: true,
          }),
        }),
      );
    });
  });
});
