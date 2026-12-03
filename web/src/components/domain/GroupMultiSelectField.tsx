import { useMemo, useState } from "react";
import {
  Button,
  Checkbox,
  Chip,
  Description,
  Label,
  SearchField,
  Surface,
} from "@heroui/react";
import { Xmark } from "@gravity-ui/icons";
import type { RouteGroupView } from "../../api/client";
import { formatGroupDisplayLabel } from "../../lib/format";

export interface GroupMultiSelectFieldProps {
  groups: RouteGroupView[];
  value: string[];
  onChange: (next: string[]) => void;
  label?: string;
  description?: string;
  emptySelectionText?: string;
  clearButtonLabel?: string;
}

export function GroupMultiSelectField({
  groups,
  value,
  onChange,
  label = "路由分组",
  description,
  emptySelectionText = "未限制分组",
  clearButtonLabel = "清空选择",
}: GroupMultiSelectFieldProps) {
  const [keyword, setKeyword] = useState("");

  const selectedSet = useMemo(() => new Set(value), [value]);
  const groupById = useMemo(
    () => new Map(groups.map((g) => [g.id, g])),
    [groups],
  );

  const filteredGroups = useMemo(() => {
    const q = keyword.trim().toLowerCase();
    const matched = groups.filter((g) => {
      if (!q) return true;
      const hay = `${g.name} ${g.slug} ${g.description ?? ""}`.toLowerCase();
      return hay.includes(q);
    });
    return [...matched].sort((a, b) => {
      const aSelected = selectedSet.has(a.id) ? 0 : 1;
      const bSelected = selectedSet.has(b.id) ? 0 : 1;
      return aSelected - bSelected;
    });
  }, [groups, keyword, selectedSet]);

  const toggleGroup = (groupId: string, nextChecked?: boolean) => {
    const currentlySelected = selectedSet.has(groupId);
    const shouldSelect = nextChecked ?? !currentlySelected;
    if (shouldSelect) {
      if (currentlySelected) return;
      onChange([...value, groupId]);
    } else {
      onChange(value.filter((id) => id !== groupId));
    }
  };

  return (
    <div className="flex flex-col gap-2">
      <div className="flex flex-wrap items-start justify-between gap-2">
        <div className="min-w-0">
          <Label className="text-sm font-medium text-foreground">{label}</Label>
          {description && (
            <Description className="text-xs">{description}</Description>
          )}
        </div>

        <div className="flex items-center gap-2 shrink-0">
          <span
            className="text-xs text-muted tabular-nums whitespace-nowrap"
            data-testid="group-multi-select-count"
          >
            {value.length > 0
              ? `已选 ${value.length} / 共 ${groups.length} 个分组`
              : `${emptySelectionText} · 共 ${groups.length} 个分组`}
          </span>
          {value.length > 0 && (
            <Button
              size="sm"
              variant="ghost"
              className="h-7 px-2 text-xs whitespace-nowrap"
              onPress={() => onChange([])}
            >
              {clearButtonLabel}
            </Button>
          )}
        </div>
      </div>

      {groups.length === 0 ? (
        <div className="rounded-xl border border-dashed border-border/70 px-3 py-4 text-center text-xs text-muted">
          暂无本地路由分组
        </div>
      ) : (
        <Surface
          variant="secondary"
          className="flex flex-col gap-2.5 rounded-xl border border-border/75 p-3"
        >
          {groups.length > 6 && (
            <SearchField
              aria-label={`搜索${label}`}
              fullWidth
              variant="secondary"
              value={keyword}
              onChange={setKeyword}
            >
              <SearchField.Group>
                <SearchField.SearchIcon />
                <SearchField.Input placeholder="按分组名称或标识实时筛选…" />
                <SearchField.ClearButton />
              </SearchField.Group>
            </SearchField>
          )}

          {value.length > 0 && (
            <div className="flex flex-wrap items-center gap-1.5 border-b border-border/60 pb-2">
              {value.map((gid) => {
                const group = groupById.get(gid);
                const chipLabel = group
                  ? formatGroupDisplayLabel(group.name, group.slug)
                  : gid;
                return (
                  <Chip
                    key={gid}
                    size="sm"
                    variant="soft"
                    color="accent"
                    className="max-w-full"
                  >
                    <span className="inline-flex items-center gap-1">
                      <span className="truncate">{chipLabel}</span>
                      <button
                        type="button"
                        aria-label={`移除分组 ${chipLabel}`}
                        className="inline-flex cursor-pointer items-center rounded-full p-0.5 text-muted transition-colors hover:bg-accent/20 hover:text-foreground"
                        onClick={() => toggleGroup(gid, false)}
                      >
                        <Xmark className="size-3" />
                      </button>
                    </span>
                  </Chip>
                );
              })}
            </div>
          )}

          {filteredGroups.length === 0 ? (
            <div className="rounded-lg border border-dashed border-border/70 px-3 py-4 text-center text-xs text-muted">
              没有匹配「{keyword.trim()}」的路由分组
            </div>
          ) : (
            <div
              className="flex max-h-52 flex-col gap-0.5 overflow-y-auto pr-1"
              data-testid="group-multi-select-list"
            >
              {filteredGroups.map((g) => {
                const checked = selectedSet.has(g.id);
                const showDistinctSlug =
                  Boolean(g.slug.trim()) && g.slug.trim() !== g.name.trim();
                return (
                  <Checkbox
                    key={g.id}
                    variant="secondary"
                    isSelected={checked}
                    onChange={(next) => toggleGroup(g.id, next)}
                    className="w-full"
                  >
                    <Checkbox.Content className="flex w-full cursor-pointer items-center justify-between gap-2 rounded-lg px-2 py-1.5 transition-colors hover:bg-default/60">
                      <div className="flex min-w-0 items-center gap-2">
                        <Checkbox.Control>
                          <Checkbox.Indicator />
                        </Checkbox.Control>
                        <span className="truncate text-xs font-medium text-foreground">
                          {g.name}
                        </span>
                        {showDistinctSlug && (
                          <span className="truncate font-mono text-[11px] text-muted">
                            {g.slug}
                          </span>
                        )}
                      </div>
                      <div className="flex shrink-0 items-center gap-1.5">
                        {!g.enabled && (
                          <span className="rounded bg-warning/15 px-1.5 py-0.5 text-[10px] text-warning whitespace-nowrap">
                            已停用
                          </span>
                        )}
                        <span className="rounded bg-default/70 px-1.5 py-0.5 text-[11px] text-muted tabular-nums whitespace-nowrap">
                          {g.effectiveKeyCount ?? 0} 密钥
                        </span>
                      </div>
                    </Checkbox.Content>
                  </Checkbox>
                );
              })}
            </div>
          )}
        </Surface>
      )}
    </div>
  );
}
