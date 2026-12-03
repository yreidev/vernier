import { useEffect, useMemo, useRef, useState } from "react";
import {
  Button,
  Checkbox,
  Chip,
  Description,
  Input,
  Label,
  SearchField,
  Surface,
  TextField,
  toast,
} from "@heroui/react";
import {
  ArrowRotateLeft,
  ArrowsRotateRight,
  Plus,
  Xmark,
} from "@gravity-ui/icons";
import {
  apiClient,
  unwrapData,
  type FetchModelsPreviewRequest,
} from "../../api/client";
import { parseCsvList, summarizeErrorText } from "../../lib/format";

export type ModelVendorCategory = "all" | "claude" | "openai" | "gemini" | "other";

const VENDOR_FILTERS: { id: ModelVendorCategory; label: string }[] = [
  { id: "all", label: "全部" },
  { id: "claude", label: "Claude" },
  { id: "openai", label: "GPT & o系列" },
  { id: "gemini", label: "Gemini" },
  { id: "other", label: "DeepSeek & 其他" },
];

export function classifyModelVendor(model: string): Exclude<ModelVendorCategory, "all"> {
  const lower = model.trim().toLowerCase();
  if (lower.includes("claude") || lower.includes("anthropic")) {
    return "claude";
  }
  if (
    lower.includes("gpt-") ||
    lower.includes("chatgpt-") ||
    /(^|\/|-)(o1|o3|o4)($|-)/.test(lower) ||
    /^(codex|dall-e|text-embedding|whisper|tts-|omni-)/.test(lower)
  ) {
    return "openai";
  }
  if (
    lower.includes("gemini") ||
    lower.includes("learnlm") ||
    lower.includes("imagen") ||
    lower.includes("veo")
  ) {
    return "gemini";
  }
  return "other";
}

export interface ModelPickerFieldProps {
  label?: string;
  description?: string;
  value: string[];
  onChange: (next: string[]) => void;
  availableModels?: string[];
  fetchSource?: FetchModelsPreviewRequest;
  allowProbeSecret?: boolean;
  autoFetchOnMount?: boolean;
  emptySelectionText?: string;
  exclusions?: string[];
  onExclusionsChange?: (next: string[]) => void;
}

export function ModelPickerField({
  label = "可用模型",
  description,
  value,
  onChange,
  availableModels = [],
  fetchSource,
  allowProbeSecret = false,
  autoFetchOnMount = false,
  emptySelectionText = "留空表示不限制模型",
  exclusions = [],
  onExclusionsChange,
}: ModelPickerFieldProps) {
  const [keyword, setKeyword] = useState("");
  const [category, setCategory] = useState<ModelVendorCategory>("all");
  const [customInput, setCustomInput] = useState("");
  const [probeSecret, setProbeSecret] = useState("");
  const [fetchedModels, setFetchedModels] = useState<string[]>([]);
  const [isFetching, setIsFetching] = useState(false);
  const [fetchHint, setFetchHint] = useState<string | null>(null);
  const [fetchError, setFetchError] = useState<string | null>(null);
  const autoFetchedRef = useRef(false);

  const selectedSet = useMemo(() => new Set(value), [value]);
  const exclusionSet = useMemo(() => new Set(exclusions), [exclusions]);

  const allCandidates = useMemo(() => {
    const merged = new Set<string>();
    for (const item of availableModels) {
      const t = item.trim();
      if (t) merged.add(t);
    }
    for (const item of fetchedModels) {
      const t = item.trim();
      if (t) merged.add(t);
    }
    for (const item of value) {
      const t = item.trim();
      if (t) merged.add(t);
    }
    return Array.from(merged).sort((a, b) => a.localeCompare(b));
  }, [availableModels, fetchedModels, value]);

  const filteredCandidates = useMemo(() => {
    const q = keyword.trim().toLowerCase();
    return allCandidates.filter((m) => {
      if (category !== "all" && classifyModelVendor(m) !== category) {
        return false;
      }
      if (q && !m.toLowerCase().includes(q)) {
        return false;
      }
      return true;
    });
  }, [allCandidates, category, keyword]);

  const handleFetchModels = async () => {
    if (!fetchSource) return;
    if (
      !fetchSource.upstreamId &&
      !fetchSource.keyId &&
      !fetchSource.baseUrl?.trim()
    ) {
      const msg = "请先填写上游地址后再拉取模型";
      setFetchError(msg);
      toast.warning(msg);
      return;
    }

    setIsFetching(true);
    setFetchError(null);
    try {
      const reqBody: FetchModelsPreviewRequest = {
        ...fetchSource,
        secret: probeSecret.trim() || fetchSource.secret || undefined,
      };
      const res = await apiClient.POST("/upstreams/fetch-models", {
        body: reqBody,
      });
      const data = unwrapData(res);
      const incoming = (data.models ?? []).map((m) => m.trim()).filter(Boolean);
      setFetchedModels((prev) => Array.from(new Set([...prev, ...incoming])));
      const successMsg = `已获取 ${incoming.length} 个上游模型，请勾选需要的模型`;
      setFetchHint(successMsg);
      toast.success(successMsg);
    } catch (err) {
      const errMsg = summarizeErrorText(err);
      setFetchError(errMsg);
      toast.danger("获取上游模型失败", { description: errMsg });
    } finally {
      setIsFetching(false);
    }
  };

  useEffect(() => {
    if (autoFetchOnMount && fetchSource && !autoFetchedRef.current) {
      autoFetchedRef.current = true;
      void handleFetchModels();
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [autoFetchOnMount]);

  const addExclusions = (modelsToExclude: string[]) => {
    if (!onExclusionsChange || modelsToExclude.length === 0) return;
    const next = Array.from(new Set([...exclusions, ...modelsToExclude]));
    if (next.length !== exclusions.length) {
      onExclusionsChange(next);
    }
  };

  const removeExclusions = (modelsToRestore: string[]) => {
    if (!onExclusionsChange || exclusions.length === 0 || modelsToRestore.length === 0) {
      return;
    }
    const restoreSet = new Set(modelsToRestore);
    const next = exclusions.filter((m) => !restoreSet.has(m));
    if (next.length !== exclusions.length) {
      onExclusionsChange(next);
    }
  };

  const toggleModel = (model: string, nextChecked: boolean) => {
    if (nextChecked) {
      if (!selectedSet.has(model)) {
        onChange([...value, model]);
      }
      removeExclusions([model]);
    } else {
      if (selectedSet.has(model)) {
        onChange(value.filter((item) => item !== model));
      }
      addExclusions([model]);
    }
  };

  const handleSelectFiltered = () => {
    if (filteredCandidates.length === 0) return;
    const next = Array.from(new Set([...value, ...filteredCandidates]));
    onChange(next);
    removeExclusions(filteredCandidates);
  };

  const handleDeselectFiltered = () => {
    if (filteredCandidates.length === 0) return;
    const removeSet = new Set(filteredCandidates);
    const deselected = value.filter((m) => removeSet.has(m));
    onChange(value.filter((m) => !removeSet.has(m)));
    addExclusions(deselected.length > 0 ? deselected : filteredCandidates);
  };

  const handleSelectAll = () => {
    if (allCandidates.length === 0) return;
    const next = Array.from(new Set([...value, ...allCandidates]));
    onChange(next);
    removeExclusions(allCandidates);
  };

  const handleClearSelected = () => {
    if (value.length === 0) return;
    const prevSelected = [...value];
    onChange([]);
    addExclusions(prevSelected);
  };

  const handleAddCustom = () => {
    const entries = parseCsvList(customInput);
    if (entries.length === 0) return;
    const next = Array.from(new Set([...value, ...entries]));
    onChange(next);
    removeExclusions(entries);
    setCustomInput("");
  };

  return (
    <div className="flex flex-col gap-2.5" data-testid="model-picker-field">
      {/* Header Row: Label + Count + Fetch Button */}
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-col gap-0.5">
          <div className="flex flex-wrap items-center gap-2">
            <Label className="text-sm font-medium text-foreground">{label}</Label>
            <Chip size="sm" variant="soft" color="accent" className="tabular-nums">
              已选 {value.length} / 共 {allCandidates.length}
            </Chip>
          </div>
          {description && <Description className="text-xs">{description}</Description>}
        </div>

        {fetchSource && (
          <Button
            size="sm"
            variant="secondary"
            isPending={isFetching}
            onPress={() => void handleFetchModels()}
          >
            <ArrowsRotateRight className="size-3.5" />
            从上游获取模型
          </Button>
        )}
      </div>

      {/* Optional Temporary Probe Key Input for Unsaved Upstreams */}
      {fetchSource && allowProbeSecret && (
        <TextField
          fullWidth
          value={probeSecret}
          onChange={setProbeSecret}
          aria-label="临时探测密钥"
        >
          <Input
            type="password"
            placeholder="可选：输入临时 API 密钥用于拉取上游模型列表（不会保存该临时密钥）"
            className="text-xs"
          />
        </TextField>
      )}

      {fetchHint && (
        <div className="rounded-xl border border-success/30 bg-success/10 px-3 py-1.5 text-xs text-success">
          {fetchHint}
        </div>
      )}
      {fetchError && (
        <div className="rounded-xl border border-danger/30 bg-danger/10 px-3 py-1.5 text-xs text-danger">
          {fetchError}
        </div>
      )}

      <Surface
        variant="secondary"
        className="flex flex-col gap-2.5 rounded-2xl border border-border/80 p-3"
      >
        {/* Search + Vendor Quick Filter */}
        <div className="flex flex-col gap-2">
          <SearchField
            fullWidth
            aria-label="搜索候选模型"
            value={keyword}
            onChange={setKeyword}
          >
            <SearchField.Group>
              <SearchField.SearchIcon />
              <SearchField.Input placeholder="按模型名称关键词实时筛选…" />
              <SearchField.ClearButton />
            </SearchField.Group>
          </SearchField>

          <div
            className="flex flex-wrap items-center gap-1.5"
            role="group"
            aria-label="按厂商分类筛选模型"
          >
            {VENDOR_FILTERS.map((item) => {
              const active = category === item.id;
              return (
                <Button
                  key={item.id}
                  size="sm"
                  variant={active ? "primary" : "tertiary"}
                  className="h-7 px-2.5 text-xs whitespace-nowrap"
                  onPress={() => setCategory(item.id)}
                >
                  {item.label}
                </Button>
              );
            })}
          </div>
        </div>

        {/* Batch Action Bar */}
        <div className="flex flex-wrap items-center justify-between gap-1.5 border-y border-border/60 py-1.5">
          <div className="flex flex-wrap items-center gap-1.5">
            <Button
              size="sm"
              variant="secondary"
              className="h-7 px-2.5 text-xs whitespace-nowrap"
              isDisabled={filteredCandidates.length === 0}
              onPress={handleSelectFiltered}
            >
              全选当前筛选 ({filteredCandidates.length})
            </Button>
            <Button
              size="sm"
              variant="tertiary"
              className="h-7 px-2.5 text-xs whitespace-nowrap"
              isDisabled={filteredCandidates.length === 0}
              onPress={handleDeselectFiltered}
            >
              取消当前筛选
            </Button>
          </div>

          <div className="flex flex-wrap items-center gap-1.5">
            <Button
              size="sm"
              variant="ghost"
              className="h-7 px-2 text-xs whitespace-nowrap"
              isDisabled={allCandidates.length === 0}
              onPress={handleSelectAll}
            >
              全选全部
            </Button>
            <Button
              size="sm"
              variant="ghost"
              className="h-7 px-2 text-xs text-danger whitespace-nowrap"
              isDisabled={value.length === 0}
              onPress={handleClearSelected}
            >
              清空已选
            </Button>
          </div>
        </div>

        {/* Scrollable Candidate Checkbox List */}
        {allCandidates.length === 0 ? (
          <div className="rounded-xl border border-dashed border-border/70 px-3 py-5 text-center text-xs text-muted">
            {fetchSource
              ? "暂无候选模型，可点击右上角「从上游获取模型」或在下方手动添加"
              : "暂无候选模型，请在下方输入框手动添加模型名称或通配规则"}
          </div>
        ) : filteredCandidates.length === 0 ? (
          <div className="rounded-xl border border-dashed border-border/70 px-3 py-5 text-center text-xs text-muted">
            没有匹配当前筛选条件的模型
          </div>
        ) : (
          <div
            className="flex max-h-56 flex-col gap-0.5 overflow-y-auto pr-1"
            data-testid="model-picker-candidate-list"
          >
            {filteredCandidates.map((model) => {
              const checked = selectedSet.has(model);
              const isExcluded = exclusionSet.has(model);
              return (
                <Checkbox
                  key={model}
                  variant="secondary"
                  isSelected={checked}
                  onChange={(next) => toggleModel(model, next)}
                  className="w-full"
                >
                  <Checkbox.Content className="flex w-full cursor-pointer items-center justify-between gap-2 rounded-lg px-2 py-1.5 transition-colors hover:bg-default/60">
                    <div className="flex min-w-0 items-center gap-2">
                      <Checkbox.Control>
                        <Checkbox.Indicator />
                      </Checkbox.Control>
                      <span className="truncate font-mono text-xs text-foreground">
                        {model}
                      </span>
                    </div>
                    {isExcluded && !checked && (
                      <span className="shrink-0 rounded bg-warning/15 px-1.5 py-0.5 text-[10px] text-warning whitespace-nowrap">
                        已排除同步
                      </span>
                    )}
                  </Checkbox.Content>
                </Checkbox>
              );
            })}
          </div>
        )}

        {/* Bottom Manual Input */}
        <div className="flex items-center gap-2 pt-1">
          <div className="min-w-0 flex-1">
            <TextField
              fullWidth
              aria-label="手动添加自定义模型或通配规则"
              value={customInput}
              onChange={setCustomInput}
            >
              <Input
                placeholder="输入自定义模型名或 claude-sonnet-* 通配规则，按回车添加"
                className="font-mono text-xs"
                onKeyDown={(e) => {
                  if (e.key === "Enter") {
                    e.preventDefault();
                    handleAddCustom();
                  }
                }}
              />
            </TextField>
          </div>
          <Button
            size="sm"
            variant="secondary"
            className="shrink-0 whitespace-nowrap"
            isDisabled={!customInput.trim()}
            onPress={handleAddCustom}
          >
            <Plus className="size-3.5" />
            添加
          </Button>
        </div>
      </Surface>

      {/* Selected Models Compact Tag Area */}
      <div className="rounded-xl border border-border/70 bg-surface-secondary/40 px-3 py-2">
        {value.length === 0 ? (
          <span className="text-xs text-muted">{emptySelectionText}</span>
        ) : (
          <div className="flex max-h-28 flex-wrap gap-1.5 overflow-y-auto">
            {value.map((model) => (
              <span
                key={model}
                className="inline-flex max-w-full items-center gap-1 rounded-lg border border-border/80 bg-surface px-2 py-0.5 font-mono text-xs text-foreground"
              >
                <span className="truncate">{model}</span>
                <button
                  type="button"
                  aria-label={`移除已选模型 ${model}`}
                  onClick={() => toggleModel(model, false)}
                  className="inline-flex size-4 shrink-0 cursor-pointer items-center justify-center rounded text-muted transition-colors hover:bg-danger/15 hover:text-danger"
                >
                  <Xmark className="size-3" />
                </button>
              </span>
            ))}
          </div>
        )}
      </div>

      {/* Sync Exclusions Memory Area */}
      {onExclusionsChange && exclusions.length > 0 && (
        <div
          className="flex flex-col gap-1.5 rounded-xl border border-warning/30 bg-warning/5 px-3 py-2"
          data-testid="model-sync-exclusions-panel"
        >
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span className="text-xs font-medium text-foreground">
              同步排除记忆（{exclusions.length} 项，下次上游同步不会自动加回）
            </span>
            <Button
              size="sm"
              variant="ghost"
              className="h-6 px-2 text-xs whitespace-nowrap"
              onPress={() => onExclusionsChange([])}
            >
              <ArrowRotateLeft className="size-3" />
              清空排除记录
            </Button>
          </div>
          <div className="flex max-h-20 flex-wrap gap-1.5 overflow-y-auto">
            {exclusions.map((excluded) => (
              <span
                key={excluded}
                className="inline-flex items-center gap-1 rounded-md border border-warning/40 bg-surface px-2 py-0.5 font-mono text-[11px] text-muted"
              >
                <span>{excluded}</span>
                <button
                  type="button"
                  aria-label={`恢复同步模型 ${excluded}`}
                  onClick={() => {
                    removeExclusions([excluded]);
                    if (!selectedSet.has(excluded)) {
                      onChange([...value, excluded]);
                    }
                  }}
                  className="ml-0.5 cursor-pointer text-accent hover:underline whitespace-nowrap"
                >
                  恢复勾选
                </button>
              </span>
            ))}
          </div>
        </div>
      )}
    </div>
  );
}
