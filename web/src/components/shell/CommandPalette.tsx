import { useEffect, useMemo, type ReactNode } from "react";
import { useQuery } from "@tanstack/react-query";
import { Autocomplete, Menu, MenuItem, useFilter } from "react-aria-components";
import { Kbd, Modal, SearchField } from "@heroui/react";
import { apiClient, unwrapData } from "../../api/client";
import { formatGroupDisplayLabel, STRATEGY_META } from "../../lib/format";
import {
  ArrowUpFromLine,
  ArrowsRotateRight,
  Bell,
  BellDot,
  BranchesRight,
  ChartAreaStacked,
  Clock,
  Key,
  Layers,
  ListTimeline,
  Moon,
  Server,
  Sun,
} from "@gravity-ui/icons";

export interface CommandPaletteAction {
  id: string;
  label: string;
  description: string;
  group: "导航" | "路由分组" | "快捷操作";
  icon: ReactNode;
  shortcut?: string;
  onSelect: () => void;
}

interface CommandPaletteProps {
  isOpen: boolean;
  onOpenChange: (open: boolean) => void;
  onNavigate: (path: string) => void;
  onToggleTheme: () => void;
  onRefreshAll: () => void;
  onOpenSystemEvents?: () => void;
  onOpenNotifications?: () => void;
  onOpenVersionModal?: () => void;
  theme: "light" | "dark";
}

export function CommandPalette({
  isOpen,
  onOpenChange,
  onNavigate,
  onToggleTheme,
  onRefreshAll,
  onOpenSystemEvents,
  onOpenNotifications,
  onOpenVersionModal,
  theme,
}: CommandPaletteProps) {
  const { contains } = useFilter({ sensitivity: "base" });

  const groupsQuery = useQuery({
    queryKey: ["groups"],
    queryFn: async () => {
      const res = await apiClient.GET("/groups");
      return unwrapData(res);
    },
    enabled: isOpen,
    staleTime: 30_000,
  });

  const routeGroups = groupsQuery.data?.items ?? [];

  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => {
      if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === "k") {
        event.preventDefault();
        onOpenChange(!isOpen);
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [isOpen, onOpenChange]);

  const actions = useMemo<CommandPaletteAction[]>(
    () => [
      {
        id: "nav-overview",
        label: "运行概览",
        description: "查看请求吞吐、首字延迟趋势与上游密钥健康状态",
        group: "导航",
        icon: <ChartAreaStacked className="size-4 text-muted" />,
        shortcut: "G O",
        onSelect: () => onNavigate("/"),
      },
      {
        id: "nav-topology",
        label: "实时路由",
        description: "实时观察请求经过 Vernier 游标网关的三栏分流拓扑与路由决定",
        group: "导航",
        icon: <BranchesRight className="size-4 text-muted" />,
        shortcut: "G T",
        onSelect: () => onNavigate("/topology"),
      },
      {
        id: "nav-logs",
        label: "请求日志",
        description: "查询请求记录、失败现场法医快照与候选密钥评分明细",
        group: "导航",
        icon: <ListTimeline className="size-4 text-muted" />,
        shortcut: "G L",
        onSelect: () => onNavigate("/logs"),
      },
      {
        id: "nav-sessions",
        label: "会话粘性",
        description: "查看活跃对话上下文粘性与预计缓存留存率",
        group: "导航",
        icon: <Clock className="size-4 text-muted" />,
        shortcut: "G S",
        onSelect: () => onNavigate("/sessions"),
      },
      {
        id: "nav-upstreams",
        label: "上游渠道",
        description: "管理多协议供应商与密钥池、错误治理规则、模型拉取与健康重置",
        group: "导航",
        icon: <Server className="size-4 text-muted" />,
        shortcut: "G U",
        onSelect: () => onNavigate("/upstreams"),
      },
      {
        id: "nav-groups",
        label: "路由分组",
        description: "配置自动/手动路由策略、满载排队、跨组溢出与选路模拟测试",
        group: "导航",
        icon: <Layers className="size-4 text-muted" />,
        shortcut: "G G",
        onSelect: () => onNavigate("/groups"),
      },
      {
        id: "nav-keys",
        label: "访问密钥",
        description: "签发与管理下游 API 密钥、RPM/TPM 限速与分组权限",
        group: "导航",
        icon: <Key className="size-4 text-muted" />,
        shortcut: "G K",
        onSelect: () => onNavigate("/keys"),
      },
      ...(onOpenSystemEvents
        ? [
            {
              id: "act-system-events",
              label: "打开系统诊断事件",
              description: "查看后台探活、定时同步与集群降级诊断日志",
              group: "快捷操作" as const,
              icon: <Bell className="size-4 text-muted" />,
              onSelect: onOpenSystemEvents,
            },
          ]
        : []),
      ...(onOpenNotifications
        ? [
            {
              id: "act-scmax-notifications",
              label: "配置 Server酱 Max 告警推送",
              description: "管理余额告警 SendKey、触发条件、冷却期与交互回调",
              group: "快捷操作" as const,
              icon: <BellDot className="size-4 text-muted" />,
              onSelect: onOpenNotifications,
            },
          ]
        : []),
      ...(onOpenVersionModal
        ? [
            {
              id: "act-version-update",
              label: "检查版本更新 / 版本管理与回退",
              description: "查看网关版本、切换稳定/预发布通道、在线升级与故障回退",
              group: "快捷操作" as const,
              icon: <ArrowUpFromLine className="size-4 text-muted" />,
              onSelect: onOpenVersionModal,
            },
          ]
        : []),
      {
        id: "act-theme",
        label: theme === "dark" ? "切换到浅色主题" : "切换到深色主题",
        description: "即时切换 Vernier 控制台亮暗外观",
        group: "快捷操作",
        icon:
          theme === "dark" ? (
            <Sun className="size-4 text-muted" />
          ) : (
            <Moon className="size-4 text-muted" />
          ),
        onSelect: onToggleTheme,
      },
      {
        id: "act-refresh",
        label: "立即刷新所有实时数据",
        description: "重新拉取大盘、实时路由、密钥池与日志快照",
        group: "快捷操作",
        icon: <ArrowsRotateRight className="size-4 text-muted" />,
        onSelect: onRefreshAll,
      },
      ...routeGroups.map<CommandPaletteAction>((g) => ({
        id: `group-${g.id}`,
        label: formatGroupDisplayLabel(g.name, g.slug),
        description: `直达分组配置 · ${STRATEGY_META[g.routingStrategy]?.label ?? g.routingStrategy} · ${g.effectiveKeyCount ?? 0} 把密钥${g.enabled ? "" : " · 已停用"}`,
        group: "路由分组",
        icon: <Layers className="size-4 text-accent" />,
        onSelect: () => onNavigate(`/groups?group=${encodeURIComponent(g.slug)}`),
      })),
    ],
    [
      onNavigate,
      onOpenNotifications,
      onOpenSystemEvents,
      onOpenVersionModal,
      onRefreshAll,
      onToggleTheme,
      routeGroups,
      theme,
    ],
  );

  const actionById = useMemo(
    () => new Map(actions.map((item) => [item.id, item])),
    [actions],
  );

  return (
    <Modal.Backdrop
      isOpen={isOpen}
      onOpenChange={onOpenChange}
      variant="blur"
      isDismissable
    >
      <Modal.Container placement="center" size="lg">
        <Modal.Dialog
          aria-label="快速跳转命令面板"
          className="overflow-hidden p-0 sm:max-w-[540px]"
        >
          <Autocomplete filter={contains}>
            <div className="border-b border-border/70 p-3">
              <SearchField aria-label="搜索页面或命令" autoFocus fullWidth variant="secondary">
                <SearchField.Group>
                  <SearchField.SearchIcon />
                  <SearchField.Input placeholder="输入页面名称、功能关键词或快捷命令…" />
                  <SearchField.ClearButton />
                </SearchField.Group>
              </SearchField>
            </div>
            <div className="max-h-[340px] overflow-y-auto p-2">
              <Menu
                aria-label="可用命令"
                className="flex flex-col gap-0.5 outline-none"
                items={actions}
                onAction={(key) => {
                  const target = actionById.get(String(key));
                  if (target) {
                    onOpenChange(false);
                    target.onSelect();
                  }
                }}
                renderEmptyState={() => (
                  <div className="py-8 text-center text-sm text-muted">
                    未找到匹配的页面或命令
                  </div>
                )}
              >
                {(item) => (
                  <MenuItem
                    id={item.id}
                    textValue={`${item.label} ${item.description} ${item.group}`}
                    className="cmd-palette-item"
                  >
                    <span className="flex size-8 shrink-0 items-center justify-center rounded-lg bg-default/70">
                      {item.icon}
                    </span>
                    <div className="flex min-w-0 flex-1 flex-col">
                      <span className="truncate font-medium text-foreground">{item.label}</span>
                      <span className="truncate text-xs text-muted">{item.description}</span>
                    </div>
                    {item.shortcut ? (
                      <Kbd className="shrink-0 text-[11px]">{item.shortcut}</Kbd>
                    ) : (
                      <span className="shrink-0 text-[11px] text-muted">{item.group}</span>
                    )}
                  </MenuItem>
                )}
              </Menu>
            </div>
            <div className="flex items-center justify-between border-t border-border/60 bg-surface-secondary/50 px-3 py-2 text-xs text-muted">
              <div className="flex items-center gap-3">
                <span className="flex items-center gap-1">
                  <Kbd>↑</Kbd>
                  <Kbd>↓</Kbd> 选择
                </span>
                <span className="flex items-center gap-1">
                  <Kbd>↵</Kbd> 确认
                </span>
              </div>
              <span className="flex items-center gap-2">
                <span className="font-medium text-foreground/70">Vernier · 游标</span>
                <span className="flex items-center gap-1">
                  <Kbd>Esc</Kbd> 关闭
                </span>
              </span>
            </div>
          </Autocomplete>
        </Modal.Dialog>
      </Modal.Container>
    </Modal.Backdrop>
  );
}
