// 进程内引用计数 SSE 连接池：
// 同一浏览器标签页内，多个组件/Hook 订阅相同 URL（例如任务详情页顶栏与会话 Tab
// 同时监听 `/api/tasks/{id}/events`）时复用同一条 EventSource，避免：
//   1. 消耗浏览器 HTTP/1.1 同源 6 连接上限，拖慢常规 API 请求；
//   2. 重复占用后端 liveHub 订阅槽位与重复广播解析；
//   3. 路由/Tab 短暂切换时反复断开重连（退订后延迟 1.5s 回收）。

export type SSEStatus = "closed" | "connecting" | "open" | "reconnecting";

export interface SSEEventSourceLike {
  addEventListener(type: string, listener: (event: Event) => void): void;
  removeEventListener(type: string, listener: (event: Event) => void): void;
  close(): void;
  onopen: ((event: Event) => void) | null;
  onerror: ((event: Event) => void) | null;
}

export type EventSourceFactory = (url: string) => SSEEventSourceLike;

interface Subscriber {
  eventName: string;
  onData: (rawData: string) => void;
  onState: (status: SSEStatus, lastEventAt: number) => void;
}

interface PoolEntry {
  url: string;
  es: SSEEventSourceLike;
  status: SSEStatus;
  lastEventAt: number;
  openedOnce: boolean;
  subscribers: Set<Subscriber>;
  listeners: Map<string, (event: Event) => void>;
  closeTimer: ReturnType<typeof setTimeout> | null;
}

export interface SSEPool {
  subscribe(
    url: string,
    eventName: string,
    onData: (rawData: string) => void,
    onState: (status: SSEStatus, lastEventAt: number) => void,
  ): () => void;
  activeCount(): number;
  closeAll(): void;
}

export function createSSEPool(options?: { createEventSource?: EventSourceFactory; closeDelayMs?: number }): SSEPool {
  const createEventSource: EventSourceFactory =
    options?.createEventSource ?? ((url) => new EventSource(url) as unknown as SSEEventSourceLike);
  const closeDelayMs = options?.closeDelayMs ?? 1500;
  const entries = new Map<string, PoolEntry>();

  function notifyState(entry: PoolEntry) {
    for (const sub of entry.subscribers) {
      sub.onState(entry.status, entry.lastEventAt);
    }
  }

  function ensureEventListener(entry: PoolEntry, eventName: string) {
    if (entry.listeners.has(eventName)) return;
    const listener = (event: Event) => {
      const msg = event as MessageEvent<string>;
      entry.lastEventAt = Date.now();
      entry.status = "open";
      entry.openedOnce = true;
      for (const sub of entry.subscribers) {
        if (sub.eventName === eventName) {
          sub.onData(msg.data);
          sub.onState(entry.status, entry.lastEventAt);
        }
      }
    };
    entry.listeners.set(eventName, listener);
    entry.es.addEventListener(eventName, listener);
  }

  function maybeRemoveEventListener(entry: PoolEntry, eventName: string) {
    for (const sub of entry.subscribers) {
      if (sub.eventName === eventName) return;
    }
    const listener = entry.listeners.get(eventName);
    if (listener) {
      entry.es.removeEventListener(eventName, listener);
      entry.listeners.delete(eventName);
    }
  }

  function destroyEntry(entry: PoolEntry) {
    if (entry.closeTimer !== null) {
      clearTimeout(entry.closeTimer);
      entry.closeTimer = null;
    }
    for (const [eventName, listener] of entry.listeners) {
      entry.es.removeEventListener(eventName, listener);
    }
    entry.listeners.clear();
    entry.es.onopen = null;
    entry.es.onerror = null;
    entry.es.close();
    entry.status = "closed";
    entries.delete(entry.url);
  }

  function getOrCreateEntry(url: string): PoolEntry {
    const existing = entries.get(url);
    if (existing) {
      if (existing.closeTimer !== null) {
        clearTimeout(existing.closeTimer);
        existing.closeTimer = null;
      }
      return existing;
    }
    const es = createEventSource(url);
    const entry: PoolEntry = {
      url,
      es,
      status: "connecting",
      lastEventAt: 0,
      openedOnce: false,
      subscribers: new Set(),
      listeners: new Map(),
      closeTimer: null,
    };
    es.onopen = () => {
      entry.status = "open";
      entry.openedOnce = true;
      notifyState(entry);
    };
    es.onerror = () => {
      entry.status = entry.openedOnce ? "reconnecting" : "connecting";
      notifyState(entry);
    };
    entries.set(url, entry);
    return entry;
  }

  return {
    subscribe(url, eventName, onData, onState) {
      const entry = getOrCreateEntry(url);
      const sub: Subscriber = { eventName, onData, onState };
      entry.subscribers.add(sub);
      ensureEventListener(entry, eventName);
      onState(entry.status, entry.lastEventAt);

      let active = true;
      return () => {
        if (!active) return;
        active = false;
        entry.subscribers.delete(sub);
        maybeRemoveEventListener(entry, eventName);
        if (entry.subscribers.size === 0) {
          if (closeDelayMs <= 0) {
            destroyEntry(entry);
          } else {
            entry.closeTimer = setTimeout(() => {
              if (entry.subscribers.size === 0) {
                destroyEntry(entry);
              }
            }, closeDelayMs);
          }
        }
      };
    },
    activeCount() {
      return entries.size;
    },
    closeAll() {
      for (const entry of [...entries.values()]) {
        destroyEntry(entry);
      }
    },
  };
}

export const defaultSSEPool = createSSEPool();
