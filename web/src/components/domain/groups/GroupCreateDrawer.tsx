import {
  Button,
  Drawer,
  Input,
  Label,
  ListBox,
  Select,
  TextField,
} from "@heroui/react";
import type { RoutingStrategy } from "../../../api/client";

export interface GroupCreateDrawerProps {
  isOpen: boolean;
  onOpenChange: (open: boolean) => void;
  name: string;
  onNameChange: (val: string) => void;
  slug: string;
  onSlugChange: (val: string) => void;
  description: string;
  onDescriptionChange: (val: string) => void;
  strategy: RoutingStrategy;
  onStrategyChange: (val: RoutingStrategy) => void;
  isPending: boolean;
  onSubmit: () => void;
}

export function GroupCreateDrawer({
  isOpen,
  onOpenChange,
  name,
  onNameChange,
  slug,
  onSlugChange,
  description,
  onDescriptionChange,
  strategy,
  onStrategyChange,
  isPending,
  onSubmit,
}: GroupCreateDrawerProps) {
  return (
    <Drawer.Backdrop isOpen={isOpen} onOpenChange={onOpenChange} variant="blur">
      <Drawer.Content placement="right">
        <Drawer.Dialog className="drawer-dialog drawer-dialog--lg">
          <Drawer.CloseTrigger />
          <Drawer.Header>
            <Drawer.Heading>新建路由分组</Drawer.Heading>
          </Drawer.Header>
          <Drawer.Body className="flex flex-col gap-4 py-2">
            <TextField fullWidth isRequired value={name} onChange={onNameChange}>
              <Label>分组名称</Label>
              <Input placeholder="例如：高可用生产组" />
            </TextField>

            <TextField fullWidth isRequired value={slug} onChange={onSlugChange}>
              <Label>分组标识 (Slug)</Label>
              <Input placeholder="例如：prod-ha" className="font-mono" />
            </TextField>

            <TextField
              fullWidth
              value={description}
              onChange={onDescriptionChange}
            >
              <Label>描述（可选）</Label>
              <Input placeholder="简要说明该分组的使用场景" />
            </TextField>

            <Select
              fullWidth
              value={strategy}
              onChange={(v) => {
                if (v) onStrategyChange(String(v) as RoutingStrategy);
              }}
            >
              <Label>初始路由策略</Label>
              <Select.Trigger>
                <Select.Value />
                <Select.Indicator />
              </Select.Trigger>
              <Select.Popover>
                <ListBox>
                  <ListBox.Item id="auto_cost" textValue="自动：价格优先（推荐）">
                    自动：价格优先（推荐）
                    <ListBox.ItemIndicator />
                  </ListBox.Item>
                  <ListBox.Item id="auto_success" textValue="自动：成功率优先">
                    自动：成功率优先
                    <ListBox.ItemIndicator />
                  </ListBox.Item>
                  <ListBox.Item id="auto_speed" textValue="自动：首字速度优先">
                    自动：首字速度优先
                    <ListBox.ItemIndicator />
                  </ListBox.Item>
                  <ListBox.Item id="manual" textValue="手动：优先级与权重">
                    手动：优先级与权重
                    <ListBox.ItemIndicator />
                  </ListBox.Item>
                </ListBox>
              </Select.Popover>
            </Select>
          </Drawer.Body>
          <Drawer.Footer>
            <Button slot="close" variant="tertiary">
              取消
            </Button>
            <Button variant="primary" isPending={isPending} onPress={onSubmit}>
              创建分组
            </Button>
          </Drawer.Footer>
        </Drawer.Dialog>
      </Drawer.Content>
    </Drawer.Backdrop>
  );
}
