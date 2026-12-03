import { AnimatePresence, motion, useReducedMotion } from "motion/react";
import { AlertDialog, Button } from "@heroui/react";
import { Check } from "@gravity-ui/icons";

export interface UnsavedChangesBarProps {
  isDirty: boolean;
  isSaving?: boolean;
  message?: string;
  discardLabel?: string;
  saveLabel?: string;
  variant?: "floating" | "inline";
  showActions?: boolean;
  onDiscard: () => void;
  onSave: () => boolean | void | Promise<boolean | void>;
}

export function UnsavedChangesBar({
  isDirty,
  isSaving = false,
  message = "当前页面有未保存的配置更改",
  discardLabel = "放弃修改",
  saveLabel = "保存更改",
  variant = "floating",
  showActions = true,
  onDiscard,
  onSave,
}: UnsavedChangesBarProps) {
  const prefersReducedMotion = useReducedMotion();

  if (variant === "inline") {
    if (!isDirty) return null;
    return (
      <div
        role="status"
        aria-live="polite"
        data-testid="unsaved-changes-bar"
        className="flex flex-wrap items-center justify-between gap-2.5 rounded-xl border border-warning/40 bg-warning/10 px-3.5 py-2.5 text-xs"
      >
        <div className="flex min-w-0 items-center gap-2">
          <span
            aria-hidden="true"
            className="inline-block size-2 shrink-0 rounded-full bg-warning shadow-[0_0_8px_var(--warning)]"
          />
          <span className="font-medium text-foreground">{message}</span>
        </div>
        {showActions && (
          <div className="flex shrink-0 items-center gap-1.5">
            <Button
              size="sm"
              variant="tertiary"
              isDisabled={isSaving}
              onPress={onDiscard}
            >
              {discardLabel}
            </Button>
            <Button
              size="sm"
              variant="primary"
              isPending={isSaving}
              onPress={() => void onSave()}
            >
              <Check className="size-3.5" />
              {saveLabel}
            </Button>
          </div>
        )}
      </div>
    );
  }

  return (
    <AnimatePresence>
      {isDirty && (
        <motion.div
          role="status"
          aria-live="polite"
          data-testid="unsaved-changes-bar"
          className="unsaved-bar-floating px-4 py-2.5"
          initial={prefersReducedMotion ? { opacity: 1 } : { opacity: 0, y: 24, scale: 0.96 }}
          animate={{ opacity: 1, y: 0, scale: 1 }}
          exit={prefersReducedMotion ? { opacity: 0 } : { opacity: 0, y: 18, scale: 0.97 }}
          transition={
            prefersReducedMotion
              ? { duration: 0 }
              : { type: "spring", stiffness: 420, damping: 30 }
          }
        >
          <div className="flex flex-wrap items-center justify-between gap-3">
            <div className="flex min-w-0 items-center gap-2.5">
              <span
                aria-hidden="true"
                className="inline-block size-2.5 shrink-0 rounded-full bg-warning shadow-[0_0_10px_var(--warning)]"
              />
              <span className="text-sm font-medium text-foreground">{message}</span>
            </div>

            {showActions && (
              <div className="flex shrink-0 items-center gap-2">
                <Button
                  size="sm"
                  variant="tertiary"
                  isDisabled={isSaving}
                  onPress={onDiscard}
                >
                  {discardLabel}
                </Button>
                <Button
                  size="sm"
                  variant="primary"
                  isPending={isSaving}
                  onPress={() => void onSave()}
                >
                  <Check className="size-3.5" />
                  {saveLabel}
                </Button>
              </div>
            )}
          </div>
        </motion.div>
      )}
    </AnimatePresence>
  );
}

export interface UnsavedGuardDialogProps {
  isOpen: boolean;
  isSaving?: boolean;
  title?: string;
  description?: string;
  onContinue: () => void;
  onDiscardAndLeave: () => void;
  onSaveAndLeave: () => void | Promise<void>;
}

export function UnsavedGuardDialog({
  isOpen,
  isSaving = false,
  title = "有未保存的配置更改",
  description = "当前页面存在尚未保存的配置修改。继续离开将会丢失这些变更，您可以选择继续编辑、放弃修改或先保存再离开。",
  onContinue,
  onDiscardAndLeave,
  onSaveAndLeave,
}: UnsavedGuardDialogProps) {
  return (
    <AlertDialog.Backdrop
      isOpen={isOpen}
      onOpenChange={(open) => {
        if (!open && !isSaving) {
          onContinue();
        }
      }}
      isDismissable={false}
      variant="blur"
    >
      <AlertDialog.Container placement="center" size="sm">
        <AlertDialog.Dialog aria-label={title}>
          <AlertDialog.Header>
            <AlertDialog.Icon status="warning" />
            <AlertDialog.Heading>{title}</AlertDialog.Heading>
          </AlertDialog.Header>
          <AlertDialog.Body>
            <p className="text-sm leading-relaxed text-muted">{description}</p>
          </AlertDialog.Body>
          <AlertDialog.Footer className="flex-wrap gap-2">
            <Button
              variant="tertiary"
              isDisabled={isSaving}
              onPress={onContinue}
            >
              继续编辑
            </Button>
            <Button
              variant="danger-soft"
              isDisabled={isSaving}
              onPress={onDiscardAndLeave}
            >
              放弃并离开
            </Button>
            <Button
              variant="primary"
              isPending={isSaving}
              onPress={() => void onSaveAndLeave()}
            >
              保存并离开
            </Button>
          </AlertDialog.Footer>
        </AlertDialog.Dialog>
      </AlertDialog.Container>
    </AlertDialog.Backdrop>
  );
}
