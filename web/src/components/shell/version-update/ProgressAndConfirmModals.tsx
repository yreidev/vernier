import { Alert, AlertDialog, Button, Modal, ProgressBar } from "@heroui/react";
import {
  formatBytes,
  formatVersionTag,
  type PendingRestart,
  type RestartOutcome,
  type RollbackTarget,
  type RolledBackNotice,
  type SystemVersionResponse,
  type UpdateStep,
} from "../../../lib/version-update";
import { CrashLogForensicsBlock, StepChecklist } from "./versionUpdateHelpers";

export interface ProgressAndConfirmModalsProps {
  progressOpen: boolean;
  canCloseProgress: boolean;
  onCloseProgress: () => void;
  progressKind: "update" | "rollback";
  restartOutcome: RestartOutcome;
  data: SystemVersionResponse | undefined;
  pendingRestart: PendingRestart | null;
  targetLatestVersion: string;
  progressData: { steps: UpdateStep[]; percent: number | null };
  elapsedSec: number;
  rolledBack: RolledBackNotice | undefined;

  confirmUpdateOpen: boolean;
  onConfirmUpdateOpenChange: (open: boolean) => void;
  isStartingUpdate: boolean;
  onConfirmStartUpdate: () => void;

  confirmRollbackOpen: boolean;
  onConfirmRollbackOpenChange: (open: boolean) => void;
  selectedRollbackTarget: RollbackTarget | undefined;
  restoreDatabase: boolean;
  isRollingBack: boolean;
  onConfirmRollback: () => void;
}

export function ProgressAndConfirmModals({
  progressOpen,
  canCloseProgress,
  onCloseProgress,
  progressKind,
  restartOutcome,
  data,
  pendingRestart,
  targetLatestVersion,
  progressData,
  elapsedSec,
  rolledBack,
  confirmUpdateOpen,
  onConfirmUpdateOpenChange,
  isStartingUpdate,
  onConfirmStartUpdate,
  confirmRollbackOpen,
  onConfirmRollbackOpenChange,
  selectedRollbackTarget,
  restoreDatabase,
  isRollingBack,
  onConfirmRollback,
}: ProgressAndConfirmModalsProps) {
  return (
    <>
      {/* Real-Time Progress Modal */}
      <Modal.Backdrop
        isOpen={progressOpen}
        onOpenChange={(open) => {
          if (!open && canCloseProgress) {
            onCloseProgress();
          }
        }}
        variant="blur"
        isDismissable={canCloseProgress}
        isKeyboardDismissDisabled={!canCloseProgress}
      >
        <Modal.Container placement="center" size="md">
          <Modal.Dialog
            aria-label={progressKind === "rollback" ? "版本回退进度" : "版本更新进度"}
          >
            <Modal.Header>
              <Modal.Heading>
                {restartOutcome === "done"
                  ? `已切换至 ${formatVersionTag(data?.version || pendingRestart?.target)}`
                  : restartOutcome === "rolled_back"
                    ? "启动异常，已触发看门狗自动回退"
                    : restartOutcome === "failed"
                      ? progressKind === "rollback"
                        ? "版本回退失败"
                        : "在线更新失败"
                      : progressKind === "rollback"
                        ? `正在回退至 ${formatVersionTag(pendingRestart?.target)}`
                        : `正在更新至 ${formatVersionTag(
                            pendingRestart?.target ||
                              data?.selfUpdate.targetVersion ||
                              targetLatestVersion,
                          )}`}
              </Modal.Heading>
            </Modal.Header>

            <Modal.Body className="flex flex-col gap-4">
              <div className="flex flex-col gap-1.5">
                <ProgressBar
                  aria-label="更新执行进度"
                  value={restartOutcome === "done" ? 100 : (progressData.percent ?? 0)}
                  isIndeterminate={
                    restartOutcome === "waiting" && progressData.percent === null
                  }
                  size="sm"
                  color={
                    restartOutcome === "failed"
                      ? "danger"
                      : restartOutcome === "rolled_back"
                        ? "warning"
                        : restartOutcome === "done"
                          ? "success"
                          : "accent"
                  }
                >
                  <ProgressBar.Track>
                    <ProgressBar.Fill />
                  </ProgressBar.Track>
                </ProgressBar>

                <div className="flex items-center justify-between text-[11px] text-muted tabular-nums">
                  <span>
                    {data?.selfUpdate.phase === "downloading" &&
                    (data.selfUpdate.doneBytes > 0 || data.selfUpdate.totalBytes > 0)
                      ? data.selfUpdate.totalBytes > 0
                        ? `已下载 ${formatBytes(data.selfUpdate.doneBytes)} / ${formatBytes(
                            data.selfUpdate.totalBytes,
                          )}`
                        : `已下载 ${formatBytes(data.selfUpdate.doneBytes)}`
                      : restartOutcome === "waiting"
                        ? "正在与网关同步实时阶段状态…"
                        : restartOutcome === "done"
                          ? "新版本已通过健康检查"
                          : "流程已结束"}
                  </span>
                  <span>已等待 {elapsedSec}s</span>
                </div>
              </div>

              <StepChecklist steps={progressData.steps} />

              {restartOutcome === "done" && (
                <Alert status="success">
                  <Alert.Indicator />
                  <Alert.Content>
                    <Alert.Title>切换完成，正在刷新页面</Alert.Title>
                    <Alert.Description>
                      网关已稳定运行于{" "}
                      {formatVersionTag(data?.version || pendingRestart?.target)}。
                    </Alert.Description>
                  </Alert.Content>
                </Alert>
              )}

              {restartOutcome === "rolled_back" && (
                <Alert status="warning">
                  <Alert.Indicator />
                  <Alert.Content>
                    <div className="flex flex-col gap-1.5">
                      <Alert.Title>
                        看门狗已自动恢复至{" "}
                        {formatVersionTag(rolledBack?.restoredVersion || data?.version)}
                      </Alert.Title>
                      <Alert.Description>
                        {rolledBack?.reason || "新版本启动或健康检查超时，服务已自动回退。"}
                      </Alert.Description>
                      {rolledBack?.crashLogTail && (
                        <CrashLogForensicsBlock
                          crashLogTail={rolledBack.crashLogTail}
                          defaultExpanded
                        />
                      )}
                    </div>
                  </Alert.Content>
                </Alert>
              )}

              {restartOutcome === "failed" && (
                <Alert status="danger">
                  <Alert.Indicator />
                  <Alert.Content>
                    <Alert.Title>当前运行中的网关未受影响</Alert.Title>
                    <Alert.Description>
                      {data?.selfUpdate.error || "更新未能完成，请检查网络或安装包校验后重试。"}
                    </Alert.Description>
                  </Alert.Content>
                </Alert>
              )}
            </Modal.Body>

            <Modal.Footer className="flex items-center justify-between gap-2">
              {canCloseProgress ? (
                <>
                  <span className="text-xs text-muted">
                    {restartOutcome === "done" ? "即将自动刷新控制台" : "可安全关闭此窗口"}
                  </span>
                  <div className="flex items-center gap-2">
                    {restartOutcome === "done" && (
                      <Button
                        size="sm"
                        variant="primary"
                        onPress={() => window.location.reload()}
                      >
                        立即刷新
                      </Button>
                    )}
                    <Button size="sm" variant="secondary" onPress={onCloseProgress}>
                      关闭
                    </Button>
                  </div>
                </>
              ) : (
                <span className="text-xs text-muted">
                  请勿关闭或刷新浏览器，重启期间将自动检测恢复状态…
                </span>
              )}
            </Modal.Footer>
          </Modal.Dialog>
        </Modal.Container>
      </Modal.Backdrop>

      {/* Update Confirmation AlertDialog */}
      <AlertDialog.Backdrop
        isOpen={confirmUpdateOpen}
        onOpenChange={onConfirmUpdateOpenChange}
        variant="blur"
      >
        <AlertDialog.Container placement="center" size="md">
          <AlertDialog.Dialog aria-label="确认一键更新">
            <AlertDialog.Header>
              <AlertDialog.Icon status="accent" />
              <AlertDialog.Heading>
                确认一键更新到 {formatVersionTag(targetLatestVersion)}？
              </AlertDialog.Heading>
            </AlertDialog.Header>
            <AlertDialog.Body>
              <div className="flex flex-col gap-2 text-xs leading-relaxed text-muted">
                <p>更新引擎将按以下安全流水线执行无损升级：</p>
                <ul className="list-disc space-y-1 pl-4 text-foreground/90">
                  <li>下载发布包并强制校验 SHA-256 完整性摘要；</li>
                  <li>
                    启动切换前执行 <code className="font-mono">--self-test</code>{" "}
                    预检，验证二进制完整性与兼容性；
                  </li>
                  <li>切换前自动备份当前 SQLite 数据库快照以供回退；</li>
                  <li>
                    平滑排空在途请求（最多等待{" "}
                    <span className="font-mono font-medium">
                      {data?.selfUpdate.graceSec ?? 30}s
                    </span>
                    ）后重启服务；
                  </li>
                  <li>
                    看门狗自愈回退保障：若新版本启动崩溃或健康检查失败，将自动回退至上一稳定版本。
                  </li>
                </ul>
              </div>
            </AlertDialog.Body>
            <AlertDialog.Footer className="flex gap-2">
              <Button
                size="sm"
                variant="secondary"
                onPress={() => onConfirmUpdateOpenChange(false)}
              >
                取消
              </Button>
              <Button
                size="sm"
                variant="primary"
                isPending={isStartingUpdate}
                onPress={onConfirmStartUpdate}
              >
                确认并开始更新
              </Button>
            </AlertDialog.Footer>
          </AlertDialog.Dialog>
        </AlertDialog.Container>
      </AlertDialog.Backdrop>

      {/* Manual Rollback Confirmation AlertDialog */}
      <AlertDialog.Backdrop
        isOpen={confirmRollbackOpen}
        onOpenChange={onConfirmRollbackOpenChange}
        variant="blur"
      >
        <AlertDialog.Container placement="center" size="md">
          <AlertDialog.Dialog aria-label="确认版本回退">
            <AlertDialog.Header>
              <AlertDialog.Icon status="warning" />
              <AlertDialog.Heading>
                确认回退至{" "}
                {selectedRollbackTarget
                  ? formatVersionTag(selectedRollbackTarget.version)
                  : "选定版本"}
                ？
              </AlertDialog.Heading>
            </AlertDialog.Header>
            <AlertDialog.Body>
              <div className="flex flex-col gap-2 text-xs leading-relaxed text-muted">
                <p>
                  网关将在最多{" "}
                  <span className="font-mono font-medium text-foreground">
                    {data?.selfUpdate.graceSec ?? 30}s
                  </span>{" "}
                  排空在途请求后平滑重启并切换至目标版本。
                </p>
                {restoreDatabase && selectedRollbackTarget?.hasDatabaseBackup ? (
                  <Alert status="warning">
                    <Alert.Indicator />
                    <Alert.Content>
                      <Alert.Title>已勾选连库回退</Alert.Title>
                      <Alert.Description>
                        将使用快照{" "}
                        <span className="font-mono">
                          {selectedRollbackTarget.backupFileName || "sqlite-backup.db"}
                        </span>{" "}
                        覆盖当前 SQLite 数据库，升级后产生的新配置与日志将丢失。
                      </Alert.Description>
                    </Alert.Content>
                  </Alert>
                ) : (
                  <p className="text-foreground/85">
                    本次仅回退网关程序，当前 SQLite 数据库与配置将完整保留。
                  </p>
                )}
              </div>
            </AlertDialog.Body>
            <AlertDialog.Footer className="flex gap-2">
              <Button
                size="sm"
                variant="secondary"
                onPress={() => onConfirmRollbackOpenChange(false)}
              >
                取消
              </Button>
              <Button
                size="sm"
                variant="danger"
                isPending={isRollingBack}
                onPress={onConfirmRollback}
              >
                确认回退并重启
              </Button>
            </AlertDialog.Footer>
          </AlertDialog.Dialog>
        </AlertDialog.Container>
      </AlertDialog.Backdrop>
    </>
  );
}
