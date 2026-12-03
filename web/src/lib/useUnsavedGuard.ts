import {
  createElement,
  Fragment,
  useCallback,
  useEffect,
  useRef,
  useState,
  type ReactNode,
} from "react";
import { useBlocker, useRouter } from "@tanstack/react-router";
import { UnsavedGuardDialog } from "../components/common/UnsavedChangesBar";

interface BlockerActions {
  proceed: () => void;
  reset: () => void;
}

interface RouterBlockerBridgeProps {
  isDirtyRef: React.MutableRefObject<boolean>;
  onBlockedChange: (actions: BlockerActions | null) => void;
}

/**
 * Isolated component mounted only when a TanStack RouterProvider is active,
 * ensuring standalone unit tests without a RouterProvider never throw.
 */
function RouterBlockerBridge({
  isDirtyRef,
  onBlockedChange,
}: RouterBlockerBridgeProps) {
  const shouldBlockFn = useCallback(
    ({
      current,
      next,
    }: {
      current: { pathname: string };
      next: { pathname: string };
    }) => {
      return isDirtyRef.current && current.pathname !== next.pathname;
    },
    [isDirtyRef],
  );

  const blocker = useBlocker({
    shouldBlockFn,
    enableBeforeUnload: false,
    withResolver: true,
  });

  useEffect(() => {
    if (blocker.status === "blocked") {
      onBlockedChange({
        proceed: blocker.proceed,
        reset: blocker.reset,
      });
    } else {
      onBlockedChange(null);
    }
  }, [blocker.status, blocker.proceed, blocker.reset, onBlockedChange]);

  return null;
}

export interface UseUnsavedGuardOptions {
  isDirty: boolean;
  /** Return false (or reject) to keep the user on the current view when save fails */
  onSave: () => boolean | void | Promise<boolean | void>;
  onDiscard?: () => void;
  title?: string;
  description?: string;
}

export interface UseUnsavedGuardResult {
  isDialogOpen: boolean;
  isSaving: boolean;
  /** Run an in-page transition (tab switch, drawer close) with unsaved confirmation */
  confirmOrRun: (action: () => void) => void;
  /** Mount this node once inside the page/component to enable route blocking + AlertDialog */
  guardDialog: ReactNode;
}

export function useUnsavedGuard({
  isDirty,
  onSave,
  onDiscard,
  title,
  description,
}: UseUnsavedGuardOptions): UseUnsavedGuardResult {
  const router = useRouter({ warn: false });
  const hasRouter = Boolean(router);

  const isDirtyRef = useRef(isDirty);
  isDirtyRef.current = isDirty;

  const onSaveRef = useRef(onSave);
  onSaveRef.current = onSave;

  const onDiscardRef = useRef(onDiscard);
  onDiscardRef.current = onDiscard;

  const [routerBlocker, setRouterBlocker] = useState<BlockerActions | null>(null);
  const [actionDialogOpen, setActionDialogOpen] = useState(false);
  const [isSaving, setIsSaving] = useState(false);
  const pendingActionRef = useRef<(() => void) | null>(null);

  // Guard browser refresh / tab close when dirty
  useEffect(() => {
    if (!isDirty || typeof window === "undefined") return;
    const handleBeforeUnload = (event: BeforeUnloadEvent) => {
      event.preventDefault();
      event.returnValue = "";
    };
    window.addEventListener("beforeunload", handleBeforeUnload);
    return () => {
      window.removeEventListener("beforeunload", handleBeforeUnload);
    };
  }, [isDirty]);

  const confirmOrRun = useCallback((action: () => void) => {
    if (!isDirtyRef.current) {
      action();
      return;
    }
    pendingActionRef.current = action;
    setActionDialogOpen(true);
  }, []);

  const handleContinue = useCallback(() => {
    if (routerBlocker) {
      routerBlocker.reset();
      setRouterBlocker(null);
    }
    pendingActionRef.current = null;
    setActionDialogOpen(false);
  }, [routerBlocker]);

  const handleDiscardAndLeave = useCallback(() => {
    const pendingAction = pendingActionRef.current;
    const activeRouterBlocker = routerBlocker;
    pendingActionRef.current = null;
    setActionDialogOpen(false);
    setRouterBlocker(null);
    isDirtyRef.current = false;

    onDiscardRef.current?.();

    if (activeRouterBlocker) {
      activeRouterBlocker.proceed();
    } else if (pendingAction) {
      pendingAction();
    }
  }, [routerBlocker]);

  const handleSaveAndLeave = useCallback(async () => {
    const pendingAction = pendingActionRef.current;
    const activeRouterBlocker = routerBlocker;
    setIsSaving(true);
    try {
      const result = await onSaveRef.current();
      if (result === false) {
        if (activeRouterBlocker) {
          activeRouterBlocker.reset();
          setRouterBlocker(null);
        }
        pendingActionRef.current = null;
        setActionDialogOpen(false);
        return;
      }

      pendingActionRef.current = null;
      setActionDialogOpen(false);
      setRouterBlocker(null);
      isDirtyRef.current = false;

      if (activeRouterBlocker) {
        activeRouterBlocker.proceed();
      } else if (pendingAction) {
        pendingAction();
      }
    } catch {
      if (activeRouterBlocker) {
        activeRouterBlocker.reset();
        setRouterBlocker(null);
      }
      pendingActionRef.current = null;
      setActionDialogOpen(false);
    } finally {
      setIsSaving(false);
    }
  }, [routerBlocker]);

  const isDialogOpen = actionDialogOpen || routerBlocker !== null;

  const guardDialog = createElement(
    Fragment,
    null,
    hasRouter
      ? createElement(RouterBlockerBridge, {
          isDirtyRef,
          onBlockedChange: setRouterBlocker,
        })
      : null,
    createElement(UnsavedGuardDialog, {
      isOpen: isDialogOpen,
      isSaving,
      title,
      description,
      onContinue: handleContinue,
      onDiscardAndLeave: handleDiscardAndLeave,
      onSaveAndLeave: handleSaveAndLeave,
    }),
  );

  return {
    isDialogOpen,
    isSaving,
    confirmOrRun,
    guardDialog,
  };
}
