import { useMemo, useState, type ReactNode } from "react";
import {
  flexRender,
  getCoreRowModel,
  getPaginationRowModel,
  getSortedRowModel,
  useReactTable,
  type ColumnDef,
  type SortingState,
} from "@tanstack/react-table";
import { AnimatePresence, motion, useReducedMotion } from "motion/react";
import {
  Button,
  Checkbox,
  Pagination,
  Table,
  type Selection,
  type SortDescriptor,
} from "@heroui/react";

function toSortDescriptor(sorting: SortingState): SortDescriptor | undefined {
  const first = sorting[0];
  if (!first) return undefined;
  return {
    column: first.id,
    direction: first.desc ? "descending" : "ascending",
  };
}

function toSortingState(descriptor: SortDescriptor): SortingState {
  return [
    {
      id: String(descriptor.column),
      desc: descriptor.direction === "descending",
    },
  ];
}

export interface DataTableProps<TData> {
  ariaLabel: string;
  data: TData[];
  // eslint-disable-next-line @typescript-eslint/no-explicit-any
  columns: ColumnDef<TData, any>[];
  getRowId: (row: TData) => string;
  pageSize?: number;
  variant?: "primary" | "secondary";
  selectable?: boolean;
  emptyState?: ReactNode;
  minWidthClassName?: string;
  onRowClick?: (row: TData) => void;
  renderBatchActions?: (selectedRows: TData[], clearSelection: () => void) => ReactNode;
}

const EMPTY_TABLE_DATA: never[] = [];
const CORE_ROW_MODEL = getCoreRowModel();
const SORTED_ROW_MODEL = getSortedRowModel();
const PAGINATION_ROW_MODEL = getPaginationRowModel();

export function DataTable<TData>({
  ariaLabel,
  data,
  columns,
  getRowId,
  pageSize = 10,
  variant = "primary",
  selectable = false,
  emptyState,
  minWidthClassName = "min-w-[680px]",
  onRowClick,
  renderBatchActions,
}: DataTableProps<TData>) {
  const prefersReducedMotion = useReducedMotion();
  const [sorting, setSorting] = useState<SortingState>([]);
  const [selectedKeys, setSelectedKeys] = useState<Selection>(new Set());
  const stableData = data.length === 0 ? (EMPTY_TABLE_DATA as TData[]) : data;

  const table = useReactTable({
    data: stableData,
    columns,
    getRowId,
    state: { sorting },
    onSortingChange: setSorting,
    getCoreRowModel: CORE_ROW_MODEL,
    getSortedRowModel: SORTED_ROW_MODEL,
    getPaginationRowModel: PAGINATION_ROW_MODEL,
    initialState: {
      pagination: {
        pageIndex: 0,
        pageSize,
      },
    },
  });

  const sortDescriptor = useMemo(() => toSortDescriptor(sorting), [sorting]);
  const rows = table.getRowModel().rows;
  const pageIndex = table.getState().pagination.pageIndex;
  const pageCount = table.getPageCount();
  const totalCount = data.length;
  const start = totalCount === 0 ? 0 : pageIndex * pageSize + 1;
  const end = Math.min((pageIndex + 1) * pageSize, totalCount);

  const selectedRows = useMemo(() => {
    if (!selectable) return [];
    if (selectedKeys === "all") return data;
    const ids = new Set(Array.from(selectedKeys).map(String));
    return data.filter((item) => ids.has(getRowId(item)));
  }, [data, getRowId, selectable, selectedKeys]);

  const clearSelection = () => setSelectedKeys(new Set());

  const visiblePages = useMemo(() => {
    const pages: number[] = [];
    const maxPages = Math.min(pageCount, 7);
    const startPage = Math.max(1, Math.min(pageIndex + 1 - 3, Math.max(1, pageCount - 6)));
    for (let i = 0; i < maxPages; i += 1) {
      const p = startPage + i;
      if (p <= pageCount) pages.push(p);
    }
    return pages;
  }, [pageCount, pageIndex]);

  return (
    <>
      <Table variant={variant}>
        <Table.ScrollContainer>
          <Table.Content
            aria-label={ariaLabel}
            className={minWidthClassName}
            sortDescriptor={sortDescriptor}
            onSortChange={(d) => setSorting(toSortingState(d))}
            selectionMode={selectable ? "multiple" : "none"}
            selectedKeys={selectable ? selectedKeys : undefined}
            onSelectionChange={selectable ? setSelectedKeys : undefined}
          >
            <Table.Header>
              {selectable && (
                <Table.Column id="__select" className="w-10 pe-0">
                  <Checkbox aria-label="全选" slot="selection">
                    <Checkbox.Content>
                      <Checkbox.Control>
                        <Checkbox.Indicator />
                      </Checkbox.Control>
                    </Checkbox.Content>
                  </Checkbox>
                </Table.Column>
              )}
              {table.getHeaderGroups()[0]?.headers.map((header, idx) => (
                <Table.Column
                  key={header.id}
                  id={header.id}
                  allowsSorting={header.column.getCanSort()}
                  isRowHeader={idx === 0}
                >
                  {({ sortDirection }) =>
                    header.column.getCanSort() ? (
                      <Table.SortableColumnHeader sortDirection={sortDirection}>
                        {flexRender(header.column.columnDef.header, header.getContext())}
                      </Table.SortableColumnHeader>
                    ) : (
                      flexRender(header.column.columnDef.header, header.getContext())
                    )
                  }
                </Table.Column>
              ))}
            </Table.Header>
            <Table.Body
              renderEmptyState={() => (
                <div className="py-10 text-center text-sm text-muted">
                  {emptyState ?? "暂无数据"}
                </div>
              )}
            >
              {rows.map((row) => (
                <Table.Row
                  key={row.id}
                  id={row.id}
                  className={onRowClick ? "cursor-pointer" : undefined}
                  onAction={onRowClick ? () => onRowClick(row.original) : undefined}
                >
                  {selectable && (
                    <Table.Cell className="w-10 pe-0">
                      <Checkbox
                        aria-label={`选择 ${row.id}`}
                        slot="selection"
                        variant="secondary"
                      >
                        <Checkbox.Content>
                          <Checkbox.Control>
                            <Checkbox.Indicator />
                          </Checkbox.Control>
                        </Checkbox.Content>
                      </Checkbox>
                    </Table.Cell>
                  )}
                  {row.getVisibleCells().map((cell) => (
                    <Table.Cell
                      key={cell.id}
                      onClick={onRowClick ? () => onRowClick(row.original) : undefined}
                    >
                      {flexRender(cell.column.columnDef.cell, cell.getContext())}
                    </Table.Cell>
                  ))}
                </Table.Row>
              ))}
            </Table.Body>
          </Table.Content>
        </Table.ScrollContainer>

        {pageCount > 1 && (
          <Table.Footer>
            <Pagination size="sm" className="w-full justify-between">
              <Pagination.Summary>
                第 {start}-{end} 条，共 {totalCount} 条
              </Pagination.Summary>
              <Pagination.Content>
                <Pagination.Item>
                  <Pagination.Previous
                    isDisabled={!table.getCanPreviousPage()}
                    onPress={() => table.previousPage()}
                  >
                    <Pagination.PreviousIcon />
                    上一页
                  </Pagination.Previous>
                </Pagination.Item>
                {visiblePages.map((p) => (
                  <Pagination.Item key={p}>
                    <Pagination.Link
                      isActive={p === pageIndex + 1}
                      onPress={() => table.setPageIndex(p - 1)}
                    >
                      {p}
                    </Pagination.Link>
                  </Pagination.Item>
                ))}
                <Pagination.Item>
                  <Pagination.Next
                    isDisabled={!table.getCanNextPage()}
                    onPress={() => table.nextPage()}
                  >
                    下一页
                    <Pagination.NextIcon />
                  </Pagination.Next>
                </Pagination.Item>
              </Pagination.Content>
            </Pagination>
          </Table.Footer>
        )}
      </Table>

      {/* Bottom Floating Batch Action Bar */}
      <AnimatePresence>
        {selectable && selectedRows.length > 0 && renderBatchActions && (
          <motion.div
            className="floating-action-bar"
            initial={prefersReducedMotion ? { opacity: 1 } : { opacity: 0, y: 20 }}
            animate={{ opacity: 1, y: 0 }}
            exit={prefersReducedMotion ? { opacity: 0 } : { opacity: 0, y: 20 }}
            transition={{ duration: 0.18, ease: [0.25, 0.46, 0.45, 0.94] }}
          >
            <div className="floating-action-bar__inner">
              <span className="text-sm font-medium text-foreground tabular-nums">
                已选择 {selectedRows.length} 项
              </span>
              <div className="h-4 w-px bg-separator" />
              <div className="flex items-center gap-1.5">
                {renderBatchActions(selectedRows, clearSelection)}
              </div>
              <Button size="sm" variant="ghost" onPress={clearSelection}>
                取消选择
              </Button>
            </div>
          </motion.div>
        )}
      </AnimatePresence>
    </>
  );
}
