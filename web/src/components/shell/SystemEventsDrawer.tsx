import { useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import {
  Alert,
  Button,
  Chip,
  Drawer,
  Skeleton,
  Surface,
} from "@heroui/react";
import { ArrowsRotateRight, Bell } from "@gravity-ui/icons";
import { apiClient, unwrapData, type SystemEventView } from "../../api/client";
import { formatDateTime } from "../../lib/format";
import { SegmentedTabs } from "../common/SegmentedTabs";

type LevelFilter = "all" | "alerts" | "info";

function formatCategoryLabel(category: string): string {
  const key = category.toLowerCase();
  if (key.includes("probe") || key.includes("health")) return "后台探活";
  if (key.includes("sync")) return "定时同步";
  if (key.includes("redis") || key.includes("cluster")) return "集群状态";
  if (key.includes("route") || key.includes("queue")) return "路由调度";
  if (key.includes("error") || key.includes("rule")) return "错误治理";
  return category || "系统诊断";
}

function getLevelMeta(level: SystemEventView["level"]): {
  label: string;
  color: "default" | "warning" | "danger";
} {
  if (level === "error") return { label: "错误", color: "danger" };
  if (level === "warn") return { label: "告警", color: "warning" };
  return { label: "信息", color: "default" };
}

export interface SystemEventsDrawerProps {
  isOpen: boolean;
  onOpenChange: (open: boolean) => void;
  onOpenNotifications?: () => void;
}

export function SystemEventsDrawer({
  isOpen,
  onOpenChange,
  onOpenNotifications,
}: SystemEventsDrawerProps) {
  const [levelFilter, setLevelFilter] = useState<LevelFilter>("all");

  const eventsQuery = useQuery({
    queryKey: ["system-events"],
    queryFn: async () => {
      const res = await apiClient.GET("/system-events", {
        params: { query: { limit: 80 } },
      });
      return unwrapData(res);
    },
    enabled: isOpen,
    refetchInterval: isOpen ? 10_000 : false,
  });

  const allItems = eventsQuery.data?.items ?? [];

  const alertCount = useMemo(
    () => allItems.filter((ev) => ev.level === "warn" || ev.level === "error").length,
    [allItems],
  );

  const filteredItems = useMemo(() => {
    if (levelFilter === "alerts") {
      return allItems.filter((ev) => ev.level === "warn" || ev.level === "error");
    }
    if (levelFilter === "info") {
      return allItems.filter((ev) => ev.level === "info");
    }
    return allItems;
  }, [allItems, levelFilter]);

  return (
    <Drawer.Backdrop isOpen={isOpen} onOpenChange={onOpenChange} variant="blur">
      <Drawer.Content placement="right">
        <Drawer.Dialog
          aria-label="系统诊断事件"
          className="drawer-dialog drawer-dialog--lg"
        >
          <Drawer.CloseTrigger />
          <Drawer.Header className="border-b border-border/60 pb-3">
            <div className="flex flex-wrap items-center justify-between gap-2 pr-8">
              <div>
                <Drawer.Heading className="flex items-center gap-2">
                  <Bell className="size-4 text-accent" />
                  <span>系统诊断事件</span>
                </Drawer.Heading>
                <p className="mt-0.5 text-xs text-muted">
                  查看控制面后台探活、New-API 定时同步与集群降级诊断日志
                </p>
              </div>
              <div className="flex items-center gap-2">
                {onOpenNotifications && (
                  <Button
                    size="sm"
                    variant="secondary"
                    onPress={() => {
                      onOpenChange(false);
                      onOpenNotifications();
                    }}
                  >
                    <Bell className="size-3.5" />
                    告警推送设置
                  </Button>
                )}
                <Button
                  size="sm"
                  variant="secondary"
                  isPending={eventsQuery.isFetching}
                  onPress={() => void eventsQuery.refetch()}
                >
                  <ArrowsRotateRight className="size-3.5" />
                  刷新
                </Button>
              </div>
            </div>
          </Drawer.Header>

          <Drawer.Body className="flex flex-col gap-4 py-3">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <SegmentedTabs
                ariaLabel="按事件级别筛选"
                items={[
                  { id: "all", label: `全部 (${allItems.length})` },
                  { id: "alerts", label: `告警与错误 (${alertCount})` },
                  { id: "info", label: "常规记录" },
                ]}
                value={levelFilter}
                onChange={setLevelFilter}
              />
            </div>

            {eventsQuery.isError && (
              <Alert status="danger">
                <Alert.Indicator />
                <Alert.Content>
                  <Alert.Title>加载诊断事件失败</Alert.Title>
                  <Alert.Description>
                    {(eventsQuery.error as Error).message}
                  </Alert.Description>
                </Alert.Content>
              </Alert>
            )}

            {eventsQuery.isPending && !eventsQuery.data ? (
              <div className="flex flex-col gap-2.5">
                <Skeleton className="h-[74px] rounded-xl" />
                <Skeleton className="h-[74px] rounded-xl" />
                <Skeleton className="h-[74px] rounded-xl" />
              </div>
            ) : filteredItems.length === 0 ? (
              <div className="flex flex-col items-center justify-center gap-2 rounded-2xl border border-dashed border-border py-12 text-center text-sm text-muted">
                <Bell className="size-6 text-muted" />
                <span>当前筛选条件下暂无系统诊断事件</span>
              </div>
            ) : (
              <div className="flex flex-col gap-2.5">
                {filteredItems.map((ev) => {
                  const lvl = getLevelMeta(ev.level);
                  return (
                    <Surface
                      key={ev.id}
                      variant="secondary"
                      className={`rounded-xl border p-3.5 ${
                        ev.level === "error"
                          ? "border-danger/35 bg-danger/5"
                          : ev.level === "warn"
                            ? "border-warning/35 bg-warning/5"
                            : "border-border/70"
                      }`}
                    >
                      <div className="flex flex-wrap items-center justify-between gap-2">
                        <div className="flex flex-wrap items-center gap-1.5">
                          <Chip size="sm" variant="soft" color={lvl.color}>
                            {lvl.label}
                          </Chip>
                          <Chip size="sm" variant="soft" color="accent">
                            {formatCategoryLabel(ev.category)}
                          </Chip>
                          {ev.source && (
                            <span className="rounded bg-default/70 px-1.5 py-0.5 font-mono text-[11px] text-muted">
                              {ev.source}
                            </span>
                          )}
                        </div>
                        <span className="font-mono text-[11px] text-muted tabular-nums">
                          {formatDateTime(ev.timestamp)}
                        </span>
                      </div>
                      <p className="mt-2 text-sm text-foreground">{ev.message}</p>
                      {ev.detail && (
                        <pre className="mt-2 max-h-32 overflow-auto rounded-lg border border-border/60 bg-surface px-2.5 py-2 font-mono text-[11px] leading-relaxed whitespace-pre-wrap break-all text-muted">
                          {ev.detail}
                        </pre>
                      )}
                    </Surface>
                  );
                })}
              </div>
            )}
          </Drawer.Body>

          <Drawer.Footer>
            <Button slot="close" variant="secondary">
              关闭
            </Button>
          </Drawer.Footer>
        </Drawer.Dialog>
      </Drawer.Content>
    </Drawer.Backdrop>
  );
}
