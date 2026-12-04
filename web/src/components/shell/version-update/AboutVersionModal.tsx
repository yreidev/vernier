import {
  Alert,
  Button,
  Chip,
  Description,
  Label,
  ListBox,
  Modal,
  Select,
  Separator,
  Spinner,
  Surface,
  Switch,
} from "@heroui/react";
import {
  ArrowRotateLeft,
  ArrowsRotateRight,
  Database,
  ShieldCheck,
} from "@gravity-ui/icons";
import { formatDateTime } from "../../../lib/format";
import {
  formatBytes,
  formatVersionTag,
  isPrerelease,
  type RollbackTarget,
  type RolledBackNotice,
  type SystemVersionResponse,
  type UpdateChannel,
  type UpdatePreferencesRequest,
} from "../../../lib/version-update";
import {
  CrashLogForensicsBlock,
  formatRollbackTargetLabel,
  getErrorMessage,
} from "./versionUpdateHelpers";

export interface AboutVersionModalProps {
  isOpen: boolean;
  onClose: () => void;
  isLoading: boolean;
  error: unknown;
  data: SystemVersionResponse | undefined;
  rolledBack: RolledBackNotice | undefined;
  isUpdatingPreferences: boolean;
  onUpdatePreferences: (body: UpdatePreferencesRequest) => void;
  isDismissingRollback: boolean;
  onDismissRollback: () => void;
  rollbackTargets: RollbackTarget[];
  effectiveRollbackTargetId: string;
  onSelectRollbackTargetId: (id: string) => void;
  selectedRollbackTarget: RollbackTarget | undefined;
  restoreDatabase: boolean;
  onRestoreDatabaseChange: (val: boolean) => void;
  onOpenRollbackConfirm: () => void;
  isCheckingVersion: boolean;
  onCheckVersion: () => void;
  onViewNewVersion: () => void;
}

export function AboutVersionModal({
  isOpen,
  onClose,
  isLoading,
  error,
  data,
  rolledBack,
  isUpdatingPreferences,
  onUpdatePreferences,
  isDismissingRollback,
  onDismissRollback,
  rollbackTargets,
  effectiveRollbackTargetId,
  onSelectRollbackTargetId,
  selectedRollbackTarget,
  restoreDatabase,
  onRestoreDatabaseChange,
  onOpenRollbackConfirm,
  isCheckingVersion,
  onCheckVersion,
  onViewNewVersion,
}: AboutVersionModalProps) {
  return (
    <Modal.Backdrop
      isOpen={isOpen}
      onOpenChange={(open) => {
        if (!open) onClose();
      }}
      variant="blur"
      isDismissable
    >
      <Modal.Container placement="center" size="lg" scroll="inside">
        <Modal.Dialog aria-label="版本管理与故障回退">
          <Modal.CloseTrigger />
          <Modal.Header>
            <div className="flex items-center gap-2.5">
              <div className="flex size-9 shrink-0 items-center justify-center rounded-xl bg-accent/15 text-accent">
                <ShieldCheck className="size-5" />
              </div>
              <div className="flex flex-col gap-0.5">
                <Modal.Heading>版本管理与故障回退</Modal.Heading>
                <p className="text-xs text-muted">
                  管理在线升级通道、查看崩溃取证日志并执行安全回退
                </p>
              </div>
            </div>
          </Modal.Header>

          <Modal.Body className="flex flex-col gap-4">
            {isLoading && !data ? (
              <div className="flex items-center justify-center gap-2 py-8 text-sm text-muted">
                <Spinner size="sm" />
                <span>正在加载版本与自更新状态…</span>
              </div>
            ) : !data ? (
              <Alert status="danger">
                <Alert.Indicator />
                <Alert.Content>
                  <Alert.Title>无法读取版本状态</Alert.Title>
                  <Alert.Description>
                    {getErrorMessage(error, "请稍后重试")}
                  </Alert.Description>
                </Alert.Content>
              </Alert>
            ) : (
              <>
                {/* Version info <dl> */}
                <Surface
                  variant="secondary"
                  className="rounded-xl border border-border/70 p-3.5"
                >
                  <dl className="grid grid-cols-1 gap-x-4 gap-y-3 text-xs sm:grid-cols-2">
                    <div className="flex flex-col gap-1 sm:col-span-2">
                      <dt className="text-muted">当前运行版本</dt>
                      <dd className="flex flex-wrap items-center gap-1.5">
                        <span className="font-mono text-sm font-semibold text-foreground">
                          {formatVersionTag(data.version)}
                        </span>
                        <Chip
                          size="sm"
                          variant="soft"
                          color={data.selfUpdate.overrideActive ? "accent" : "default"}
                        >
                          {data.selfUpdate.overrideActive ? "在线升级版" : "内置初始版"}
                        </Chip>
                        {data.selfUpdate.supervised && (
                          <Chip size="sm" variant="soft" color="success">
                            看门狗守护中
                          </Chip>
                        )}
                        {isPrerelease(data.version) && (
                          <Chip size="sm" variant="soft" color="warning">
                            预发布
                          </Chip>
                        )}
                      </dd>
                    </div>

                    <div className="flex flex-col gap-0.5">
                      <dt className="text-muted">基础版本</dt>
                      <dd className="font-mono font-medium text-foreground">
                        {formatVersionTag(data.selfUpdate.baseVersion)}
                      </dd>
                    </div>

                    <div className="flex flex-col gap-0.5">
                      <dt className="text-muted">上一稳定版</dt>
                      <dd className="font-mono font-medium text-foreground">
                        {data.selfUpdate.previousStableVersion
                          ? formatVersionTag(data.selfUpdate.previousStableVersion)
                          : "暂无"}
                      </dd>
                    </div>

                    <div className="flex flex-col gap-0.5 sm:col-span-2">
                      <dt className="text-muted">仓库来源</dt>
                      <dd className="break-all font-mono text-foreground">
                        {data.repoSlug ||
                          "未绑定（设置 UPDATE_REPO 后开启在线检查）"}
                      </dd>
                    </div>

                    <div className="flex flex-col gap-0.5 sm:col-span-2">
                      <dt className="text-muted">上次检查时间</dt>
                      <dd className="text-foreground tabular-nums">
                        {data.checkedAt ? formatDateTime(data.checkedAt) : "尚未检查"}
                      </dd>
                      {data.checkError && (
                        <dd className="mt-1 break-all text-danger">
                          检查报错：{data.checkError}
                        </dd>
                      )}
                    </div>
                  </dl>
                </Surface>

                {/* Update Preferences */}
                <Surface
                  variant="secondary"
                  className="flex flex-col gap-3 rounded-xl border border-border/70 p-3.5"
                >
                  <div className="text-xs font-semibold text-foreground">
                    更新偏好设置
                  </div>

                  <Switch
                    size="sm"
                    isSelected={data.updateCheckEnabled}
                    isDisabled={isUpdatingPreferences}
                    onChange={(checked) =>
                      onUpdatePreferences({ updateCheckEnabled: checked })
                    }
                  >
                    <Switch.Content>
                      <Switch.Control>
                        <Switch.Thumb />
                      </Switch.Control>
                      <Label className="text-xs font-medium">自动检查更新</Label>
                    </Switch.Content>
                    <Description className="text-[11px]">
                      定期在后台检测新版本并在控制台提醒
                    </Description>
                  </Switch>

                  <Separator />

                  <Select
                    fullWidth
                    aria-label="更新通道"
                    value={data.updateChannel}
                    isDisabled={isUpdatingPreferences}
                    onChange={(val) => {
                      if (val) {
                        onUpdatePreferences({
                          updateChannel: String(val) as UpdateChannel,
                        });
                      }
                    }}
                  >
                    <Label className="text-xs font-medium">更新通道</Label>
                    <Select.Trigger>
                      <Select.Value />
                      <Select.Indicator />
                    </Select.Trigger>
                    <Select.Popover>
                      <ListBox>
                        <ListBox.Item id="stable" textValue="稳定版（仅正式发版）">
                          稳定版（仅正式发版）
                          <ListBox.ItemIndicator />
                        </ListBox.Item>
                        <ListBox.Item
                          id="prerelease"
                          textValue="测试/预发布版（含 beta / rc）"
                        >
                          测试/预发布版（含 beta / rc）
                          <ListBox.ItemIndicator />
                        </ListBox.Item>
                      </ListBox>
                    </Select.Popover>
                  </Select>
                </Surface>

                {/* Auto-Rollback Forensics Card */}
                {rolledBack && (
                  <Alert status="warning" data-testid="about-rollback-forensics">
                    <Alert.Indicator />
                    <Alert.Content>
                      <div className="flex flex-col gap-2">
                        <div className="flex flex-wrap items-center justify-between gap-2">
                          <Alert.Title>
                            自动回退取证：{formatVersionTag(rolledBack.failedVersion)} →{" "}
                            {formatVersionTag(rolledBack.restoredVersion)}
                          </Alert.Title>
                          <Button
                            size="sm"
                            variant="secondary"
                            isPending={isDismissingRollback}
                            onPress={onDismissRollback}
                          >
                            清理失败记录
                          </Button>
                        </div>

                        <Alert.Description>
                          <div className="flex flex-col gap-1 text-xs">
                            <span>失败原因：{rolledBack.reason}</span>
                            <span>
                              数据库状态：
                              {rolledBack.databaseRestored
                                ? "已自动恢复升级前 SQLite 快照"
                                : "保留当前数据（仅回退二进制）"}
                            </span>
                            <span className="tabular-nums">
                              发生时间：{formatDateTime(rolledBack.occurredAt)}
                            </span>
                          </div>
                        </Alert.Description>

                        {rolledBack.crashLogTail && (
                          <CrashLogForensicsBlock
                            crashLogTail={rolledBack.crashLogTail}
                            defaultExpanded
                          />
                        )}
                      </div>
                    </Alert.Content>
                  </Alert>
                )}

                {/* Manual Rollback Section */}
                {rollbackTargets.length > 0 && (
                  <Surface
                    variant="secondary"
                    className="flex flex-col gap-3 rounded-xl border border-warning/40 p-3.5"
                    data-testid="manual-rollback-section"
                  >
                    <div className="flex items-center gap-2">
                      <ArrowRotateLeft className="size-4 text-warning" />
                      <span className="text-xs font-semibold text-foreground">
                        手动版本回退
                      </span>
                    </div>

                    <Select
                      fullWidth
                      aria-label="选择回退目标"
                      value={effectiveRollbackTargetId}
                      onChange={(val) => {
                        if (val) {
                          onSelectRollbackTargetId(String(val));
                        }
                      }}
                    >
                      <Label className="text-xs">回退目标版本</Label>
                      <Select.Trigger>
                        <Select.Value />
                        <Select.Indicator />
                      </Select.Trigger>
                      <Select.Popover>
                        <ListBox>
                          {rollbackTargets.map((target) => {
                            const label = formatRollbackTargetLabel(target);
                            return (
                              <ListBox.Item
                                key={target.id}
                                id={target.id}
                                textValue={label}
                              >
                                {label}
                                <ListBox.ItemIndicator />
                              </ListBox.Item>
                            );
                          })}
                        </ListBox>
                      </Select.Popover>
                    </Select>

                    {selectedRollbackTarget?.hasDatabaseBackup && (
                      <div className="rounded-xl border border-border/70 bg-surface p-3">
                        <Switch
                          size="sm"
                          isSelected={restoreDatabase}
                          onChange={onRestoreDatabaseChange}
                        >
                          <Switch.Content>
                            <Switch.Control>
                              <Switch.Thumb />
                            </Switch.Control>
                            <Label className="flex items-center gap-1.5 text-xs font-medium">
                              <Database className="size-3.5 text-muted" />
                              <span>同时恢复升级前的 SQLite 数据快照</span>
                            </Label>
                          </Switch.Content>
                          <Description className="flex flex-col gap-1">
                            <span className="font-mono text-[11px] text-foreground/80">
                              {selectedRollbackTarget.backupFileName || "sqlite-backup.db"}
                              {typeof selectedRollbackTarget.backupSizeBytes === "number"
                                ? ` · ${formatBytes(selectedRollbackTarget.backupSizeBytes)}`
                                : ""}
                              {selectedRollbackTarget.backupCreatedAt
                                ? ` · ${formatDateTime(selectedRollbackTarget.backupCreatedAt)}`
                                : ""}
                            </span>
                            <span className="text-[11px] leading-relaxed text-muted">
                              默认仅回退程序以保留期间数据，若跨库结构迁移异常可勾选连库回退。
                            </span>
                          </Description>
                        </Switch>
                      </div>
                    )}

                    <div className="flex items-center justify-end">
                      <Button
                        size="sm"
                        variant="danger-soft"
                        isDisabled={!selectedRollbackTarget}
                        onPress={onOpenRollbackConfirm}
                      >
                        <ArrowRotateLeft className="size-3.5" />
                        回退并平滑重启
                      </Button>
                    </div>
                  </Surface>
                )}
              </>
            )}
          </Modal.Body>

          <Modal.Footer className="flex flex-wrap items-center justify-between gap-2">
            <Button
              size="sm"
              variant="secondary"
              isPending={isCheckingVersion}
              onPress={onCheckVersion}
            >
              <ArrowsRotateRight className="size-3.5" />
              立即检查
            </Button>

            <div className="flex items-center gap-2">
              {data?.updateAvailable && data.latestVersion && (
                <Button size="sm" variant="primary" onPress={onViewNewVersion}>
                  查看新版本
                </Button>
              )}
              <Button size="sm" variant="ghost" onPress={onClose}>
                关闭
              </Button>
            </div>
          </Modal.Footer>
        </Modal.Dialog>
      </Modal.Container>
    </Modal.Backdrop>
  );
}
