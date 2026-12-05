import { useMemo, useState } from "react";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import {
  createColumnHelper,
  flexRender,
  getCoreRowModel,
  useReactTable,
} from "@tanstack/react-table";
import {
  Alert,
  Button,
  Card,
  Chip,
  ListBox,
  Pagination,
  SearchField,
  Select,
  Table,
} from "@heroui/react";
import { ArrowsRotateRight, ListTimeline, Xmark } from "@gravity-ui/icons";
import {
  apiClient,
  unwrapData,
  type Protocol,
  type RequestLogSummary,
} from "../api/client";
import {
  computeLogCacheHitRate,
  ERROR_CLASS_META,
  formatCompactNumber,
  formatDateTime,
  formatErrorClassLabel,
  formatMs,
  formatOperationLabel,
  formatRatioPct,
  formatRejectStageLabel,
  formatUsd,
  OPERATION_META,
  PROTOCOL_META,
} from "../lib/format";
import { SegmentedTabs } from "../components/common/SegmentedTabs";
import { ProtocolChip, StrategyChip } from "../components/domain/HealthTierChip";
import { RequestLogDetailDrawer } from "../components/domain/RequestLogDetailDrawer";

type StatusFilter =
  | "all"
  | "success"
  | "error"
  | "canceled"
  | "stream_aborted"
  | "hedged"
  | "cache_hit";

const STATUS_TABS: { id: StatusFilter; label: string }[] = [
  { id: "all", label: "全部" },
  { id: "success", label: "成功" },
  { id: "error", label: "失败" },
  { id: "canceled", label: "客户端取消 (499)" },
  { id: "stream_aborted", label: "流式中断" },
  { id: "hedged", label: "触发对冲" },
  { id: "cache_hit", label: "命中缓存" },
];

const PROTOCOLS: Protocol[] = [
  "anthropic",
  "openai_chat",
  "openai_responses",
  "gemini",
];

const OPERATIONS = Object.keys(OPERATION_META);
const ERROR_CLASSES = Object.keys(ERROR_CLASS_META);

const PAGE_SIZE = 20;
const EMPTY_LOG_ITEMS: RequestLogSummary[] = [];
const LOG_CORE_ROW_MODEL = getCoreRowModel<RequestLogSummary>();
const getLogRowId = (r: RequestLogSummary) => r.id;
const logColumnHelper = createColumnHelper<RequestLogSummary>();

export function LogsPage() {
  const [status, setStatus] = useState<StatusFilter>("all");
  const [protocol, setProtocol] = useState<string>("all");
  const [operation, setOperation] = useState<string>("all");
  const [groupId, setGroupId] = useState<string>("all");
  const [upstreamId, setUpstreamId] = useState<string>("all");
  const [errorClass, setErrorClass] = useState<string>("all");
  const [modelSearch, setModelSearch] = useState<string>("");
  const [keywordQuery, setKeywordQuery] = useState<string>("");
  const [page, setPage] = useState<number>(1);
  const [selectedLogId, setSelectedLogId] = useState<string | null>(null);

  const groupsQuery = useQuery({
    queryKey: ["groups"],
    queryFn: async () => {
      const res = await apiClient.GET("/groups");
      return unwrapData(res);
    },
  });

  const upstreamsQuery = useQuery({
    queryKey: ["upstreams"],
    queryFn: async () => {
      const res = await apiClient.GET("/upstreams");
      return unwrapData(res);
    },
  });

  const logsQuery = useQuery({
    queryKey: [
      "logs",
      page,
      status,
      protocol,
      operation,
      groupId,
      upstreamId,
      errorClass,
      modelSearch,
      keywordQuery,
    ],
    queryFn: async () => {
      const res = await apiClient.GET("/logs", {
        params: {
          query: {
            page,
            pageSize: PAGE_SIZE,
            status,
            protocol: protocol === "all" ? undefined : protocol,
            operation: operation === "all" ? undefined : operation,
            groupId: groupId === "all" ? undefined : groupId,
            upstreamId: upstreamId === "all" ? undefined : upstreamId,
            errorClass: errorClass === "all" ? undefined : errorClass,
            model: modelSearch.trim() || undefined,
            q: keywordQuery.trim() || undefined,
          },
        },
      });
      return unwrapData(res);
    },
    placeholderData: keepPreviousData,
    refetchInterval: 8_000,
  });

  const hasActiveFilters =
    status !== "all" ||
    protocol !== "all" ||
    operation !== "all" ||
    groupId !== "all" ||
    upstreamId !== "all" ||
    errorClass !== "all" ||
    modelSearch.trim().length > 0 ||
    keywordQuery.trim().length > 0;

  const resetFilters = () => {
    setStatus("all");
    setProtocol("all");
    setOperation("all");
    setGroupId("all");
    setUpstreamId("all");
    setErrorClass("all");
    setModelSearch("");
    setKeywordQuery("");
    setPage(1);
  };

  const upstreamNameById = useMemo(() => {
    const map = new Map<string, string>();
    for (const u of upstreamsQuery.data?.items ?? []) {
      map.set(u.id, u.name);
    }
    return map;
  }, [upstreamsQuery.data?.items]);

  const keyNameById = useMemo(() => {
    const map = new Map<string, string>();
    for (const u of upstreamsQuery.data?.items ?? []) {
      for (const k of u.keys ?? []) {
        map.set(k.id, k.name);
      }
    }
    return map;
  }, [upstreamsQuery.data?.items]);

  const groupNameById = useMemo(() => {
    const map = new Map<string, string>();
    for (const g of groupsQuery.data?.items ?? []) {
      map.set(g.id, g.name);
    }
    return map;
  }, [groupsQuery.data?.items]);

  const columns = useMemo(
    () => [
      logColumnHelper.accessor("createdAt", {
        header: "时间 / 请求 ID",
        cell: (info) => {
          const row = info.row.original;
          return (
            <div className="flex flex-col gap-0.5 text-xs tabular-nums">
              <span className="font-medium text-foreground">
                {formatDateTime(row.createdAt)}
              </span>
              <code className="font-mono text-[11px] text-muted">
                {row.id.slice(0, 12)}
              </code>
            </div>
          );
        },
      }),
      logColumnHelper.accessor("requestedModel", {
        header: "模型 / 操作",
        cell: (info) => {
          const row = info.row.original;
          return (
            <div className="flex flex-col gap-0.5 text-xs">
              <div className="flex flex-wrap items-center gap-1.5">
                <span className="font-mono font-medium text-foreground">
                  {row.requestedModel || "—"}
                </span>
                {row.operation && (
                  <Chip size="sm" variant="soft" color="default">
                    {formatOperationLabel(row.operation)}
                  </Chip>
                )}
              </div>
              {row.upstreamModel && row.upstreamModel !== row.requestedModel && (
                <span className="font-mono text-[11px] text-muted">
                  → {row.upstreamModel}
                </span>
              )}
            </div>
          );
        },
      }),
      logColumnHelper.accessor("inboundProtocol", {
        header: "协议 / 模式",
        cell: (info) => {
          const row = info.row.original;
          return (
            <div className="flex flex-wrap items-center gap-1">
              <ProtocolChip protocol={row.inboundProtocol} />
              <Chip
                size="sm"
                variant="soft"
                color={row.isPassthrough ? "success" : "accent"}
              >
                {row.isPassthrough ? "直通" : "互转"}
              </Chip>
            </div>
          );
        },
      }),
      logColumnHelper.accessor("upstreamId", {
        header: "上游渠道",
        cell: (info) => {
          const row = info.row.original;
          if (!row.upstreamId) {
            return <span className="text-xs text-muted">—</span>;
          }
          const upstreamName =
            upstreamNameById.get(row.upstreamId) ?? row.upstreamId.slice(0, 12);
          const keyName = row.upstreamKeyId
            ? (keyNameById.get(row.upstreamKeyId) ??
              row.upstreamKeyId.slice(0, 10))
            : "";
          const showKeySublabel = Boolean(keyName && keyName !== upstreamName);
          return (
            <div className="flex flex-col gap-0.5 text-xs">
              <span
                className="max-w-[160px] truncate font-medium text-foreground"
                title={upstreamName}
              >
                {upstreamName}
              </span>
              {showKeySublabel && (
                <span
                  className="max-w-[160px] truncate text-[11px] text-muted"
                  title={keyName}
                >
                  {keyName}
                </span>
              )}
            </div>
          );
        },
      }),
      logColumnHelper.accessor("routingStrategy", {
        header: "策略 / 分组",
        cell: (info) => {
          const row = info.row.original;
          const groupLabel = row.groupId
            ? (groupNameById.get(row.groupId) ?? row.groupId.slice(0, 12))
            : "";
          return (
            <div className="flex flex-col items-start gap-0.5 text-xs">
              <StrategyChip strategy={info.getValue()} />
              {groupLabel && (
                <span
                  className="max-w-[140px] truncate text-[11px] text-muted"
                  title={groupLabel}
                >
                  {groupLabel}
                </span>
              )}
            </div>
          );
        },
      }),
      logColumnHelper.accessor("statusCode", {
        header: "状态 / 诊断摘要",
        cell: (info) => {
          const row = info.row.original;
          const ok =
            row.statusCode >= 200 && row.statusCode < 300 && !row.errorClass;
          const canceled =
            row.statusCode === 499 || row.errorClass === "client_canceled";
          return (
            <div className="flex flex-col gap-1">
              <div className="flex flex-wrap items-center gap-1">
                <Chip
                  size="sm"
                  variant="soft"
                  color={ok ? "success" : canceled ? "warning" : "danger"}
                  className="font-mono"
                >
                  {row.statusCode || "ERR"}
                </Chip>
                {row.rejectStage && (
                  <Chip size="sm" variant="soft" color="warning">
                    {formatRejectStageLabel(row.rejectStage)}
                  </Chip>
                )}
                {row.errorClass && !row.rejectStage && (
                  <Chip
                    size="sm"
                    variant="soft"
                    color={canceled ? "warning" : "danger"}
                  >
                    {formatErrorClassLabel(row.errorClass)}
                  </Chip>
                )}
                {row.attempts > 1 && (
                  <Chip
                    size="sm"
                    variant="soft"
                    color="warning"
                    className="tabular-nums"
                  >
                    {row.attempts} 次尝试
                  </Chip>
                )}
                {row.hedged && (
                  <Chip
                    size="sm"
                    variant="soft"
                    color={row.hedgeWon ? "success" : "warning"}
                  >
                    {row.hedgeWon ? "Hedge 胜" : "Hedge"}
                  </Chip>
                )}
                {row.cacheAffinityHit && (
                  <Chip size="sm" variant="soft" color="accent">
                    缓存亲和
                  </Chip>
                )}
              </div>
              {row.errorMessage && (
                <span className="max-w-[260px] truncate text-[11px] text-muted">
                  {row.errorMessage}
                </span>
              )}
            </div>
          );
        },
      }),
      logColumnHelper.accessor("ttftMs", {
        header: "TTFT / 总耗时",
        cell: (info) => {
          const row = info.row.original;
          return (
            <div className="flex flex-col text-xs tabular-nums">
              <span className="font-mono font-medium text-foreground">
                {formatMs(row.ttftMs)}
              </span>
              <span className="font-mono text-muted">
                共 {formatMs(row.totalMs)}
              </span>
            </div>
          );
        },
      }),
      logColumnHelper.accessor("inputTokens", {
        header: "Token / 成本",
        cell: (info) => {
          const row = info.row.original;
          const cacheRate = computeLogCacheHitRate(row);
          return (
            <div className="flex flex-col text-xs tabular-nums">
              <span className="font-mono text-foreground">
                {formatCompactNumber(row.inputTokens)} /{" "}
                {formatCompactNumber(row.outputTokens)}
                {row.cacheReadTokens > 0 && (
                  <span className="ml-1 text-success">
                    (读 {formatCompactNumber(row.cacheReadTokens)})
                  </span>
                )}
              </span>
              <span className="font-mono text-muted">
                {formatUsd(row.estimatedCostUsd)}
                {cacheRate !== null && (
                  <span className={cacheRate > 0 ? "text-success" : undefined}>
                    {" · "}缓存 {cacheRate > 0 ? formatRatioPct(cacheRate, 1) : "0%"}
                  </span>
                )}
              </span>
            </div>
          );
        },
      }),
    ],
    [upstreamNameById, keyNameById, groupNameById],
  );

  const rawItems = logsQuery.data?.items;
  const items = rawItems && rawItems.length > 0 ? rawItems : EMPTY_LOG_ITEMS;
  const total = logsQuery.data?.total ?? 0;
  const pageCount = Math.max(1, Math.ceil(total / PAGE_SIZE));

  const table = useReactTable({
    data: items,
    columns,
    getRowId: getLogRowId,
    getCoreRowModel: LOG_CORE_ROW_MODEL,
  });

  const visiblePages = useMemo(() => {
    const pages: number[] = [];
    const maxPages = Math.min(pageCount, 7);
    const startPage = Math.max(
      1,
      Math.min(page - 3, Math.max(1, pageCount - 6)),
    );
    for (let i = 0; i < maxPages; i += 1) {
      const p = startPage + i;
      if (p <= pageCount) pages.push(p);
    }
    return pages;
  }, [page, pageCount]);

  return (
    <div className="flex flex-col gap-5">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h1 className="text-xl font-semibold tracking-tight text-foreground">
            请求日志
          </h1>
          <p className="mt-0.5 text-sm text-muted">
            全链路报错排障工作台：按状态、操作类型、上游渠道、错误分类与 Request ID 快速定位异常并导出脱敏诊断包
          </p>
        </div>

        <div className="flex items-center gap-2">
          {hasActiveFilters && (
            <Button size="sm" variant="tertiary" onPress={resetFilters}>
              <Xmark className="size-3.5" />
              清空筛选
            </Button>
          )}
          <Button
            size="sm"
            variant="secondary"
            isPending={logsQuery.isFetching}
            onPress={() => void logsQuery.refetch()}
          >
            <ArrowsRotateRight className="size-3.5" />
            刷新日志
          </Button>
        </div>
      </div>

      {/* Filters Card */}
      <Card className="border border-border/80 bg-surface p-4 shadow-xs">
        <div className="flex flex-col gap-3">
          <SegmentedTabs
            ariaLabel="按请求状态筛选"
            items={STATUS_TABS}
            value={status}
            onChange={(next) => {
              setStatus(next);
              setPage(1);
            }}
          />

          <div className="grid grid-cols-1 gap-2 sm:grid-cols-2 lg:grid-cols-4">
            <Select
              aria-label="协议筛选"
              fullWidth
              value={protocol}
              onChange={(v) => {
                setProtocol(v ? String(v) : "all");
                setPage(1);
              }}
            >
              <Select.Trigger>
                <Select.Value />
                <Select.Indicator />
              </Select.Trigger>
              <Select.Popover>
                <ListBox>
                  <ListBox.Item id="all" textValue="全部协议">
                    全部协议
                    <ListBox.ItemIndicator />
                  </ListBox.Item>
                  {PROTOCOLS.map((p) => (
                    <ListBox.Item
                      key={p}
                      id={p}
                      textValue={PROTOCOL_META[p].short}
                    >
                      {PROTOCOL_META[p].short}
                      <ListBox.ItemIndicator />
                    </ListBox.Item>
                  ))}
                </ListBox>
              </Select.Popover>
            </Select>

            <Select
              aria-label="操作类型筛选"
              fullWidth
              value={operation}
              onChange={(v) => {
                setOperation(v ? String(v) : "all");
                setPage(1);
              }}
            >
              <Select.Trigger>
                <Select.Value />
                <Select.Indicator />
              </Select.Trigger>
              <Select.Popover>
                <ListBox>
                  <ListBox.Item id="all" textValue="全部操作类型">
                    全部操作类型
                    <ListBox.ItemIndicator />
                  </ListBox.Item>
                  {OPERATIONS.map((op) => (
                    <ListBox.Item
                      key={op}
                      id={op}
                      textValue={OPERATION_META[op] ?? op}
                    >
                      {OPERATION_META[op] ?? op}
                      <ListBox.ItemIndicator />
                    </ListBox.Item>
                  ))}
                </ListBox>
              </Select.Popover>
            </Select>

            <Select
              aria-label="分组筛选"
              fullWidth
              value={groupId}
              onChange={(v) => {
                setGroupId(v ? String(v) : "all");
                setPage(1);
              }}
            >
              <Select.Trigger>
                <Select.Value />
                <Select.Indicator />
              </Select.Trigger>
              <Select.Popover>
                <ListBox>
                  <ListBox.Item id="all" textValue="全部分组">
                    全部分组
                    <ListBox.ItemIndicator />
                  </ListBox.Item>
                  {(groupsQuery.data?.items ?? []).map((g) => (
                    <ListBox.Item key={g.id} id={g.id} textValue={g.name}>
                      {g.name}
                      <ListBox.ItemIndicator />
                    </ListBox.Item>
                  ))}
                </ListBox>
              </Select.Popover>
            </Select>

            <Select
              aria-label="上游渠道筛选"
              fullWidth
              value={upstreamId}
              onChange={(v) => {
                setUpstreamId(v ? String(v) : "all");
                setPage(1);
              }}
            >
              <Select.Trigger>
                <Select.Value />
                <Select.Indicator />
              </Select.Trigger>
              <Select.Popover>
                <ListBox>
                  <ListBox.Item id="all" textValue="全部上游渠道">
                    全部上游渠道
                    <ListBox.ItemIndicator />
                  </ListBox.Item>
                  {(upstreamsQuery.data?.items ?? []).map((u) => (
                    <ListBox.Item key={u.id} id={u.id} textValue={u.name}>
                      {u.name}
                      <ListBox.ItemIndicator />
                    </ListBox.Item>
                  ))}
                </ListBox>
              </Select.Popover>
            </Select>

            <Select
              aria-label="错误类型筛选"
              fullWidth
              value={errorClass}
              onChange={(v) => {
                setErrorClass(v ? String(v) : "all");
                setPage(1);
              }}
            >
              <Select.Trigger>
                <Select.Value />
                <Select.Indicator />
              </Select.Trigger>
              <Select.Popover>
                <ListBox>
                  <ListBox.Item id="all" textValue="全部错误类型">
                    全部错误类型
                    <ListBox.ItemIndicator />
                  </ListBox.Item>
                  {ERROR_CLASSES.map((ec) => (
                    <ListBox.Item
                      key={ec}
                      id={ec}
                      textValue={ERROR_CLASS_META[ec] ?? ec}
                    >
                      {ERROR_CLASS_META[ec] ?? ec}
                      <ListBox.ItemIndicator />
                    </ListBox.Item>
                  ))}
                </ListBox>
              </Select.Popover>
            </Select>

            <SearchField
              aria-label="按模型筛选"
              value={modelSearch}
              onChange={(val) => {
                setModelSearch(val);
                setPage(1);
              }}
              fullWidth
            >
              <SearchField.Group>
                <SearchField.SearchIcon />
                <SearchField.Input placeholder="模型名…" />
                <SearchField.ClearButton />
              </SearchField.Group>
            </SearchField>

            <SearchField
              aria-label="搜索 Request ID 或报错关键词"
              className="sm:col-span-2 lg:col-span-2"
              value={keywordQuery}
              onChange={(val) => {
                setKeywordQuery(val);
                setPage(1);
              }}
              fullWidth
            >
              <SearchField.Group>
                <SearchField.SearchIcon />
                <SearchField.Input placeholder="Request ID / 报错关键词…" />
                <SearchField.ClearButton />
              </SearchField.Group>
            </SearchField>
          </div>
        </div>
      </Card>

      {logsQuery.isError && (
        <Alert status="danger">
          <Alert.Indicator />
          <Alert.Content>
            <Alert.Title>加载请求日志失败</Alert.Title>
            <Alert.Description>
              {(logsQuery.error as Error).message}
            </Alert.Description>
          </Alert.Content>
        </Alert>
      )}

      {/* Paginated Server-side Logs Table */}
      <Card className="border border-border/80 bg-surface p-4 shadow-xs">
        <Table variant="secondary">
          <Table.ScrollContainer>
            <Table.Content
              aria-label="请求日志列表"
              className="min-w-[1060px]"
              selectionMode="none"
            >
              <Table.Header>
                {table.getHeaderGroups()[0]?.headers.map((header, idx) => (
                  <Table.Column
                    key={header.id}
                    id={header.id}
                    isRowHeader={idx === 0}
                  >
                    {flexRender(
                      header.column.columnDef.header,
                      header.getContext(),
                    )}
                  </Table.Column>
                ))}
              </Table.Header>
              <Table.Body
                renderEmptyState={() => (
                  <div className="flex flex-col items-center gap-2 py-10 text-sm text-muted">
                    <ListTimeline className="size-6 text-muted" />
                    <span>当前筛选条件下暂无请求日志</span>
                  </div>
                )}
              >
                {table.getRowModel().rows.map((row) => (
                  <Table.Row
                    key={row.id}
                    id={row.id}
                    className="cursor-pointer"
                    onAction={() => setSelectedLogId(row.original.id)}
                  >
                    {row.getVisibleCells().map((cell) => (
                      <Table.Cell
                        key={cell.id}
                        onClick={() => setSelectedLogId(row.original.id)}
                      >
                        {flexRender(
                          cell.column.columnDef.cell,
                          cell.getContext(),
                        )}
                      </Table.Cell>
                    ))}
                  </Table.Row>
                ))}
              </Table.Body>
            </Table.Content>
          </Table.ScrollContainer>

          <Table.Footer>
            <Pagination size="sm" className="w-full justify-between">
              <Pagination.Summary>
                共 {total.toLocaleString("zh-CN")} 条日志 · 第 {page}/{pageCount} 页
              </Pagination.Summary>
              <Pagination.Content>
                <Pagination.Item>
                  <Pagination.Previous
                    isDisabled={page <= 1}
                    onPress={() => setPage((p) => Math.max(1, p - 1))}
                  >
                    <Pagination.PreviousIcon />
                    上一页
                  </Pagination.Previous>
                </Pagination.Item>
                {visiblePages.map((p) => (
                  <Pagination.Item key={p}>
                    <Pagination.Link
                      isActive={p === page}
                      onPress={() => setPage(p)}
                    >
                      {p}
                    </Pagination.Link>
                  </Pagination.Item>
                ))}
                <Pagination.Item>
                  <Pagination.Next
                    isDisabled={page >= pageCount}
                    onPress={() => setPage((p) => Math.min(pageCount, p + 1))}
                  >
                    下一页
                    <Pagination.NextIcon />
                  </Pagination.Next>
                </Pagination.Item>
              </Pagination.Content>
            </Pagination>
          </Table.Footer>
        </Table>
      </Card>

      {/* Shared Wide Microscope & Forensics Drawer */}
      <RequestLogDetailDrawer
        logId={selectedLogId}
        onClose={() => setSelectedLogId(null)}
      />
    </div>
  );
}
