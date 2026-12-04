import { useEffect, useMemo, useState, type ReactNode } from "react";
import { motion, useReducedMotion } from "motion/react";
import {
  Breadcrumbs,
  Button,
  Chip,
  Drawer,
  Kbd,
  ScrollShadow,
  Tooltip,
  toast,
} from "@heroui/react";
import {
  ArrowRightFromSquare,
  ArrowsRotateRight,
  Bars,
  Bell,
  BellDot,
  BranchesRight,
  ChartAreaStacked,
  ChevronLeft,
  ChevronRight,
  Clock,
  Key,
  Layers,
  ListTimeline,
  Magnifier,
  Moon,
  Server,
  Sun,
} from "@gravity-ui/icons";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { apiClient, unwrapData } from "../../api/client";
import { useTheme } from "../../lib/theme";
import { useAuth } from "../../lib/auth";
import { useLiveEvents } from "../../lib/live-events";
import { VernierLogo } from "../common/VernierLogo";
import { CommandPalette } from "./CommandPalette";
import { NotificationSettingsDrawer } from "./NotificationSettingsDrawer";
import { SystemEventsDrawer } from "./SystemEventsDrawer";
import {
  AutoRollbackBanner,
  SidebarVersionButton,
  VersionUpdateCenter,
  type VersionModalKind,
} from "./VersionUpdateCenter";

interface NavEntry {
  id: string;
  path: string;
  label: string;
  section: "运行监控" | "转发配置";
  icon: ReactNode;
}

const NAV_ITEMS: NavEntry[] = [
  {
    id: "overview",
    path: "/",
    label: "运行概览",
    section: "运行监控",
    icon: <ChartAreaStacked className="size-4" />,
  },
  {
    id: "topology",
    path: "/topology",
    label: "实时路由",
    section: "运行监控",
    icon: <BranchesRight className="size-4" />,
  },
  {
    id: "logs",
    path: "/logs",
    label: "请求日志",
    section: "运行监控",
    icon: <ListTimeline className="size-4" />,
  },
  {
    id: "sessions",
    path: "/sessions",
    label: "会话粘性",
    section: "运行监控",
    icon: <Clock className="size-4" />,
  },
  {
    id: "upstreams",
    path: "/upstreams",
    label: "上游渠道",
    section: "转发配置",
    icon: <Server className="size-4" />,
  },
  {
    id: "groups",
    path: "/groups",
    label: "路由分组",
    section: "转发配置",
    icon: <Layers className="size-4" />,
  },
  {
    id: "keys",
    path: "/keys",
    label: "访问密钥",
    section: "转发配置",
    icon: <Key className="size-4" />,
  },
];

const NAV_SECTIONS: Array<"运行监控" | "转发配置"> = ["运行监控", "转发配置"];

const SIDEBAR_COLLAPSED_KEY = "vernier:sidebar-collapsed";

function BrandMark({ collapsed }: { collapsed: boolean }) {
  return (
    <div className="flex min-w-0 items-center gap-2.5 overflow-hidden">
      <VernierLogo className="size-8 drop-shadow-xs" />
      {!collapsed && (
        <div className="flex min-w-0 flex-col">
          <div className="flex items-baseline gap-1.5">
            <span className="truncate text-sm font-semibold tracking-tight text-foreground">
              Vernier
            </span>
            <span className="text-[10px] font-medium text-muted">游标</span>
          </div>
          <span className="truncate text-[11px] text-muted">智能转发与调度网关</span>
        </div>
      )}
    </div>
  );
}

function SidebarNavList({
  currentPath,
  collapsed,
  onNavigate,
}: {
  currentPath: string;
  collapsed: boolean;
  onNavigate: (path: string) => void;
}) {
  return (
    <nav aria-label="控制台主导航" className="flex flex-col gap-4">
      {NAV_SECTIONS.map((section, sectionIdx) => {
        const groupItems = NAV_ITEMS.filter((item) => item.section === section);
        return (
          <div key={section} className="flex flex-col gap-1">
            {collapsed ? (
              sectionIdx > 0 && <div className="mx-2 my-1 border-t border-border/60" />
            ) : (
              <div className="px-2.5 pb-0.5 text-[11px] font-medium tracking-wider text-muted">
                {section}
              </div>
            )}

            <div className="console-nav">
              {groupItems.map((item) => {
                const isCurrent =
                  item.path === "/"
                    ? currentPath === "/"
                    : currentPath === item.path || currentPath.startsWith(`${item.path}/`);

                const button = (
                  <button
                    key={item.id}
                    type="button"
                    aria-current={isCurrent ? "page" : undefined}
                    onClick={() => onNavigate(item.path)}
                    className={`console-nav__item text-left${isCurrent ? " is-current" : ""}`}
                  >
                    <span
                      className={`console-nav__content ${collapsed ? "justify-center px-0" : ""}`}
                    >
                      <span className="console-nav__icon">{item.icon}</span>
                      {!collapsed && (
                        <span className="console-nav__label">
                          <span className="console-nav__label-text">{item.label}</span>
                        </span>
                      )}
                    </span>
                  </button>
                );

                if (collapsed) {
                  return (
                    <Tooltip key={item.id} delay={250}>
                      {button}
                      <Tooltip.Content placement="right" showArrow>
                        <Tooltip.Arrow />
                        {item.label}
                      </Tooltip.Content>
                    </Tooltip>
                  );
                }
                return button;
              })}
            </div>
          </div>
        );
      })}
    </nav>
  );
}

export interface AppShellProps {
  currentPath: string;
  onNavigate: (path: string) => void;
  children: ReactNode;
}

export function AppShell({ currentPath, onNavigate, children }: AppShellProps) {
  const prefersReducedMotion = useReducedMotion();
  const { theme, toggleTheme } = useTheme();
  const { version, logout, isLoggingOut } = useAuth();
  const queryClient = useQueryClient();
  const liveState = useLiveEvents(true);

  const isMac = useMemo(() => {
    if (typeof navigator === "undefined") return false;
    return /Mac|iPhone|iPad/i.test(navigator.platform || navigator.userAgent);
  }, []);

  const [collapsed, setCollapsed] = useState<boolean>(() => {
    if (typeof window === "undefined") return false;
    try {
      return window.localStorage.getItem(SIDEBAR_COLLAPSED_KEY) === "true";
    } catch {
      return false;
    }
  });
  const [mobileOpen, setMobileOpen] = useState(false);
  const [commandOpen, setCommandOpen] = useState(false);
  const [eventsOpen, setEventsOpen] = useState(false);
  const [notificationsOpen, setNotificationsOpen] = useState(false);
  const [versionModal, setVersionModal] = useState<VersionModalKind>(null);
  const [refreshing, setRefreshing] = useState(false);

  const runtimeQuery = useQuery({
    queryKey: ["overview", 60],
    queryFn: async () => {
      const res = await apiClient.GET("/overview", {
        params: { query: { windowMinutes: 60 } },
      });
      return unwrapData(res);
    },
    refetchInterval: 10_000,
    staleTime: 4_000,
  });

  const clusterMode = runtimeQuery.data?.clusterMode ?? "standalone";
  const redisHealthy = runtimeQuery.data?.redisHealthy ?? true;
  const queuedRequests = runtimeQuery.data?.queuedRequests ?? 0;

  const modeBadge = useMemo(() => {
    if (clusterMode === "redis") {
      if (redisHealthy) {
        return { label: "Redis 集群", color: "success" as const };
      }
      return { label: "Redis 降级", color: "warning" as const };
    }
    return { label: "单机极速", color: "default" as const };
  }, [clusterMode, redisHealthy]);

  useEffect(() => {
    try {
      window.localStorage.setItem(SIDEBAR_COLLAPSED_KEY, String(collapsed));
    } catch {
      // ignore
    }
  }, [collapsed]);

  const activeNav = useMemo(
    () =>
      NAV_ITEMS.find((item) =>
        item.path === "/"
          ? currentPath === "/"
          : currentPath === item.path || currentPath.startsWith(`${item.path}/`),
      ) ?? NAV_ITEMS[0],
    [currentPath],
  );

  const handleRefreshAll = async () => {
    setRefreshing(true);
    try {
      await queryClient.invalidateQueries();
      toast.success("已刷新实时数据");
    } finally {
      window.setTimeout(() => setRefreshing(false), 450);
    }
  };

  const handleLogout = async () => {
    await logout();
    onNavigate("/login");
    toast("已安全退出控制台");
  };

  return (
    <div className="console-shell">
      {/* Desktop Collapsible Sidebar */}
      <motion.aside
        aria-label="桌面侧边导航栏"
        className="console-sidebar hidden md:flex"
        initial={false}
        animate={{ width: collapsed ? 68 : 232 }}
        transition={
          prefersReducedMotion
            ? { duration: 0 }
            : { duration: 0.22, ease: [0.25, 0.46, 0.45, 0.94] }
        }
      >
        <div className="console-sidebar__header justify-between">
          <BrandMark collapsed={collapsed} />
        </div>

        <ScrollShadow hideScrollBar className="console-sidebar__content">
          <SidebarNavList
            currentPath={currentPath}
            collapsed={collapsed}
            onNavigate={onNavigate}
          />
        </ScrollShadow>

        <div className="console-sidebar__footer">
          <SidebarVersionButton
            collapsed={collapsed}
            fallbackVersion={version}
            onOpenAbout={() => setVersionModal("about")}
            onOpenUpdate={() => setVersionModal("update")}
          />
          <Button
            size="sm"
            variant="ghost"
            fullWidth
            isIconOnly={collapsed}
            aria-label={collapsed ? "展开侧边栏" : "收起侧边栏"}
            onPress={() => setCollapsed((prev) => !prev)}
            className="justify-center text-muted hover:text-foreground"
          >
            {collapsed ? (
              <ChevronRight className="size-4" />
            ) : (
              <>
                <ChevronLeft className="size-4" />
                <span>收起侧栏</span>
              </>
            )}
          </Button>
        </div>
      </motion.aside>

      {/* Mobile Navigation Drawer */}
      <Drawer.Backdrop isOpen={mobileOpen} onOpenChange={setMobileOpen} variant="blur">
        <Drawer.Content placement="left">
          <Drawer.Dialog aria-label="移动端导航菜单" className="drawer-dialog--nav">
            <Drawer.CloseTrigger />
            <Drawer.Header className="border-b border-border/70 pb-3">
              <BrandMark collapsed={false} />
            </Drawer.Header>
            <Drawer.Body className="px-2 py-3">
              <SidebarNavList
                currentPath={currentPath}
                collapsed={false}
                onNavigate={(path) => {
                  setMobileOpen(false);
                  onNavigate(path);
                }}
              />
            </Drawer.Body>
            <Drawer.Footer className="flex flex-col gap-2 border-t border-border/70">
              <SidebarVersionButton
                collapsed={false}
                fallbackVersion={version}
                onOpenAbout={() => {
                  setMobileOpen(false);
                  setVersionModal("about");
                }}
                onOpenUpdate={() => {
                  setMobileOpen(false);
                  setVersionModal("update");
                }}
              />
              <Button
                variant="danger-soft"
                fullWidth
                isPending={isLoggingOut}
                onPress={() => {
                  setMobileOpen(false);
                  void handleLogout();
                }}
              >
                <ArrowRightFromSquare className="size-4" />
                退出登录
              </Button>
            </Drawer.Footer>
          </Drawer.Dialog>
        </Drawer.Content>
      </Drawer.Backdrop>

      {/* Main Content Area */}
      <div className="flex min-w-0 flex-1 flex-col">
        <header className="console-topbar">
          <div className="flex min-w-0 items-center gap-2.5">
            <Button
              isIconOnly
              size="sm"
              variant="ghost"
              className="md:hidden"
              aria-label="打开导航菜单"
              onPress={() => setMobileOpen(true)}
            >
              <Bars className="size-4" />
            </Button>

            <Breadcrumbs className="hidden sm:flex">
              <Breadcrumbs.Item onPress={() => onNavigate("/")}>
                Vernier
              </Breadcrumbs.Item>
              <Breadcrumbs.Item>{activeNav.section}</Breadcrumbs.Item>
              <Breadcrumbs.Item>{activeNav.label}</Breadcrumbs.Item>
            </Breadcrumbs>

            <span className="truncate text-sm font-semibold text-foreground sm:hidden">
              {activeNav.label}
            </span>
          </div>

          <div className="flex items-center gap-2">
            {/* Cluster Mode Badge */}
            <Chip
              size="sm"
              variant="soft"
              color={modeBadge.color}
              className="hidden xl:inline-flex"
            >
              {modeBadge.label}
            </Chip>

            {/* Queued Requests Hint */}
            <Chip
              size="sm"
              variant="soft"
              color={queuedRequests > 0 ? "warning" : "default"}
              className={`tabular-nums ${queuedRequests > 0 ? "inline-flex" : "hidden 2xl:inline-flex"}`}
            >
              排队 {queuedRequests}
            </Chip>

            {/* Live Connection Badge */}
            <Chip
              size="sm"
              variant="soft"
              color={
                liveState === "live"
                  ? "success"
                  : liveState === "reconnecting"
                    ? "warning"
                    : "accent"
              }
              className="hidden md:inline-flex"
            >
              <span
                className={`mr-1.5 inline-block size-1.5 rounded-full ${
                  liveState === "live"
                    ? "bg-success"
                    : liveState === "reconnecting"
                      ? "bg-warning"
                      : "bg-accent"
                }`}
              />
              {liveState === "live"
                ? "实时同步"
                : liveState === "reconnecting"
                  ? "重连中"
                  : "自动刷新"}
            </Chip>

            {/* Quick Command Palette Trigger */}
            <Button
              size="sm"
              variant="secondary"
              aria-label="打开命令面板"
              onPress={() => setCommandOpen(true)}
              className="gap-2 text-muted"
            >
              <Magnifier className="size-3.5" />
              <span className="hidden text-xs sm:inline">快速跳转</span>
              <Kbd className="hidden sm:inline-flex">
                {isMac ? (
                  <>
                    <Kbd.Abbr keyValue="command" />
                    <Kbd.Content>K</Kbd.Content>
                  </>
                ) : (
                  <Kbd.Content>Ctrl + K</Kbd.Content>
                )}
              </Kbd>
            </Button>

            {/* System Diagnostic Events Drawer Trigger */}
            <Tooltip delay={300}>
              <Button
                isIconOnly
                size="sm"
                variant="ghost"
                aria-label="告警推送设置"
                onPress={() => setNotificationsOpen(true)}
              >
                <BellDot className="size-4" />
              </Button>
              <Tooltip.Content>Server酱 Max 告警推送</Tooltip.Content>
            </Tooltip>

            <Tooltip delay={300}>
              <Button
                isIconOnly
                size="sm"
                variant="ghost"
                aria-label="系统诊断事件"
                onPress={() => setEventsOpen(true)}
              >
                <Bell className="size-4" />
              </Button>
              <Tooltip.Content>系统诊断事件</Tooltip.Content>
            </Tooltip>

            {/* Quick Refresh */}
            <Tooltip delay={300}>
              <Button
                isIconOnly
                size="sm"
                variant="ghost"
                aria-label="刷新数据"
                onPress={() => void handleRefreshAll()}
              >
                <ArrowsRotateRight
                  className={`size-4 ${refreshing ? "animate-spin" : ""}`}
                />
              </Button>
              <Tooltip.Content>立即刷新数据</Tooltip.Content>
            </Tooltip>

            {/* Theme Switcher */}
            <Tooltip delay={300}>
              <Button
                isIconOnly
                size="sm"
                variant="ghost"
                aria-label={theme === "dark" ? "切换浅色模式" : "切换深色模式"}
                onPress={toggleTheme}
              >
                {theme === "dark" ? (
                  <Sun className="size-4" />
                ) : (
                  <Moon className="size-4" />
                )}
              </Button>
              <Tooltip.Content>
                {theme === "dark" ? "切换为浅色主题" : "切换为深色主题"}
              </Tooltip.Content>
            </Tooltip>

            {/* Logout */}
            <Tooltip delay={300}>
              <Button
                isIconOnly
                size="sm"
                variant="ghost"
                aria-label="退出登录"
                isPending={isLoggingOut}
                onPress={() => void handleLogout()}
              >
                <ArrowRightFromSquare className="size-4" />
              </Button>
              <Tooltip.Content>退出控制台</Tooltip.Content>
            </Tooltip>
          </div>
        </header>

        <main className="mx-auto w-full max-w-[1440px] flex-1 p-4 sm:p-6">
          <AutoRollbackBanner onOpenForensics={() => setVersionModal("about")} />
          {children}
        </main>
      </div>

      <CommandPalette
        isOpen={commandOpen}
        onOpenChange={setCommandOpen}
        onNavigate={onNavigate}
        onToggleTheme={toggleTheme}
        onRefreshAll={() => void handleRefreshAll()}
        onOpenSystemEvents={() => setEventsOpen(true)}
        onOpenNotifications={() => setNotificationsOpen(true)}
        onOpenVersionModal={() => setVersionModal("about")}
        theme={theme}
      />

      <SystemEventsDrawer
        isOpen={eventsOpen}
        onOpenChange={setEventsOpen}
        onOpenNotifications={() => setNotificationsOpen(true)}
      />

      <NotificationSettingsDrawer
        isOpen={notificationsOpen}
        onOpenChange={setNotificationsOpen}
      />

      <VersionUpdateCenter
        manualModal={versionModal}
        onManualModalChange={setVersionModal}
      />
    </div>
  );
}
