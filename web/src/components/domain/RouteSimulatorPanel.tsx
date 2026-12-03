import { useState } from "react";
import { useMutation } from "@tanstack/react-query";
import {
  Alert,
  Button,
  Card,
  Chip,
  Input,
  Label,
  ListBox,
  NumberField,
  Select,
  TextField,
  toast,
} from "@heroui/react";
import { Flask, Play } from "@gravity-ui/icons";
import {
  apiClient,
  unwrapData,
  type Capability,
  type Protocol,
  type RouteGroupView,
  type RoutingStrategy,
  type SimulateRouteResponse,
} from "../../api/client";
import { formatRatioPct, PROTOCOL_META, STRATEGY_META } from "../../lib/format";
import { CapabilityToggleGroup } from "./CapabilityToggleGroup";
import { ScoreTraceTable } from "./ScoreTraceTable";
import { StrategyChip } from "./HealthTierChip";

const PROTOCOLS: Protocol[] = [
  "anthropic",
  "openai_chat",
  "openai_responses",
  "gemini",
];

const STRATEGY_OVERRIDES: { id: "inherit" | RoutingStrategy; label: string }[] = [
  { id: "inherit", label: "跟随分组当前策略" },
  { id: "auto_cost", label: "覆盖：价格优先 (auto_cost)" },
  { id: "auto_success", label: "覆盖：成功率优先 (auto_success)" },
  { id: "auto_speed", label: "覆盖：首字速度优先 (auto_speed)" },
  { id: "manual", label: "覆盖：手动编排 (manual)" },
];

export interface RouteSimulatorPanelProps {
  group: RouteGroupView;
  suggestedModels: string[];
}

export function RouteSimulatorPanel({
  group,
  suggestedModels,
}: RouteSimulatorPanelProps) {
  const [model, setModel] = useState(suggestedModels[0] ?? "claude-sonnet-4-20250514");
  const [inboundProtocol, setInboundProtocol] = useState<Protocol>("anthropic");
  const [strategyOverride, setStrategyOverride] = useState<"inherit" | RoutingStrategy>("inherit");
  const [estimatedInputTokens, setEstimatedInputTokens] = useState(2000);
  const [sessionKey, setSessionKey] = useState("");
  const [requiredCapabilities, setRequiredCapabilities] = useState<Capability[]>([]);
  const [result, setResult] = useState<SimulateRouteResponse | null>(null);

  const simulateMutation = useMutation({
    mutationFn: async () => {
      const res = await apiClient.POST("/groups/{groupId}/simulate", {
        params: { path: { groupId: group.id } },
        body: {
          model: model.trim(),
          inboundProtocol,
          estimatedInputTokens: Math.max(1, estimatedInputTokens),
          strategyOverride: strategyOverride === "inherit" ? undefined : strategyOverride,
          requiredCapabilities:
            requiredCapabilities.length > 0 ? requiredCapabilities : undefined,
          sessionKey: sessionKey.trim() || undefined,
        },
      });
      return unwrapData(res);
    },
    onSuccess: (data) => {
      setResult(data);
    },
    onError: (err) => {
      toast.danger(`模拟选路失败：${(err as Error).message}`);
    },
  });

  const handleRun = () => {
    if (!model.trim()) {
      toast.warning("请输入目标模型名");
      return;
    }
    simulateMutation.mutate();
  };

  return (
    <Card className="border border-border/80 bg-surface p-5 shadow-xs">
      <Card.Header className="mb-4 flex flex-row flex-wrap items-center justify-between gap-3 p-0">
        <div className="flex items-center gap-2.5">
          <div className="metric-card__icon metric-card__icon--accent">
            <Flask className="size-4" />
          </div>
          <div>
            <Card.Title className="text-base font-semibold">
              选路模拟测试
            </Card.Title>
            <Card.Description className="text-xs text-muted">
              输入目标模型与请求参数，预览当前策略下各候选密钥的评分排名与选中概率（不消耗真实额度）
            </Card.Description>
          </div>
        </div>

        <Button
          variant="primary"
          size="sm"
          isPending={simulateMutation.isPending}
          onPress={handleRun}
        >
          <Play className="size-3.5" />
          开始模拟
        </Button>
      </Card.Header>

      <Card.Content className="flex flex-col gap-4 p-0">
        <div className="grid grid-cols-1 gap-3 md:grid-cols-2 xl:grid-cols-5">
          <TextField fullWidth value={model} onChange={setModel}>
            <Label>目标模型</Label>
            <Input placeholder="claude-sonnet-4-20250514" />
          </TextField>

          <Select
            fullWidth
            value={inboundProtocol}
            onChange={(val) => {
              if (val) setInboundProtocol(String(val) as Protocol);
            }}
          >
            <Label>入站协议</Label>
            <Select.Trigger>
              <Select.Value />
              <Select.Indicator />
            </Select.Trigger>
            <Select.Popover>
              <ListBox>
                {PROTOCOLS.map((p) => (
                  <ListBox.Item key={p} id={p} textValue={PROTOCOL_META[p].label}>
                    {PROTOCOL_META[p].label}
                    <ListBox.ItemIndicator />
                  </ListBox.Item>
                ))}
              </ListBox>
            </Select.Popover>
          </Select>

          <Select
            fullWidth
            value={strategyOverride}
            onChange={(val) => {
              if (val) {
                setStrategyOverride(String(val) as "inherit" | RoutingStrategy);
              }
            }}
          >
            <Label>策略覆盖</Label>
            <Select.Trigger>
              <Select.Value />
              <Select.Indicator />
            </Select.Trigger>
            <Select.Popover>
              <ListBox>
                {STRATEGY_OVERRIDES.map((opt) => (
                  <ListBox.Item key={opt.id} id={opt.id} textValue={opt.label}>
                    {opt.label}
                    <ListBox.ItemIndicator />
                  </ListBox.Item>
                ))}
              </ListBox>
            </Select.Popover>
          </Select>

          <NumberField
            fullWidth
            minValue={100}
            maxValue={1_000_000}
            step={100}
            value={estimatedInputTokens}
            onChange={(v) => setEstimatedInputTokens(v ?? 2000)}
          >
            <Label>预估输入 Tokens</Label>
            <NumberField.Group>
              <NumberField.DecrementButton />
              <NumberField.Input />
              <NumberField.IncrementButton />
            </NumberField.Group>
          </NumberField>

          <TextField fullWidth value={sessionKey} onChange={setSessionKey}>
            <Label>会话前缀 Key（可选）</Label>
            <Input placeholder="用于模拟缓存亲和" />
          </TextField>
        </div>

        {suggestedModels.length > 0 && (
          <div className="flex flex-wrap items-center gap-1.5 text-xs">
            <span className="text-muted">快捷模型：</span>
            {suggestedModels.slice(0, 6).map((m) => (
              <button
                key={m}
                type="button"
                onClick={() => setModel(m)}
                className="rounded-full border border-border bg-surface-secondary/70 px-2.5 py-0.5 font-mono text-[11px] text-foreground transition hover:border-accent hover:text-accent"
              >
                {m}
              </button>
            ))}
          </div>
        )}

        <div className="rounded-xl border border-border/70 bg-surface-secondary/40 p-3.5">
          <CapabilityToggleGroup
            label="模拟请求特性"
            description="勾选后模拟携带多模态、工具调用或深度思考等能力需求的请求，验证渠道能力过滤与跨分组溢出行为"
            value={requiredCapabilities}
            onChange={setRequiredCapabilities}
          />
        </div>

        {simulateMutation.isError && (
          <Alert status="danger">
            <Alert.Indicator />
            <Alert.Content>
              <Alert.Title>模拟失败</Alert.Title>
              <Alert.Description>
                {(simulateMutation.error as Error).message}
              </Alert.Description>
            </Alert.Content>
          </Alert>
        )}

        {result && (
          <div className="flex flex-col gap-3 border-t border-border/60 pt-4">
            <div className="flex flex-wrap items-center gap-2 text-xs">
              <span className="text-muted">生效策略：</span>
              <StrategyChip strategy={result.effectiveStrategy} />
              <span className="text-muted">
                ({STRATEGY_META[result.effectiveStrategy]?.summary})
              </span>
              {result.stickyCandidateKeyId && (
                <Chip size="sm" variant="soft" color="accent" className="font-mono">
                  亲和命中 Key: {result.stickyCandidateKeyId.slice(0, 8)}… · 留存率{" "}
                  {formatRatioPct(result.stickyRetention ?? 0, 1)}
                </Chip>
              )}
              <Chip size="sm" variant="soft" color="default" className="ml-auto tabular-nums">
                共 {result.candidates.length} 个候选
              </Chip>
            </div>

            <ScoreTraceTable
              candidates={result.candidates}
              emptyMessage="该分组与模型条件下无可用候选 Key"
            />
          </div>
        )}
      </Card.Content>
    </Card>
  );
}
