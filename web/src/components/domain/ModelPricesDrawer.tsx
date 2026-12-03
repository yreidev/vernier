import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  Button,
  Chip,
  Drawer,
  Input,
  Label,
  ListBox,
  NumberField,
  Select,
  Surface,
  Table,
  TextField,
  toast,
} from "@heroui/react";
import { Plus, TrashBin } from "@gravity-ui/icons";
import {
  apiClient,
  unwrapData,
  unwrapVoid,
  type ModelPriceUpsertRequest,
  type ModelPriceView,
} from "../../api/client";
import { ConfirmDeleteDialog } from "../common/ConfirmDeleteDialog";

type VendorOption = ModelPriceUpsertRequest["vendor"];

const VENDORS: { id: VendorOption; label: string }[] = [
  { id: "anthropic", label: "Anthropic" },
  { id: "openai", label: "OpenAI" },
  { id: "gemini", label: "Gemini" },
  { id: "default", label: "通用默认" },
];

export interface ModelPricesDrawerProps {
  isOpen: boolean;
  onOpenChange: (open: boolean) => void;
}

export function ModelPricesDrawer({ isOpen, onOpenChange }: ModelPricesDrawerProps) {
  const queryClient = useQueryClient();
  const [modelPattern, setModelPattern] = useState("");
  const [vendor, setVendor] = useState<VendorOption>("anthropic");
  const [inputPerMillion, setInputPerMillion] = useState(3);
  const [outputPerMillion, setOutputPerMillion] = useState(15);
  const [cacheReadRatio, setCacheReadRatio] = useState(0.1);
  const [cacheWriteRatio, setCacheWriteRatio] = useState(1.25);
  const [deleteTarget, setDeleteTarget] = useState<ModelPriceView | null>(null);

  const pricesQuery = useQuery({
    queryKey: ["model-prices"],
    queryFn: async () => {
      const res = await apiClient.GET("/model-prices");
      return unwrapData(res);
    },
    enabled: isOpen,
  });

  const upsertMutation = useMutation({
    mutationFn: async (body: ModelPriceUpsertRequest) => {
      const res = await apiClient.POST("/model-prices", { body });
      return unwrapData(res);
    },
    onSuccess: () => {
      toast.success("模型基准单价已保存");
      setModelPattern("");
      void queryClient.invalidateQueries({ queryKey: ["model-prices"] });
    },
    onError: (err) => {
      toast.danger(`保存单价失败：${(err as Error).message}`);
    },
  });

  const deleteMutation = useMutation({
    mutationFn: async (priceId: string) => {
      const res = await apiClient.DELETE("/model-prices/{priceId}", {
        params: { path: { priceId } },
      });
      unwrapVoid(res);
    },
    onSuccess: () => {
      toast.success("已删除基准单价规则");
      void queryClient.invalidateQueries({ queryKey: ["model-prices"] });
    },
    onError: (err) => {
      toast.danger(`删除失败：${(err as Error).message}`);
    },
  });

  const handleAdd = () => {
    if (!modelPattern.trim()) {
      toast.warning("请填写模型名称或匹配模式");
      return;
    }
    upsertMutation.mutate({
      modelPattern: modelPattern.trim(),
      vendor,
      inputPerMillion,
      outputPerMillion,
      cacheReadRatio,
      cacheWriteRatio,
    });
  };

  return (
    <>
      <Drawer.Backdrop isOpen={isOpen} onOpenChange={onOpenChange} variant="blur">
        <Drawer.Content placement="right">
          <Drawer.Dialog className="drawer-dialog--lg">
            <Drawer.CloseTrigger />
            <Drawer.Header>
              <Drawer.Heading>模型基准单价管理（USD / 1M Tokens）</Drawer.Heading>
            </Drawer.Header>
            <Drawer.Body className="flex flex-col gap-5 py-2">
              <Surface variant="secondary" className="rounded-2xl border border-border/70 p-4">
                <div className="mb-3 text-sm font-semibold text-foreground">
                  新增或覆盖单价规则
                </div>
                <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                  <TextField
                    fullWidth
                    value={modelPattern}
                    onChange={setModelPattern}
                  >
                    <Label>模型名 / 模式</Label>
                    <Input placeholder="例如：claude-sonnet-4* 或 gpt-4o" />
                  </TextField>

                  <Select
                    fullWidth
                    value={vendor}
                    onChange={(v) => {
                      if (v) setVendor(String(v) as VendorOption);
                    }}
                  >
                    <Label>归属厂商</Label>
                    <Select.Trigger>
                      <Select.Value />
                      <Select.Indicator />
                    </Select.Trigger>
                    <Select.Popover>
                      <ListBox>
                        {VENDORS.map((item) => (
                          <ListBox.Item key={item.id} id={item.id} textValue={item.label}>
                            {item.label}
                            <ListBox.ItemIndicator />
                          </ListBox.Item>
                        ))}
                      </ListBox>
                    </Select.Popover>
                  </Select>

                  <NumberField
                    fullWidth
                    minValue={0}
                    formatOptions={{ maximumFractionDigits: 4 }}
                    value={inputPerMillion}
                    onChange={(v) => setInputPerMillion(v ?? 0)}
                  >
                    <Label>Input 单价 ($/1M)</Label>
                    <NumberField.Group>
                      <NumberField.DecrementButton />
                      <NumberField.Input />
                      <NumberField.IncrementButton />
                    </NumberField.Group>
                  </NumberField>

                  <NumberField
                    fullWidth
                    minValue={0}
                    formatOptions={{ maximumFractionDigits: 4 }}
                    value={outputPerMillion}
                    onChange={(v) => setOutputPerMillion(v ?? 0)}
                  >
                    <Label>Output 单价 ($/1M)</Label>
                    <NumberField.Group>
                      <NumberField.DecrementButton />
                      <NumberField.Input />
                      <NumberField.IncrementButton />
                    </NumberField.Group>
                  </NumberField>

                  <NumberField
                    fullWidth
                    minValue={0}
                    maxValue={2}
                    formatOptions={{ maximumFractionDigits: 4 }}
                    value={cacheReadRatio}
                    onChange={(v) => setCacheReadRatio(v ?? 0.1)}
                  >
                    <Label>Cache Read 系数</Label>
                    <NumberField.Group>
                      <NumberField.DecrementButton />
                      <NumberField.Input />
                      <NumberField.IncrementButton />
                    </NumberField.Group>
                  </NumberField>

                  <NumberField
                    fullWidth
                    minValue={0}
                    maxValue={3}
                    formatOptions={{ maximumFractionDigits: 4 }}
                    value={cacheWriteRatio}
                    onChange={(v) => setCacheWriteRatio(v ?? 1.25)}
                  >
                    <Label>Cache Write 系数</Label>
                    <NumberField.Group>
                      <NumberField.DecrementButton />
                      <NumberField.Input />
                      <NumberField.IncrementButton />
                    </NumberField.Group>
                  </NumberField>
                </div>

                <div className="mt-3 flex justify-end">
                  <Button
                    size="sm"
                    variant="primary"
                    isPending={upsertMutation.isPending}
                    onPress={handleAdd}
                  >
                    <Plus className="size-3.5" />
                    保存单价规则
                  </Button>
                </div>
              </Surface>

              <Table variant="secondary">
                <Table.ScrollContainer>
                  <Table.Content aria-label="模型基准单价表" className="min-w-[540px]">
                    <Table.Header>
                      <Table.Column isRowHeader>模型模式</Table.Column>
                      <Table.Column>厂商</Table.Column>
                      <Table.Column>Input / Output</Table.Column>
                      <Table.Column>缓存读 / 写系数</Table.Column>
                      <Table.Column className="w-16">操作</Table.Column>
                    </Table.Header>
                    <Table.Body
                      renderEmptyState={() => (
                        <div className="py-8 text-center text-sm text-muted">
                          暂无模型基准单价规则
                        </div>
                      )}
                    >
                      {(pricesQuery.data?.items ?? []).map((item) => (
                        <Table.Row key={item.id} id={item.id}>
                          <Table.Cell className="font-mono text-xs font-medium">
                            {item.modelPattern}
                          </Table.Cell>
                          <Table.Cell>
                            <Chip size="sm" variant="soft">
                              {item.vendor}
                            </Chip>
                          </Table.Cell>
                          <Table.Cell className="font-mono text-xs tabular-nums">
                            ${item.inputPerMillion.toFixed(2)} / $
                            {item.outputPerMillion.toFixed(2)}
                          </Table.Cell>
                          <Table.Cell className="font-mono text-xs tabular-nums">
                            ×{item.cacheReadRatio.toFixed(2)} / ×
                            {item.cacheWriteRatio.toFixed(2)}
                          </Table.Cell>
                          <Table.Cell>
                            <Button
                              isIconOnly
                              size="sm"
                              variant="ghost"
                              aria-label={`删除 ${item.modelPattern}`}
                              onPress={() => setDeleteTarget(item)}
                            >
                              <TrashBin className="size-3.5 text-danger" />
                            </Button>
                          </Table.Cell>
                        </Table.Row>
                      ))}
                    </Table.Body>
                  </Table.Content>
                </Table.ScrollContainer>
              </Table>
            </Drawer.Body>
            <Drawer.Footer>
              <Button slot="close" variant="secondary">
                完成
              </Button>
            </Drawer.Footer>
          </Drawer.Dialog>
        </Drawer.Content>
      </Drawer.Backdrop>

      <ConfirmDeleteDialog
        isOpen={deleteTarget !== null}
        onOpenChange={(open) => {
          if (!open) setDeleteTarget(null);
        }}
        title={`删除单价规则「${deleteTarget?.modelPattern ?? ""}」？`}
        description="删除后价格优先路由将回退至内置默认费率。"
        isPending={deleteMutation.isPending}
        onConfirm={async () => {
          if (deleteTarget) {
            await deleteMutation.mutateAsync(deleteTarget.id);
          }
        }}
      />
    </>
  );
}
