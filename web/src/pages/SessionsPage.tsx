import { useMemo, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { createColumnHelper } from "@tanstack/react-table";
import {
  Alert,
  Button,
  Card,
  Chip,
  ProgressBar,
  SearchField,
  Tooltip,
  toast,
} from "@heroui/react";
import { Clock, LinkSlash, TrashBin } from "@gravity-ui/icons";
import {
  apiClient,
  unwrapData,
  unwrapVoid,
  type ActiveSessionView,
} from "../api/client";
import {
  formatDateTime,
  formatDurationSec,
} from "../lib/format";
import { DataTable } from "../components/common/DataTable";
import { SegmentedTabs } from "../components/common/SegmentedTabs";
import { ConfirmDeleteDialog } from "../components/common/ConfirmDeleteDialog";

const sessionColumnHelper = createColumnHelper<ActiveSessionView>();

export function SessionsPage() {
  const queryClient = useQueryClient();
  const [kindFilter, setKindFilter] = useState<string>("all");
  const [search, setSearch] = useState("");
  const [clearTarget, setClearTarget] = useState<
    | { mode: "all" }
    | { mode: "fingerprint"; fingerprint: string }
    | { mode: "key"; keyId: string; keyName: string }
    | null
  >(null);

  const sessionsQuery = useQuery({
    queryKey: ["sessions"],
    queryFn: async () => {
      const res = await apiClient.GET("/sessions");
      return unwrapData(res);
    },
    refetchInterval: 5_000,
  });

  const clearMutation = useMutation({
    mutationFn: async (params?: { keyId?: string; fingerprint?: string }) => {
      const res = await apiClient.DELETE("/sessions", {
        params: params ? { query: params } : undefined,
      });
      unwrapVoid(res);
    },
    onSuccess: () => {
      toast.success("已解绑指定缓存亲和会话");
      void queryClient.invalidateQueries({ queryKey: ["sessions"] });
    },
    onError: (err) => {
      toast.danger(`清理会话失败：${(err as Error).message}`);
    },
  });

  const filteredItems = useMemo(() => {
    const items = sessionsQuery.data?.items ?? [];
    const q = search.trim().toLowerCase();
    return items.filter((item) => {
      if (kindFilter !== "all" && item.kind !== kindFilter) return false;
      if (!q) return true;
      return (
        item.fingerprint.toLowerCase().includes(q) ||
        item.model.toLowerCase().includes(q) ||
        item.keyName.toLowerCase().includes(q) ||
        item.upstreamName.toLowerCase().includes(q)
      );
    });
  }, [kindFilter, search, sessionsQuery.data?.items]);

  const columns = useMemo(
    () => [
      sessionColumnHelper.accessor("fingerprint", {
        header: "会话标识",
        cell: (info) => {
          const fp = info.getValue();
          return (
            <Tooltip delay={250}>
              <Tooltip.Trigger>
                <code className="rounded bg-default/70 px-2 py-0.5 font-mono text-xs text-foreground">
                  {fp.length > 18 ? `${fp.slice(0, 10)}…${fp.slice(-6)}` : fp}
                </code>
              </Tooltip.Trigger>
              <Tooltip.Content className="font-mono text-xs">{fp}</Tooltip.Content>
            </Tooltip>
          );
        },
      }),
      sessionColumnHelper.accessor("kind", {
        header: "粘性类型",
        cell: (info) => {
          const kind = info.getValue();
          return (
            <Chip
              size="sm"
              variant="soft"
              color={kind === "prefix_affinity" ? "accent" : "success"}
            >
              {kind === "prefix_affinity" ? "对话前缀粘性" : "Responses 续接"}
            </Chip>
          );
        },
      }),
      sessionColumnHelper.accessor("model", {
        header: "模型 / 厂商",
        cell: (info) => {
          const row = info.row.original;
          return (
            <div className="flex flex-col gap-0.5 text-xs">
              <span className="font-mono font-medium text-foreground">
                {row.model}
              </span>
              <span className="text-muted">{row.vendor}</span>
            </div>
          );
        },
      }),
      sessionColumnHelper.accessor("keyName", {
        header: "绑定密钥 / 渠道",
        cell: (info) => {
          const row = info.row.original;
          return (
            <div className="flex flex-col gap-0.5 text-xs">
              <span className="font-medium text-foreground">{row.keyName}</span>
              <span className="text-muted">{row.upstreamName}</span>
            </div>
          );
        },
      }),
      sessionColumnHelper.accessor("estRetention", {
        header: "预计缓存留存率",
        cell: (info) => {
          const pct = Math.max(0, Math.min(100, info.getValue() * 100));
          const color = pct >= 60 ? "success" : pct >= 30 ? "warning" : "danger";
          return (
            <div className="flex min-w-[140px] flex-col gap-1">
              <div className="flex items-center justify-between text-xs tabular-nums">
                <span className="font-mono font-medium text-foreground">
                  {pct.toFixed(1)}%
                </span>
                <span className="text-muted">
                  空闲 {formatDurationSec(info.row.original.idleSeconds)}
                </span>
              </div>
              <ProgressBar
                aria-label="预估缓存留存率"
                value={pct}
                size="sm"
                color={color}
              >
                <ProgressBar.Track>
                  <ProgressBar.Fill />
                </ProgressBar.Track>
              </ProgressBar>
            </div>
          );
        },
      }),
      sessionColumnHelper.accessor("hits", {
        header: "命中 / 最近活跃",
        cell: (info) => {
          const row = info.row.original;
          return (
            <div className="flex flex-col gap-0.5 text-xs tabular-nums">
              <span className="font-mono font-medium text-foreground">
                {row.hits} 次命中
              </span>
              <span className="text-muted">{formatDateTime(row.lastSeenAt)}</span>
            </div>
          );
        },
      }),
      sessionColumnHelper.display({
        id: "actions",
        header: "操作",
        cell: (info) => {
          const row = info.row.original;
          return (
            <div className="flex items-center gap-1">
              <Tooltip delay={250}>
                <Button
                  isIconOnly
                  size="sm"
                  variant="ghost"
                  aria-label={`解绑会话 ${row.fingerprint}`}
                  onPress={() =>
                    setClearTarget({
                      mode: "fingerprint",
                      fingerprint: row.fingerprint,
                    })
                  }
                >
                  <LinkSlash className="size-3.5 text-warning" />
                </Button>
                <Tooltip.Content>解绑此会话</Tooltip.Content>
              </Tooltip>

              <Tooltip delay={250}>
                <Button
                  isIconOnly
                  size="sm"
                  variant="ghost"
                  aria-label={`清空 ${row.keyName} 下全部亲和`}
                  onPress={() =>
                    setClearTarget({
                      mode: "key",
                      keyId: row.keyId,
                      keyName: row.keyName,
                    })
                  }
                >
                  <TrashBin className="size-3.5 text-danger" />
                </Button>
                <Tooltip.Content>清空该密钥全部绑定</Tooltip.Content>
              </Tooltip>
            </div>
          );
        },
      }),
    ],
    [],
  );

  return (
    <div className="flex flex-col gap-5">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h1 className="text-xl font-semibold tracking-tight text-foreground">
            会话粘性
          </h1>
          <p className="mt-0.5 text-sm text-muted">
            查看当前保持上下文粘性的活跃对话及预计缓存留存率，支持按密钥或单条会话手动解绑
          </p>
        </div>

        <Button
          variant="danger-soft"
          isDisabled={(sessionsQuery.data?.items?.length ?? 0) === 0}
          onPress={() => setClearTarget({ mode: "all" })}
        >
          <TrashBin className="size-4" />
          清空全部绑定
        </Button>
      </div>

      {sessionsQuery.isError && (
        <Alert status="danger">
          <Alert.Indicator />
          <Alert.Content>
            <Alert.Title>加载活跃会话失败</Alert.Title>
            <Alert.Description>
              {(sessionsQuery.error as Error).message}
            </Alert.Description>
          </Alert.Content>
        </Alert>
      )}

      <Card className="border border-border/80 bg-surface p-5 shadow-xs">
        <div className="mb-4 flex flex-wrap items-center justify-between gap-3">
          <SegmentedTabs
            ariaLabel="按亲和类型筛选"
            items={[
              {
                id: "all",
                label: `全部 (${sessionsQuery.data?.items?.length ?? 0})`,
              },
              { id: "prefix_affinity", label: "对话前缀粘性" },
              { id: "response_pin", label: "Responses 续接" },
            ]}
            value={kindFilter}
            onChange={setKindFilter}
          />

          <SearchField
            aria-label="搜索会话指纹、模型或密钥"
            value={search}
            onChange={setSearch}
            className="w-full sm:w-[280px]"
          >
            <SearchField.Group>
              <SearchField.SearchIcon />
              <SearchField.Input placeholder="按指纹、模型或 Key 检索…" />
              <SearchField.ClearButton />
            </SearchField.Group>
          </SearchField>
        </div>

        <DataTable
          ariaLabel="活跃会话与缓存亲和表"
          data={filteredItems}
          columns={columns}
          getRowId={(row) => `${row.kind}-${row.fingerprint}`}
          pageSize={12}
          variant="secondary"
          selectable
          emptyState={
            <div className="flex flex-col items-center gap-2 py-4">
              <Clock className="size-6 text-muted" />
              <span>当前暂无活跃的缓存亲和会话</span>
            </div>
          }
          renderBatchActions={(selected, clear) => (
            <Button
              size="sm"
              variant="danger-soft"
              onPress={async () => {
                await Promise.all(
                  selected.map((s) =>
                    clearMutation.mutateAsync({ fingerprint: s.fingerprint }),
                  ),
                );
                clear();
              }}
            >
              <LinkSlash className="size-3.5" />
              批量解绑所选会话
            </Button>
          )}
        />
      </Card>

      <ConfirmDeleteDialog
        isOpen={clearTarget !== null}
        onOpenChange={(open) => {
          if (!open) setClearTarget(null);
        }}
        title={
          clearTarget?.mode === "all"
            ? "清空全部活跃缓存亲和会话？"
            : clearTarget?.mode === "key"
              ? `清空密钥「${clearTarget.keyName}」下全部亲和？`
              : "解绑此条缓存亲和会话？"
        }
        description="解绑后后续请求将重新通过在线概率调度器选择最优上游密钥，不会影响正在进行中的流式响应。"
        confirmLabel="确认解绑"
        isPending={clearMutation.isPending}
        onConfirm={async () => {
          if (!clearTarget) return;
          if (clearTarget.mode === "all") {
            await clearMutation.mutateAsync(undefined);
          } else if (clearTarget.mode === "key") {
            await clearMutation.mutateAsync({ keyId: clearTarget.keyId });
          } else {
            await clearMutation.mutateAsync({
              fingerprint: clearTarget.fingerprint,
            });
          }
        }}
      />
    </div>
  );
}
