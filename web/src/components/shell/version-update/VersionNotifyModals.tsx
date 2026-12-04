import {
  Alert,
  Button,
  Chip,
  Disclosure,
  Modal,
  Surface,
} from "@heroui/react";
import {
  ArrowUpFromLine,
  ArrowUpRightFromSquare,
  Copy,
  Rocket,
  Sparkles,
  Terminal,
} from "@gravity-ui/icons";
import {
  formatVersionTag,
  isPrerelease,
  type SystemVersionResponse,
} from "../../../lib/version-update";
import {
  copyTextWithToast,
  ReleaseEntriesList,
} from "./versionUpdateHelpers";

export interface WhatsNewModalProps {
  isOpen: boolean;
  data: SystemVersionResponse | undefined;
  onAcknowledge: () => void;
  onOpenAbout: () => void;
}

export function WhatsNewModal({
  isOpen,
  data,
  onAcknowledge,
  onOpenAbout,
}: WhatsNewModalProps) {
  return (
    <Modal.Backdrop
      isOpen={isOpen}
      onOpenChange={(open) => {
        if (!open) onAcknowledge();
      }}
      variant="blur"
      isDismissable
    >
      <Modal.Container placement="center" size="lg" scroll="inside">
        <Modal.Dialog aria-label="已更新到新版本">
          <Modal.CloseTrigger />
          <Modal.Header>
            <div className="flex items-center gap-2.5">
              <div className="flex size-9 shrink-0 items-center justify-center rounded-xl bg-accent/15 text-accent">
                <Sparkles className="size-5" />
              </div>
              <div className="flex flex-wrap items-center gap-2">
                <Modal.Heading>
                  已更新到 {formatVersionTag(data?.version)}
                </Modal.Heading>
                {isPrerelease(data?.version) && (
                  <Chip size="sm" variant="soft" color="warning">
                    预发布
                  </Chip>
                )}
              </div>
            </div>
          </Modal.Header>
          <Modal.Body className="flex flex-col gap-3">
            <p className="text-xs text-muted">
              以下是自上次访问以来的离线变更说明：
            </p>
            <ReleaseEntriesList entries={data?.whatsNew ?? []} />
          </Modal.Body>
          <Modal.Footer className="flex items-center justify-between gap-2">
            <Button
              size="sm"
              variant="ghost"
              onPress={() => {
                onAcknowledge();
                onOpenAbout();
              }}
            >
              版本管理
            </Button>
            <Button size="sm" variant="primary" onPress={onAcknowledge}>
              我知道了
            </Button>
          </Modal.Footer>
        </Modal.Dialog>
      </Modal.Container>
    </Modal.Backdrop>
  );
}

export interface UpdateAvailableModalProps {
  isOpen: boolean;
  data: SystemVersionResponse | undefined;
  targetLatestVersion: string;
  manualCommands: {
    dockerPull: string;
    dockerCompose: string;
    binaryInstall: string;
  };
  manualCommandsExpanded: boolean;
  onManualCommandsExpandedChange: (expanded: boolean) => void;
  onClose: () => void;
  onDismissForever: () => void;
  onStartUpdateConfirm: () => void;
}

export function UpdateAvailableModal({
  isOpen,
  data,
  targetLatestVersion,
  manualCommands,
  manualCommandsExpanded,
  onManualCommandsExpandedChange,
  onClose,
  onDismissForever,
  onStartUpdateConfirm,
}: UpdateAvailableModalProps) {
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
        <Modal.Dialog aria-label="发现新版本">
          <Modal.CloseTrigger />
          <Modal.Header>
            <div className="flex items-center gap-2.5">
              <div className="flex size-9 shrink-0 items-center justify-center rounded-xl bg-accent/15 text-accent">
                <Rocket className="size-5" />
              </div>
              <div className="flex flex-col gap-0.5">
                <div className="flex flex-wrap items-center gap-2">
                  <Modal.Heading>
                    发现新版本 {formatVersionTag(targetLatestVersion)}
                  </Modal.Heading>
                  {isPrerelease(targetLatestVersion) && (
                    <Chip size="sm" variant="soft" color="warning">
                      预发布
                    </Chip>
                  )}
                </div>
                <p className="text-xs text-muted">
                  当前运行 {formatVersionTag(data?.version)} → 目标版本{" "}
                  {formatVersionTag(targetLatestVersion)}
                </p>
              </div>
            </div>
          </Modal.Header>
          <Modal.Body className="flex flex-col gap-3.5">
            {data?.selfUpdate.phase === "failed" && (
              <Alert status="danger">
                <Alert.Indicator />
                <Alert.Content>
                  <Alert.Title>上次在线更新未能完成</Alert.Title>
                  <Alert.Description>
                    {data.selfUpdate.error || "更新过程中发生错误"}
                    （当前运行中的网关未受影响）
                  </Alert.Description>
                </Alert.Content>
              </Alert>
            )}

            {data && !data.selfUpdate.supported && data.selfUpdate.unsupportedReason && (
              <Alert status="default">
                <Alert.Indicator />
                <Alert.Content>
                  <Alert.Title>当前环境不支持页面一键更新</Alert.Title>
                  <Alert.Description>
                    {data.selfUpdate.unsupportedReason}
                  </Alert.Description>
                </Alert.Content>
              </Alert>
            )}

            <ReleaseEntriesList
              entries={data?.updates ?? []}
              emptyHint="暂未获取到该版本的详细变更摘要，可点击下方链接查看 Release 说明。"
            />

            <Surface
              variant="secondary"
              className="rounded-xl border border-border/70 p-3"
            >
              <Disclosure
                isExpanded={manualCommandsExpanded || !data?.selfUpdate.supported}
                onExpandedChange={onManualCommandsExpandedChange}
              >
                <Disclosure.Heading>
                  <Disclosure.Trigger className="flex w-full items-center justify-between gap-2 text-left text-xs font-medium text-foreground">
                    <span className="flex items-center gap-1.5">
                      <Terminal className="size-3.5 text-muted" />
                      <span>手动升级命令（Docker / Compose / 二进制）</span>
                    </span>
                    <Disclosure.Indicator />
                  </Disclosure.Trigger>
                </Disclosure.Heading>
                <Disclosure.Content>
                  <div className="mt-3 flex flex-col gap-2.5 text-xs">
                    {(
                      [
                        { label: "Docker 镜像拉取", cmd: manualCommands.dockerPull },
                        {
                          label: "Docker Compose 滚动更新",
                          cmd: manualCommands.dockerCompose,
                        },
                        {
                          label: "Linux 二进制替换安装",
                          cmd: manualCommands.binaryInstall,
                        },
                      ] as const
                    ).map((item) => (
                      <div key={item.label} className="flex flex-col gap-1">
                        <div className="flex items-center justify-between gap-2">
                          <span className="text-[11px] font-medium text-muted">
                            {item.label}
                          </span>
                          <Button
                            size="sm"
                            variant="ghost"
                            className="h-6 min-w-0 px-2 text-[11px]"
                            onPress={() =>
                              void copyTextWithToast(item.cmd, `已复制「${item.label}」命令`)
                            }
                          >
                            <Copy className="size-3" />
                            复制
                          </Button>
                        </div>
                        <pre className="overflow-x-auto rounded-lg bg-surface px-2.5 py-2 font-mono text-[11px] text-foreground">
                          {item.cmd}
                        </pre>
                      </div>
                    ))}
                  </div>
                </Disclosure.Content>
              </Disclosure>
            </Surface>
          </Modal.Body>
          <Modal.Footer className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex items-center gap-2">
              {targetLatestVersion && (
                <Button size="sm" variant="ghost" onPress={onDismissForever}>
                  忽略此版本
                </Button>
              )}
              {data?.releaseUrl && (
                <a
                  href={data.releaseUrl}
                  target="_blank"
                  rel="noopener noreferrer"
                  className="inline-flex items-center gap-1 text-xs font-medium text-accent hover:underline"
                >
                  <span>Release 详情</span>
                  <ArrowUpRightFromSquare className="size-3.5" />
                </a>
              )}
            </div>
            <div className="flex items-center gap-2">
              <Button size="sm" variant="secondary" onPress={onClose}>
                关闭
              </Button>
              {data?.selfUpdate.supported && targetLatestVersion && (
                <Button size="sm" variant="primary" onPress={onStartUpdateConfirm}>
                  <ArrowUpFromLine className="size-3.5" />
                  一键更新到 {formatVersionTag(targetLatestVersion)}
                </Button>
              )}
            </div>
          </Modal.Footer>
        </Modal.Dialog>
      </Modal.Container>
    </Modal.Backdrop>
  );
}
