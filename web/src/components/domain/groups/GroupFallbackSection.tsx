import {
  Button,
  Chip,
  Input,
  ListBox,
  SearchField,
  Select,
  TextField,
} from "@heroui/react";
import { ArrowDown, ArrowUp, Plus, TrashBin, Xmark } from "@gravity-ui/icons";
import type { RouteGroupView } from "../../../api/client";
import { formatGroupDisplayLabel } from "../../../lib/format";
import type { GroupEditorState } from "./groupTypes";

export interface GroupFallbackSectionProps {
  editor: GroupEditorState;
  updateEditor: (updater: (prev: GroupEditorState) => GroupEditorState) => void;
  totalGroupsCount: number;
  groupById: Map<string, RouteGroupView>;
  availableFallbackGroups: RouteGroupView[];
  fallbackSearch: string;
  onFallbackSearchChange: (val: string) => void;
  addFallbackGroupId: string;
  onAddFallbackGroupIdChange: (val: string) => void;
  onAddFallbackGroup: () => void;
}

export function GroupFallbackSection({
  editor,
  updateEditor,
  totalGroupsCount,
  groupById,
  availableFallbackGroups,
  fallbackSearch,
  onFallbackSearchChange,
  addFallbackGroupId,
  onAddFallbackGroupIdChange,
  onAddFallbackGroup,
}: GroupFallbackSectionProps) {
  return (
    <>
      {/* Cross-group Overflow Chain */}
      <div className="flex flex-col gap-2.5 rounded-xl border border-border/70 bg-surface-secondary/40 p-4">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div>
            <h4 className="text-sm font-semibold text-foreground">
              跨分组溢出链 ({editor.fallbackGroupIds.length})
            </h4>
            <p className="text-xs text-muted">
              当本分组无可用密钥或全部冷却时，按顺序依次溢出至下方主备兜底分组
            </p>
          </div>

          {(availableFallbackGroups.length > 0 || fallbackSearch.trim() !== "") && (
            <div className="flex flex-wrap items-center gap-2">
              {totalGroupsCount > 8 && (
                <SearchField
                  aria-label="筛选兜底分组"
                  variant="secondary"
                  className="w-[160px]"
                  value={fallbackSearch}
                  onChange={onFallbackSearchChange}
                >
                  <SearchField.Group>
                    <SearchField.SearchIcon />
                    <SearchField.Input placeholder="筛选兜底…" />
                    <SearchField.ClearButton />
                  </SearchField.Group>
                </SearchField>
              )}
              <Select
                aria-label="选择要添加的溢出兜底分组"
                placeholder="添加兜底分组…"
                className="w-[210px]"
                value={addFallbackGroupId || null}
                onChange={(v) => onAddFallbackGroupIdChange(v ? String(v) : "")}
              >
                <Select.Trigger>
                  <Select.Value />
                  <Select.Indicator />
                </Select.Trigger>
                <Select.Popover>
                  <ListBox className="max-h-64 overflow-y-auto">
                    {availableFallbackGroups.map((g) => {
                      const label = formatGroupDisplayLabel(g.name, g.slug);
                      return (
                        <ListBox.Item key={g.id} id={g.id} textValue={label}>
                          {label}
                          <ListBox.ItemIndicator />
                        </ListBox.Item>
                      );
                    })}
                  </ListBox>
                </Select.Popover>
              </Select>
              <Button
                size="sm"
                variant="secondary"
                isDisabled={!addFallbackGroupId}
                onPress={onAddFallbackGroup}
              >
                <Plus className="size-3.5" />
                加入溢出链
              </Button>
            </div>
          )}
        </div>

        {editor.fallbackGroupIds.length === 0 ? (
          <div className="rounded-lg border border-dashed border-border/70 px-3 py-2.5 text-xs text-muted">
            未配置跨分组溢出链（本分组无可用密钥时直接返回失败）
          </div>
        ) : (
          <div className="flex flex-wrap items-center gap-2">
            {editor.fallbackGroupIds.map((gid, idx) => {
              const target = groupById.get(gid);
              const showDistinctSlug =
                target && target.slug.trim() !== target.name.trim();
              return (
                <div
                  key={gid}
                  className="inline-flex items-center gap-1.5 rounded-xl border border-accent/35 bg-surface px-2.5 py-1.5 text-xs shadow-2xs"
                >
                  <Chip size="sm" variant="soft" color="accent" className="font-mono">
                    #{idx + 1}
                  </Chip>
                  <span className="font-medium text-foreground">
                    {target?.name ?? gid}
                  </span>
                  {showDistinctSlug && (
                    <span className="font-mono text-[11px] text-muted">
                      ({target.slug})
                    </span>
                  )}
                  <div className="ml-1 flex items-center gap-0.5">
                    <Button
                      isIconOnly
                      size="sm"
                      variant="ghost"
                      className="size-6 min-w-6"
                      isDisabled={idx === 0}
                      aria-label={`上移溢出分组 ${target?.name ?? gid}`}
                      onPress={() =>
                        updateEditor((p) => {
                          const next = [...p.fallbackGroupIds];
                          const [moved] = next.splice(idx, 1);
                          next.splice(idx - 1, 0, moved!);
                          return { ...p, fallbackGroupIds: next };
                        })
                      }
                    >
                      <ArrowUp className="size-3" />
                    </Button>
                    <Button
                      isIconOnly
                      size="sm"
                      variant="ghost"
                      className="size-6 min-w-6"
                      isDisabled={idx === editor.fallbackGroupIds.length - 1}
                      aria-label={`下移溢出分组 ${target?.name ?? gid}`}
                      onPress={() =>
                        updateEditor((p) => {
                          const next = [...p.fallbackGroupIds];
                          const [moved] = next.splice(idx, 1);
                          next.splice(idx + 1, 0, moved!);
                          return { ...p, fallbackGroupIds: next };
                        })
                      }
                    >
                      <ArrowDown className="size-3" />
                    </Button>
                    <Button
                      isIconOnly
                      size="sm"
                      variant="ghost"
                      className="size-6 min-w-6"
                      aria-label={`移除溢出分组 ${target?.name ?? gid}`}
                      onPress={() =>
                        updateEditor((p) => ({
                          ...p,
                          fallbackGroupIds: p.fallbackGroupIds.filter((id) => id !== gid),
                        }))
                      }
                    >
                      <Xmark className="size-3 text-danger" />
                    </Button>
                  </div>
                </div>
              );
            })}
          </div>
        )}
      </div>

      {/* Model Fallbacks & Context Fallbacks Key-Value Editors */}
      <div className="grid grid-cols-1 gap-4 xl:grid-cols-2">
        {/* Cross-Model Fallback Chain */}
        <div className="flex flex-col gap-3 rounded-xl border border-border/70 bg-surface-secondary/40 p-4">
          <div className="flex items-center justify-between gap-2">
            <div>
              <h4 className="text-sm font-semibold text-foreground">跨模型降级链</h4>
              <p className="text-xs text-muted">
                原模型无可用候选时，按顺序尝试逗号分隔的备选降级模型
              </p>
            </div>
            <Button
              size="sm"
              variant="secondary"
              onPress={() =>
                updateEditor((p) => ({
                  ...p,
                  modelFallbackRows: [
                    ...p.modelFallbackRows,
                    { source: "", targetsText: "" },
                  ],
                }))
              }
            >
              <Plus className="size-3.5" />
              添加降级
            </Button>
          </div>

          {editor.modelFallbackRows.length === 0 ? (
            <div className="rounded-lg border border-dashed border-border/70 px-3 py-2.5 text-xs text-muted">
              暂无跨模型降级规则，例如将 claude-opus-4-1 降级为 claude-sonnet-4-20250514
            </div>
          ) : (
            <div className="flex flex-col gap-2">
              {editor.modelFallbackRows.map((row, idx) => (
                <div
                  key={idx}
                  className="grid grid-cols-1 items-center gap-2 sm:grid-cols-12"
                >
                  <div className="sm:col-span-5">
                    <TextField
                      fullWidth
                      aria-label={`跨模型降级原模型 ${idx + 1}`}
                      value={row.source}
                      onChange={(source) =>
                        updateEditor((p) => ({
                          ...p,
                          modelFallbackRows: p.modelFallbackRows.map((item, i) =>
                            i === idx ? { ...item, source } : item,
                          ),
                        }))
                      }
                    >
                      <Input
                        placeholder="原模型（如 claude-opus-4-1）"
                        className="font-mono text-xs"
                      />
                    </TextField>
                  </div>
                  <div className="sm:col-span-6">
                    <TextField
                      fullWidth
                      aria-label={`跨模型降级目标链 ${idx + 1}`}
                      value={row.targetsText}
                      onChange={(targetsText) =>
                        updateEditor((p) => ({
                          ...p,
                          modelFallbackRows: p.modelFallbackRows.map((item, i) =>
                            i === idx ? { ...item, targetsText } : item,
                          ),
                        }))
                      }
                    >
                      <Input
                        placeholder="降级目标链（逗号分隔）"
                        className="font-mono text-xs"
                      />
                    </TextField>
                  </div>
                  <div className="flex justify-end sm:col-span-1">
                    <Button
                      isIconOnly
                      size="sm"
                      variant="ghost"
                      aria-label={`删除降级规则 ${idx + 1}`}
                      onPress={() =>
                        updateEditor((p) => ({
                          ...p,
                          modelFallbackRows: p.modelFallbackRows.filter(
                            (_, i) => i !== idx,
                          ),
                        }))
                      }
                    >
                      <TrashBin className="size-3.5 text-danger" />
                    </Button>
                  </div>
                </div>
              ))}
            </div>
          )}
        </div>

        {/* Context Exceeded Large-Window Mapping */}
        <div className="flex flex-col gap-3 rounded-xl border border-border/70 bg-surface-secondary/40 p-4">
          <div className="flex items-center justify-between gap-2">
            <div>
              <h4 className="text-sm font-semibold text-foreground">
                上下文超限大窗口映射
              </h4>
              <p className="text-xs text-muted">
                上游返回上下文超限时，自动重写为更大上下文窗口的目标模型重试
              </p>
            </div>
            <Button
              size="sm"
              variant="secondary"
              onPress={() =>
                updateEditor((p) => ({
                  ...p,
                  contextFallbackRows: [
                    ...p.contextFallbackRows,
                    { source: "", target: "" },
                  ],
                }))
              }
            >
              <Plus className="size-3.5" />
              添加映射
            </Button>
          </div>

          {editor.contextFallbackRows.length === 0 ? (
            <div className="rounded-lg border border-dashed border-border/70 px-3 py-2.5 text-xs text-muted">
              暂无大窗口兜底映射，例如将 gpt-4o 映射至 gemini-2.5-pro
            </div>
          ) : (
            <div className="flex flex-col gap-2">
              {editor.contextFallbackRows.map((row, idx) => (
                <div
                  key={idx}
                  className="grid grid-cols-1 items-center gap-2 sm:grid-cols-12"
                >
                  <div className="sm:col-span-5">
                    <TextField
                      fullWidth
                      aria-label={`上下文超限源模型 ${idx + 1}`}
                      value={row.source}
                      onChange={(source) =>
                        updateEditor((p) => ({
                          ...p,
                          contextFallbackRows: p.contextFallbackRows.map((item, i) =>
                            i === idx ? { ...item, source } : item,
                          ),
                        }))
                      }
                    >
                      <Input
                        placeholder="触发模型（如 gpt-4o）"
                        className="font-mono text-xs"
                      />
                    </TextField>
                  </div>
                  <div className="sm:col-span-6">
                    <TextField
                      fullWidth
                      aria-label={`大窗口目标模型 ${idx + 1}`}
                      value={row.target}
                      onChange={(target) =>
                        updateEditor((p) => ({
                          ...p,
                          contextFallbackRows: p.contextFallbackRows.map((item, i) =>
                            i === idx ? { ...item, target } : item,
                          ),
                        }))
                      }
                    >
                      <Input
                        placeholder="大窗口模型（如 gemini-2.5-pro）"
                        className="font-mono text-xs"
                      />
                    </TextField>
                  </div>
                  <div className="flex justify-end sm:col-span-1">
                    <Button
                      isIconOnly
                      size="sm"
                      variant="ghost"
                      aria-label={`删除大窗口映射 ${idx + 1}`}
                      onPress={() =>
                        updateEditor((p) => ({
                          ...p,
                          contextFallbackRows: p.contextFallbackRows.filter(
                            (_, i) => i !== idx,
                          ),
                        }))
                      }
                    >
                      <TrashBin className="size-3.5 text-danger" />
                    </Button>
                  </div>
                </div>
              ))}
            </div>
          )}
        </div>
      </div>
    </>
  );
}
