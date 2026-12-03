import { useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Alert, Button, Chip, Skeleton } from "@heroui/react";
import { ArrowsRotateRight, Eye, EyeSlash } from "@gravity-ui/icons";
import { apiClient, unwrapData } from "../api/client";
import { formatTimeShort } from "../lib/format";
import { SegmentedTabs } from "../components/common/SegmentedTabs";
import { RoutingFlowCanvas } from "../components/domain/RoutingFlowCanvas";
import { RequestLogDetailDrawer } from "../components/domain/RequestLogDetailDrawer";

export function TopologyPage() {
  const [masked, setMasked] = useState(false);
  const [groupFilter, setGroupFilter] = useState<string>("all");
  const [selectedRequestId, setSelectedRequestId] = useState<string | null>(null);

  const topologyQuery = useQuery({
    queryKey: ["routing-flows"],
    queryFn: async () => {
      const res = await apiClient.GET("/routing-flows");
      return unwrapData(res);
    },
    refetchInterval: 2_000,
  });

  const data = topologyQuery.data;
  const groups = data?.groups ?? [];

  const visibleGroups = useMemo(() => {
    if (groupFilter === "all") return groups;
    return groups.filter((g) => g.groupId === groupFilter);
  }, [groupFilter, groups]);

  return (
    <div className="flex flex-col gap-5">
      {/* Header */}
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <div className="flex flex-wrap items-center gap-2.5">
            <h1 className="text-xl font-semibold tracking-tight text-foreground">
              实时路由
            </h1>
            <span className="inline-flex items-center gap-2 rounded-full border border-success/30 bg-success/10 px-2.5 py-0.5 text-xs font-medium text-success">
              <span className="relative flex size-2">
                <span className="live-pulse-ring absolute inline-flex h-full w-full rounded-full bg-success" />
                <span className="relative inline-flex size-2 rounded-full bg-success" />
              </span>
              实时 · 网关正在做的路由决定
            </span>
          </div>
          <p className="mt-1 text-sm text-muted">
            直观观察每个分组的客户端流量如何经过 Vernier 游标网关分流到各上游渠道与密钥泳道
            {data?.generatedAt && (
              <span className="ml-2 font-mono text-xs tabular-nums">
                · 更新于 {formatTimeShort(data.generatedAt)}
              </span>
            )}
          </p>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          {data && (
            <div className="hidden items-center gap-1.5 sm:flex tabular-nums">
              <Chip size="sm" variant="soft" color="success">
                成功 {data.totalSuccess}
              </Chip>
              <Chip size="sm" variant="soft" color="accent">
                进行中 {data.totalInflight}
              </Chip>
              <Chip
                size="sm"
                variant="soft"
                color={data.totalErrors > 0 ? "danger" : "default"}
              >
                异常/取消 {data.totalErrors}
              </Chip>
            </div>
          )}

          <Button
            size="sm"
            variant={masked ? "primary" : "secondary"}
            aria-pressed={masked}
            data-testid="mask-toggle-button"
            onPress={() => setMasked((prev) => !prev)}
          >
            {masked ? (
              <>
                <EyeSlash className="size-3.5" />
                已打码 · 点击还原
              </>
            ) : (
              <>
                <Eye className="size-3.5" />
                账号打码
              </>
            )}
          </Button>

          <Button
            size="sm"
            variant="secondary"
            isPending={topologyQuery.isFetching}
            onPress={() => void topologyQuery.refetch()}
          >
            <ArrowsRotateRight className="size-3.5" />
            刷新
          </Button>
        </div>
      </div>

      {/* Group Filter Tabs */}
      {groups.length > 0 && (
        <SegmentedTabs
          ariaLabel="按路由分组筛选实时拓扑"
          fullWidth
          items={[
            { id: "all", label: `全部分组 (${groups.length})` },
            ...groups.map((g) => ({
              id: g.groupId,
              label: (
                <span className="flex items-center gap-1.5">
                  <span>{g.groupName}</span>
                  {g.inflightCount > 0 && (
                    <span className="rounded bg-accent/15 px-1.5 py-0.2 font-mono text-[11px] text-accent tabular-nums">
                      {g.inflightCount}
                    </span>
                  )}
                </span>
              ),
            })),
          ]}
          value={groupFilter}
          onChange={setGroupFilter}
        />
      )}

      {topologyQuery.isError && (
        <Alert status="danger">
          <Alert.Indicator />
          <Alert.Content>
            <Alert.Title>加载实时路由拓扑失败</Alert.Title>
            <Alert.Description>
              {(topologyQuery.error as Error).message}
            </Alert.Description>
          </Alert.Content>
        </Alert>
      )}

      {topologyQuery.isPending && !data ? (
        <div className="flex flex-col gap-4">
          <Skeleton className="h-[260px] rounded-2xl" />
          <Skeleton className="h-[260px] rounded-2xl" />
        </div>
      ) : (
        <RoutingFlowCanvas
          gatewayAddr={data?.gatewayAddr ?? "127.0.0.1:18080"}
          groups={visibleGroups}
          masked={masked}
          onSelectRequest={(requestId) => setSelectedRequestId(requestId)}
        />
      )}

      {/* Request Detail Microscope Drawer (shared with LogsPage) */}
      <RequestLogDetailDrawer
        logId={selectedRequestId}
        onClose={() => setSelectedRequestId(null)}
      />
    </div>
  );
}
