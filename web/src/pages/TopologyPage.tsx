import { useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import {
  Alert,
  Button,
  Card,
  Chip,
  Label,
  ListBox,
  SearchField,
  Select,
  Skeleton,
  Switch,
} from "@heroui/react";
import { ArrowsRotateRight, Eye, EyeSlash } from "@gravity-ui/icons";
import { apiClient, unwrapData } from "../api/client";
import { formatGroupDisplayLabel, formatTimeShort } from "../lib/format";
import { RoutingFlowCanvas } from "../components/domain/RoutingFlowCanvas";
import { RequestLogDetailDrawer } from "../components/domain/RequestLogDetailDrawer";

export function TopologyPage() {
  const [masked, setMasked] = useState(false);
  const [groupFilter, setGroupFilter] = useState<string>("all");
  const [searchKeyword, setSearchKeyword] = useState("");
  const [onlyActive, setOnlyActive] = useState(false);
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

  const activeGroupCount = useMemo(
    () =>
      groups.filter(
        (g) =>
          g.inflightCount > 0 ||
          g.queuedCount > 0 ||
          g.successCount > 0 ||
          g.errorCount > 0 ||
          (g.activeClients?.length ?? 0) > 0,
      ).length,
    [groups],
  );

  const visibleGroups = useMemo(() => {
    const kw = searchKeyword.trim().toLowerCase();
    return groups.filter((g) => {
      if (groupFilter !== "all" && g.groupId !== groupFilter) {
        return false;
      }
      if (onlyActive) {
        const isActive =
          g.inflightCount > 0 ||
          g.queuedCount > 0 ||
          g.successCount > 0 ||
          g.errorCount > 0 ||
          (g.activeClients?.length ?? 0) > 0;
        if (!isActive) return false;
      }
      if (kw) {
        const hay = `${g.groupName} ${g.groupSlug}`.toLowerCase();
        if (!hay.includes(kw)) return false;
      }
      return true;
    });
  }, [groupFilter, groups, onlyActive, searchKeyword]);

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

      {/* Scalable Group Filter Bar */}
      {groups.length > 0 && (
        <div className="flex flex-wrap items-center justify-between gap-3 rounded-2xl border border-border/75 bg-surface px-3.5 py-2.5 shadow-2xs">
          <div className="flex flex-1 flex-wrap items-center gap-2.5">
            <SearchField
              aria-label="按分组名称或标识筛选拓扑"
              value={searchKeyword}
              onChange={setSearchKeyword}
              variant="secondary"
              className="w-full sm:w-[240px]"
            >
              <SearchField.Group>
                <SearchField.SearchIcon />
                <SearchField.Input placeholder="按分组名称或标识筛选拓扑…" />
                <SearchField.ClearButton />
              </SearchField.Group>
            </SearchField>

            <Select
              aria-label="按路由分组筛选实时拓扑"
              className="w-full sm:w-[260px]"
              value={groupFilter}
              onChange={(v) => setGroupFilter(v ? String(v) : "all")}
            >
              <Select.Trigger>
                <Select.Value />
                <Select.Indicator />
              </Select.Trigger>
              <Select.Popover>
                <ListBox className="max-h-72 overflow-y-auto">
                  <ListBox.Item id="all" textValue={`全部分组 (${groups.length})`}>
                    全部分组 ({groups.length})
                    <ListBox.ItemIndicator />
                  </ListBox.Item>
                  {groups.map((g) => {
                    const label = formatGroupDisplayLabel(g.groupName, g.groupSlug);
                    return (
                      <ListBox.Item key={g.groupId} id={g.groupId} textValue={label}>
                        <div className="flex w-full items-center justify-between gap-2">
                          <span className="truncate">{label}</span>
                          {g.inflightCount > 0 && (
                            <span className="shrink-0 rounded bg-accent/15 px-1.5 py-0.2 font-mono text-[11px] text-accent tabular-nums">
                              {g.inflightCount} 进行中
                            </span>
                          )}
                        </div>
                        <ListBox.ItemIndicator />
                      </ListBox.Item>
                    );
                  })}
                </ListBox>
              </Select.Popover>
            </Select>
          </div>

          <div className="flex flex-wrap items-center gap-3">
            <Switch
              size="sm"
              isSelected={onlyActive}
              onChange={setOnlyActive}
              aria-label="仅看活跃流转"
            >
              <Switch.Content>
                <Switch.Control>
                  <Switch.Thumb />
                </Switch.Control>
                <Label className="cursor-pointer text-xs font-medium text-foreground whitespace-nowrap">
                  仅看活跃流转 ({activeGroupCount})
                </Label>
              </Switch.Content>
            </Switch>

            {(groupFilter !== "all" || searchKeyword.trim() !== "" || onlyActive) && (
              <Button
                size="sm"
                variant="ghost"
                onPress={() => {
                  setGroupFilter("all");
                  setSearchKeyword("");
                  setOnlyActive(false);
                }}
              >
                重置筛选
              </Button>
            )}
          </div>
        </div>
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
      ) : groups.length > 0 && visibleGroups.length === 0 ? (
        <Card className="flex flex-col items-center justify-center gap-3 border border-dashed border-border bg-surface p-10 text-center">
          <p className="text-sm font-medium text-foreground">
            没有符合当前筛选条件的路由分组拓扑
          </p>
          <p className="text-xs text-muted">
            当前共 {groups.length} 个分组，其中 {activeGroupCount} 个有活跃或近期流转记录
          </p>
          <Button
            size="sm"
            variant="secondary"
            onPress={() => {
              setGroupFilter("all");
              setSearchKeyword("");
              setOnlyActive(false);
            }}
          >
            显示全部分组
          </Button>
        </Card>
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
