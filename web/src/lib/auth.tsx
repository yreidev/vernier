import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  type ReactNode,
} from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Spinner } from "@heroui/react";
import {
  apiClient,
  registerUnauthorizedHandler,
  unwrapData,
  unwrapVoid,
  type AuthStatusResponse,
} from "../api/client";

export const AUTH_QUERY_KEY = ["admin-auth-status"] as const;

export interface AuthContextValue {
  authenticated: boolean;
  version: string;
  isLoading: boolean;
  isLoggingIn: boolean;
  isLoggingOut: boolean;
  login: (password: string) => Promise<AuthStatusResponse>;
  logout: () => Promise<void>;
  refreshStatus: () => Promise<void>;
}

const AuthContext = createContext<AuthContextValue | null>(null);

export function AuthProvider({
  children,
  onUnauthorized,
}: {
  children: ReactNode;
  onUnauthorized?: () => void;
}) {
  const queryClient = useQueryClient();

  const statusQuery = useQuery({
    queryKey: AUTH_QUERY_KEY,
    queryFn: async () => {
      const res = await apiClient.GET("/auth/status");
      if (res.response.status === 401) {
        return { authenticated: false, version: "" } satisfies AuthStatusResponse;
      }
      return unwrapData(res);
    },
    retry: false,
    staleTime: 15_000,
    refetchOnWindowFocus: false,
  });

  useEffect(() => {
    registerUnauthorizedHandler(() => {
      queryClient.setQueryData<AuthStatusResponse>(AUTH_QUERY_KEY, (prev) => ({
        authenticated: false,
        version: prev?.version ?? "",
      }));
      queryClient.removeQueries({
        predicate: (q) => q.queryKey[0] !== AUTH_QUERY_KEY[0],
      });
      onUnauthorized?.();
    });
    return () => registerUnauthorizedHandler(null);
  }, [queryClient, onUnauthorized]);

  const loginMutation = useMutation({
    mutationFn: async (password: string) => {
      const res = await apiClient.POST("/auth/login", {
        body: { password },
      });
      return unwrapData(res);
    },
    onSuccess: (data) => {
      queryClient.setQueryData<AuthStatusResponse>(AUTH_QUERY_KEY, data);
    },
  });

  const logoutMutation = useMutation({
    mutationFn: async () => {
      const res = await apiClient.POST("/auth/logout");
      unwrapVoid(res);
    },
    onSettled: () => {
      queryClient.clear();
      queryClient.setQueryData<AuthStatusResponse>(AUTH_QUERY_KEY, {
        authenticated: false,
        version: statusQuery.data?.version ?? "",
      });
    },
  });

  const login = useCallback(
    async (password: string) => loginMutation.mutateAsync(password),
    [loginMutation],
  );

  const logout = useCallback(async () => {
    await logoutMutation.mutateAsync();
  }, [logoutMutation]);

  const refreshStatus = useCallback(async () => {
    await queryClient.invalidateQueries({ queryKey: AUTH_QUERY_KEY });
  }, [queryClient]);

  const value = useMemo<AuthContextValue>(
    () => ({
      authenticated: Boolean(statusQuery.data?.authenticated),
      version: statusQuery.data?.version ?? "",
      isLoading: statusQuery.isPending,
      isLoggingIn: loginMutation.isPending,
      isLoggingOut: logoutMutation.isPending,
      login,
      logout,
      refreshStatus,
    }),
    [
      statusQuery.data?.authenticated,
      statusQuery.data?.version,
      statusQuery.isPending,
      loginMutation.isPending,
      logoutMutation.isPending,
      login,
      logout,
      refreshStatus,
    ],
  );

  return <AuthContext.Provider value={value}>{children}</AuthContext.Provider>;
}

export function useAuth(): AuthContextValue {
  const ctx = useContext(AuthContext);
  if (!ctx) {
    throw new Error("useAuth must be used within AuthProvider");
  }
  return ctx;
}

export function AuthGuard({
  children,
  onRedirectToLogin,
}: {
  children: ReactNode;
  onRedirectToLogin: () => void;
}) {
  const { authenticated, isLoading } = useAuth();

  useEffect(() => {
    if (!isLoading && !authenticated) {
      onRedirectToLogin();
    }
  }, [authenticated, isLoading, onRedirectToLogin]);

  if (isLoading) {
    return (
      <div
        className="flex min-h-screen flex-col items-center justify-center gap-3 bg-background text-foreground"
        data-testid="auth-guard-loading"
      >
        <Spinner size="lg" />
        <p className="text-sm text-muted">正在校验控制台会话…</p>
      </div>
    );
  }

  if (!authenticated) {
    return (
      <div
        className="flex min-h-screen flex-col items-center justify-center gap-2 bg-background text-foreground"
        data-testid="auth-guard-redirecting"
      >
        <Spinner size="md" />
        <p className="text-sm text-muted">未登录，正在跳转至登录页…</p>
      </div>
    );
  }

  return <>{children}</>;
}
