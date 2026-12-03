import { useEffect, useRef, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";

export type LiveConnectionState = "live" | "polling" | "reconnecting";

/**
 * Connects to `/api/admin/events` SSE when available and invalidates live telemetry queries
 * with throttling. Gracefully falls back to polling mode if the SSE endpoint is unavailable.
 */
export function useLiveEvents(enabled: boolean): LiveConnectionState {
  const queryClient = useQueryClient();
  const [state, setState] = useState<LiveConnectionState>("polling");
  const lastInvalidateRef = useRef<number>(0);

  useEffect(() => {
    if (!enabled || typeof window === "undefined" || typeof EventSource === "undefined") {
      setState("polling");
      return;
    }

    let closed = false;
    let source: EventSource | null = null;
    let reconnectTimer: number | null = null;
    let consecutiveErrors = 0;

    const triggerInvalidate = () => {
      const now = Date.now();
      if (now - lastInvalidateRef.current < 1200) return;
      lastInvalidateRef.current = now;
      void queryClient.invalidateQueries({ queryKey: ["overview"] });
      void queryClient.invalidateQueries({ queryKey: ["sessions"] });
      void queryClient.invalidateQueries({ queryKey: ["routing-flows"] });
      void queryClient.invalidateQueries({ queryKey: ["system-events"] });
    };

    const connect = () => {
      if (closed) return;
      try {
        source = new EventSource("/api/admin/events", { withCredentials: true });
      } catch {
        setState("polling");
        return;
      }

      source.onopen = () => {
        if (closed) return;
        consecutiveErrors = 0;
        setState("live");
      };

      source.onmessage = () => {
        if (closed) return;
        triggerInvalidate();
      };

      source.addEventListener("telemetry", () => {
        if (closed) return;
        triggerInvalidate();
      });

      source.addEventListener("topology", () => {
        if (closed) return;
        triggerInvalidate();
      });

      source.addEventListener("request", () => {
        if (closed) return;
        triggerInvalidate();
      });

      source.onerror = () => {
        if (closed) return;
        source?.close();
        source = null;
        consecutiveErrors += 1;
        if (consecutiveErrors >= 2) {
          setState("polling");
          reconnectTimer = window.setTimeout(connect, 30_000);
        } else {
          setState("reconnecting");
          reconnectTimer = window.setTimeout(connect, 5_000);
        }
      };
    };

    connect();

    return () => {
      closed = true;
      if (reconnectTimer !== null) {
        window.clearTimeout(reconnectTimer);
      }
      source?.close();
    };
  }, [enabled, queryClient]);

  return state;
}
