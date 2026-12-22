"use client";

import { useEffect, useRef, useState } from "react";

import { defaultSSEPool, type SSEStatus } from "@/lib/sse-pool";

/**
 * useSSE subscribes to one named EventSource event via the shared in-tab SSE pool
 * and returns connection state (`connected`, `status`, `lastEventAt`).
 * The handler is kept in a ref so callers do not need useCallback; a changed
 * handler does not reconnect the stream.
 *
 * Multiple components subscribing to the same URL share a single underlying
 * EventSource to avoid exhausting the browser's per-origin connection budget.
 */
export function useSSE<T>(
  url: string | null,
  eventName: string,
  onEvent: (data: T) => void,
  enabled = true,
): { connected: boolean; status: SSEStatus; lastEventAt: number } {
  const [status, setStatus] = useState<SSEStatus>("closed");
  const [lastEventAt, setLastEventAt] = useState(0);
  const handlerRef = useRef(onEvent);
  handlerRef.current = onEvent;

  useEffect(() => {
    if (!enabled || !url || typeof window === "undefined") {
      setStatus("closed");
      return;
    }
    return defaultSSEPool.subscribe(
      url,
      eventName,
      (rawData) => {
        try {
          handlerRef.current(JSON.parse(rawData) as T);
        } catch {
          // A malformed frame must not tear down the stream; the next snapshot wins.
        }
      },
      (nextStatus, nextAt) => {
        setStatus(nextStatus);
        if (nextAt > 0) setLastEventAt(nextAt);
      },
    );
  }, [url, eventName, enabled]);

  return { connected: status === "open", status, lastEventAt };
}
