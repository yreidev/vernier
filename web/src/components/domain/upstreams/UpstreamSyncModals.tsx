import { Button, Chip, Modal } from "@heroui/react";
import type {
  RouteGroupView,
  UpstreamCandidateGroup,
  UpstreamView,
} from "../../../api/client";
import { GroupMultiSelectField } from "../GroupMultiSelectField";
import { ModelPickerField } from "../ModelPickerField";

export interface RatioGroupModalState {
  keyId: string;
  keyName: string;
  candidates: UpstreamCandidateGroup[];
}

export interface BatchGroupsModalState {
  keyIds: string[];
  selectedGroupIds: string[];
  clearTableSelection: () => void;
}

export interface UpstreamSyncModalsProps {
  syncModelsUpstream: UpstreamView | null;
  syncModelsSelection: string[];
  onSyncModelsSelectionChange: (models: string[]) => void;
  onCloseSyncModels: () => void;
  onConfirmSyncModels: () => void;
  isSavingUpstream: boolean;

  ratioGroupState: RatioGroupModalState | null;
  onCloseRatioGroup: () => void;
  onSelectRatioGroup: (upstreamGroup: string) => void;
  isSyncingRatio: boolean;

  batchGroupsState: BatchGroupsModalState | null;
  groups: RouteGroupView[];
  onBatchGroupIdsChange: (groupIds: string[]) => void;
  onCloseBatchGroups: () => void;
  onConfirmBatchGroups: () => Promise<void>;
  isApplyingBatch: boolean;
}

export function UpstreamSyncModals({
  syncModelsUpstream,
  syncModelsSelection,
  onSyncModelsSelectionChange,
  onCloseSyncModels,
  onConfirmSyncModels,
  isSavingUpstream,
  ratioGroupState,
  onCloseRatioGroup,
  onSelectRatioGroup,
  isSyncingRatio,
  batchGroupsState,
  groups,
  onBatchGroupIdsChange,
  onCloseBatchGroups,
  onConfirmBatchGroups,
  isApplyingBatch,
}: UpstreamSyncModalsProps) {
  return (
    <>
      {/* Lightweight Upstream Sync Models Modal */}
      <Modal.Backdrop
        isOpen={syncModelsUpstream !== null}
        onOpenChange={(open) => {
          if (!open) onCloseSyncModels();
        }}
        variant="blur"
      >
        <Modal.Container placement="center" size="lg">
          <Modal.Dialog>
            <Modal.CloseTrigger />
            <Modal.Header>
              <Modal.Heading>
                同步可用模型 · {syncModelsUpstream?.name ?? ""}
              </Modal.Heading>
            </Modal.Header>
            <Modal.Body className="py-2">
              {syncModelsUpstream && (
                <ModelPickerField
                  key={syncModelsUpstream.id}
                  label="勾选并保存该渠道支持的模型"
                  description="已自动向上游请求最新模型并入候选池，原有已选模型保持不变，请按需筛选增减后确认保存"
                  value={syncModelsSelection}
                  onChange={onSyncModelsSelectionChange}
                  availableModels={syncModelsUpstream.supportedModels ?? []}
                  fetchSource={{ upstreamId: syncModelsUpstream.id }}
                  autoFetchOnMount
                  allowProbeSecret={syncModelsUpstream.keys.length === 0}
                  emptySelectionText="留空表示不限制可用模型（通配全部模型）"
                />
              )}
            </Modal.Body>
            <Modal.Footer>
              <Button variant="tertiary" onPress={onCloseSyncModels}>
                取消
              </Button>
              <Button
                variant="primary"
                isPending={isSavingUpstream}
                onPress={onConfirmSyncModels}
              >
                确认保存模型
              </Button>
            </Modal.Footer>
          </Modal.Dialog>
        </Modal.Container>
      </Modal.Backdrop>

      {/* Candidate Upstream Group Picker Modal (for needs_group_selection) */}
      <Modal.Backdrop
        isOpen={ratioGroupState !== null}
        onOpenChange={(open) => {
          if (!open) onCloseRatioGroup();
        }}
        variant="blur"
      >
        <Modal.Container placement="center" size="md">
          <Modal.Dialog>
            <Modal.CloseTrigger />
            <Modal.Header>
              <Modal.Heading>
                选择密钥所属上游分组 · {ratioGroupState?.keyName ?? ""}
              </Modal.Heading>
            </Modal.Header>
            <Modal.Body className="flex flex-col gap-3 py-2">
              <p className="text-xs text-muted">
                该密钥可匹配多个上游计费分组，请点选其实际对应的上游分组以完成精准倍率落库：
              </p>
              <div className="flex max-h-72 flex-col gap-2 overflow-y-auto pr-1">
                {(ratioGroupState?.candidates ?? []).map((cand) => (
                  <button
                    key={cand.name}
                    type="button"
                    disabled={isSyncingRatio}
                    onClick={() => onSelectRatioGroup(cand.name)}
                    className="flex w-full cursor-pointer items-center justify-between gap-3 rounded-xl border border-border/80 bg-surface-secondary/50 px-3.5 py-2.5 text-left transition-colors hover:border-accent hover:bg-accent/5 disabled:opacity-50"
                  >
                    <div className="min-w-0">
                      <div className="flex flex-wrap items-center gap-2">
                        <span className="font-mono text-sm font-semibold text-foreground">
                          {cand.name}
                        </span>
                        <Chip
                          size="sm"
                          variant="soft"
                          color={cand.isAuto ? "warning" : "accent"}
                          className="font-mono tabular-nums"
                        >
                          {cand.isAuto ? "动态 auto" : `×${cand.ratio.toFixed(2)}`}
                        </Chip>
                        {cand.modelCount > 0 && (
                          <span className="text-xs text-muted tabular-nums">
                            {cand.modelCount} 模型
                          </span>
                        )}
                      </div>
                      {cand.description && (
                        <p className="mt-0.5 text-xs text-muted">{cand.description}</p>
                      )}
                    </div>
                    <span className="shrink-0 text-xs font-medium text-accent whitespace-nowrap">
                      选用此倍率
                    </span>
                  </button>
                ))}
              </div>
            </Modal.Body>
            <Modal.Footer>
              <Button variant="tertiary" onPress={onCloseRatioGroup}>
                取消
              </Button>
            </Modal.Footer>
          </Modal.Dialog>
        </Modal.Container>
      </Modal.Backdrop>

      {/* Batch Set Groups Modal */}
      <Modal.Backdrop
        isOpen={batchGroupsState !== null}
        onOpenChange={(open) => {
          if (!open) onCloseBatchGroups();
        }}
        variant="blur"
      >
        <Modal.Container placement="center" size="md">
          <Modal.Dialog>
            <Modal.CloseTrigger />
            <Modal.Header>
              <Modal.Heading>
                批量设置所属路由分组（共 {batchGroupsState?.keyIds.length ?? 0} 把密钥）
              </Modal.Heading>
            </Modal.Header>
            <Modal.Body className="flex flex-col gap-3 py-2">
              <GroupMultiSelectField
                groups={groups}
                value={batchGroupsState?.selectedGroupIds ?? []}
                onChange={onBatchGroupIdsChange}
                label="目标路由分组"
                description="勾选目标路由分组后，所选密钥将仅在这些分组内参与调度；全不选并确认则恢复为「跟随渠道」。"
                emptySelectionText="恢复跟随渠道"
                clearButtonLabel="全不选（恢复跟随渠道）"
              />
            </Modal.Body>
            <Modal.Footer>
              <Button variant="tertiary" onPress={onCloseBatchGroups}>
                取消
              </Button>
              <Button
                variant="primary"
                isPending={isApplyingBatch}
                onPress={onConfirmBatchGroups}
              >
                确认应用分组
              </Button>
            </Modal.Footer>
          </Modal.Dialog>
        </Modal.Container>
      </Modal.Backdrop>
    </>
  );
}
