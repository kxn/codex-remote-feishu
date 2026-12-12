import { useEffect, useRef } from "react";
import { isAuthExpiredError, requestJSON } from "./api";

export interface UseSessionKeepaliveOptions {
  endpoint: string;
  enabled: boolean;
  intervalMs?: number;
  debounceMs?: number;
  onTick?: (at: Date) => void;
  onAuthExpired?: () => void;
  onNetworkError?: () => void;
}

export function useSessionKeepalive(options: UseSessionKeepaliveOptions): void {
  const {
    endpoint,
    enabled,
    intervalMs = 3 * 60 * 1000,
    debounceMs = 15 * 1000,
    onTick,
    onAuthExpired,
    onNetworkError,
  } = options;

  const callbacksRef = useRef({ onTick, onAuthExpired, onNetworkError });
  callbacksRef.current = { onTick, onAuthExpired, onNetworkError };

  useEffect(() => {
    if (!enabled) {
      return;
    }

    let disposed = false;
    let inFlight = false;
    let lastPingAt = 0;

    const ping = async (force: boolean) => {
      if (disposed || inFlight) {
        return;
      }
      if (typeof document !== "undefined" && document.visibilityState === "hidden") {
        return;
      }
      const now = Date.now();
      if (!force && lastPingAt > 0 && now - lastPingAt < debounceMs) {
        return;
      }
      inFlight = true;
      lastPingAt = now;
      try {
        await requestJSON<{ ok: boolean; now?: string }>(endpoint, { method: "GET" }, { timeoutMs: 8000 });
        if (!disposed) {
          callbacksRef.current.onTick?.(new Date());
        }
      } catch (err) {
        if (disposed) {
          return;
        }
        if (isAuthExpiredError(err)) {
          callbacksRef.current.onAuthExpired?.();
        } else {
          callbacksRef.current.onNetworkError?.();
        }
      } finally {
        inFlight = false;
      }
    };

    const timer = window.setInterval(() => {
      void ping(false);
    }, intervalMs);

    const onVisibilityChange = () => {
      if (document.visibilityState === "visible") {
        void ping(false);
      }
    };
    const onOnline = () => {
      void ping(true);
    };

    document.addEventListener("visibilitychange", onVisibilityChange);
    window.addEventListener("online", onOnline);

    return () => {
      disposed = true;
      window.clearInterval(timer);
      document.removeEventListener("visibilitychange", onVisibilityChange);
      window.removeEventListener("online", onOnline);
    };
  }, [debounceMs, enabled, endpoint, intervalMs]);
}
