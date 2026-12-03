// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { AuthGuard, AuthProvider } from "../lib/auth";
import { ThemeProvider } from "../lib/theme";
import { LoginPage } from "../pages/LoginPage";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

function createTestQueryClient() {
  return new QueryClient({
    defaultOptions: {
      queries: { retry: false },
      mutations: { retry: false },
    },
  });
}

describe("AuthGuard and LoginPage", () => {
  it("redirects unauthenticated user to /login", async () => {
    vi.spyOn(globalThis, "fetch").mockResolvedValue(
      new Response(JSON.stringify({ authenticated: false, version: "1.0.0" }), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      }),
    );

    const onRedirectToLogin = vi.fn();
    const queryClient = createTestQueryClient();

    render(
      <QueryClientProvider client={queryClient}>
        <AuthProvider>
          <AuthGuard onRedirectToLogin={onRedirectToLogin}>
            <div data-testid="protected-content">Secret Dashboard</div>
          </AuthGuard>
        </AuthProvider>
      </QueryClientProvider>,
    );

    await waitFor(() => {
      expect(onRedirectToLogin).toHaveBeenCalledTimes(1);
    });
    expect(screen.queryByTestId("protected-content")).toBeNull();
  });

  it("renders protected children when session is authenticated", async () => {
    vi.spyOn(globalThis, "fetch").mockResolvedValue(
      new Response(JSON.stringify({ authenticated: true, version: "1.0.0" }), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      }),
    );

    const onRedirectToLogin = vi.fn();
    const queryClient = createTestQueryClient();

    render(
      <QueryClientProvider client={queryClient}>
        <AuthProvider>
          <AuthGuard onRedirectToLogin={onRedirectToLogin}>
            <div data-testid="protected-content">Secret Dashboard</div>
          </AuthGuard>
        </AuthProvider>
      </QueryClientProvider>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("protected-content")).toBeTruthy();
    });
    expect(onRedirectToLogin).not.toHaveBeenCalled();
  });

  it("shows error alert on 401 and calls onLoginSuccess on valid password", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (url.includes("/auth/status")) {
        return new Response(
          JSON.stringify({ authenticated: false, version: "1.0.0" }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      if (url.includes("/auth/login")) {
        let bodyText = "";
        if (typeof init?.body === "string") {
          bodyText = init.body;
        } else if (input instanceof Request) {
          bodyText = await input.clone().text();
        }
        const parsed = JSON.parse(bodyText || "{}") as { password?: string };
        if (parsed.password === "correct-pass") {
          return new Response(
            JSON.stringify({ authenticated: true, version: "1.0.0" }),
            { status: 200, headers: { "Content-Type": "application/json" } },
          );
        }
        return new Response(
          JSON.stringify({ code: "unauthorized", message: "Invalid password" }),
          { status: 401, headers: { "Content-Type": "application/json" } },
        );
      }
      return new Response("{}", { status: 404 });
    });

    const onLoginSuccess = vi.fn();
    const queryClient = createTestQueryClient();

    render(
      <QueryClientProvider client={queryClient}>
        <ThemeProvider>
          <AuthProvider>
            <LoginPage onLoginSuccess={onLoginSuccess} />
          </AuthProvider>
        </ThemeProvider>
      </QueryClientProvider>,
    );

    const input = await screen.findByPlaceholderText("请输入 Admin Password");
    const submitBtn = screen.getByRole("button", { name: "登录控制台" });

    // Wrong password -> 401 alert
    fireEvent.change(input, { target: { value: "wrong-pass" } });
    fireEvent.click(submitBtn);

    await waitFor(() => {
      expect(screen.getByText("管理员密码不正确，请重新输入")).toBeTruthy();
    });
    expect(onLoginSuccess).not.toHaveBeenCalled();

    // Correct password -> success redirect
    fireEvent.change(input, { target: { value: "correct-pass" } });
    fireEvent.click(submitBtn);

    await waitFor(() => {
      expect(onLoginSuccess).toHaveBeenCalled();
    });
  });
});
