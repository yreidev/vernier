import { useCallback } from "react";
import {
  Outlet,
  createRootRoute,
  createRoute,
  createRouter,
  useRouter,
  useRouterState,
} from "@tanstack/react-router";
import { AuthGuard } from "./lib/auth";
import { AppShell } from "./components/shell/AppShell";
import { LoginPage } from "./pages/LoginPage";
import { OverviewPage } from "./pages/OverviewPage";
import { TopologyPage } from "./pages/TopologyPage";
import { UpstreamsPage } from "./pages/UpstreamsPage";
import { GroupsPage } from "./pages/GroupsPage";
import { ClientKeysPage } from "./pages/ClientKeysPage";
import { SessionsPage } from "./pages/SessionsPage";
import { LogsPage } from "./pages/LogsPage";

const rootRoute = createRootRoute({
  component: () => <Outlet />,
});

function LoginRouteView() {
  const router = useRouter();
  const handleSuccess = useCallback(() => {
    void router.navigate({ to: "/", replace: true });
  }, [router]);
  return <LoginPage onLoginSuccess={handleSuccess} />;
}

const loginRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/login",
  component: LoginRouteView,
});

function ProtectedShellLayout() {
  const router = useRouter();
  const pathname = useRouterState({ select: (s) => s.location.pathname });

  const handleNavigate = useCallback(
    (path: string) => {
      if (path.startsWith("/groups?")) {
        const params = new URLSearchParams(path.slice("/groups?".length));
        const group = params.get("group")?.trim() || undefined;
        void router.navigate({
          to: "/groups",
          search: group ? { group } : {},
        });
        return;
      }
      void router.navigate({ to: path });
    },
    [router],
  );

  const handleRedirectToLogin = useCallback(() => {
    void router.navigate({ to: "/login", replace: true });
  }, [router]);

  return (
    <AuthGuard onRedirectToLogin={handleRedirectToLogin}>
      <AppShell currentPath={pathname} onNavigate={handleNavigate}>
        <Outlet />
      </AppShell>
    </AuthGuard>
  );
}

const protectedLayoutRoute = createRoute({
  getParentRoute: () => rootRoute,
  id: "_protected",
  component: ProtectedShellLayout,
});

function OverviewRouteView() {
  const router = useRouter();
  return <OverviewPage onNavigate={(path) => void router.navigate({ to: path })} />;
}

const overviewRoute = createRoute({
  getParentRoute: () => protectedLayoutRoute,
  path: "/",
  component: OverviewRouteView,
});

const topologyRoute = createRoute({
  getParentRoute: () => protectedLayoutRoute,
  path: "/topology",
  component: TopologyPage,
});

const upstreamsRoute = createRoute({
  getParentRoute: () => protectedLayoutRoute,
  path: "/upstreams",
  component: UpstreamsPage,
});

function GroupsRouteView() {
  const router = useRouter();
  const { group } = groupsRoute.useSearch();
  const handleSelectedGroupSlugChange = useCallback(
    (slug: string) => {
      void router.navigate({
        to: "/groups",
        search: slug ? { group: slug } : {},
        replace: true,
      });
    },
    [router],
  );
  return (
    <GroupsPage
      initialGroupSlug={group}
      onSelectedGroupSlugChange={handleSelectedGroupSlugChange}
    />
  );
}

const groupsRoute = createRoute({
  getParentRoute: () => protectedLayoutRoute,
  path: "/groups",
  validateSearch: (search: Record<string, unknown>): { group?: string } => ({
    group:
      typeof search.group === "string" && search.group.trim()
        ? search.group.trim()
        : undefined,
  }),
  component: GroupsRouteView,
});

const keysRoute = createRoute({
  getParentRoute: () => protectedLayoutRoute,
  path: "/keys",
  component: ClientKeysPage,
});

const sessionsRoute = createRoute({
  getParentRoute: () => protectedLayoutRoute,
  path: "/sessions",
  component: SessionsPage,
});

const logsRoute = createRoute({
  getParentRoute: () => protectedLayoutRoute,
  path: "/logs",
  component: LogsPage,
});

const routeTree = rootRoute.addChildren([
  loginRoute,
  protectedLayoutRoute.addChildren([
    overviewRoute,
    topologyRoute,
    upstreamsRoute,
    groupsRoute,
    keysRoute,
    sessionsRoute,
    logsRoute,
  ]),
]);

export const router = createRouter({
  routeTree,
  defaultPreload: "intent",
  defaultNotFoundComponent: OverviewRouteView,
});

declare module "@tanstack/react-router" {
  interface Register {
    router: typeof router;
  }
}
