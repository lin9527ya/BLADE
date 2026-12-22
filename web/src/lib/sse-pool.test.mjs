import { createSSEPool } from "./sse-pool.ts";
import assert from "node:assert/strict";
import test from "node:test";

class FakeEventSource {
  url;
  closed = false;
  onopen = null;
  onerror = null;
  listeners = new Map();

  constructor(url) {
    this.url = url;
  }

  addEventListener(type, fn) {
    let set = this.listeners.get(type);
    if (!set) {
      set = new Set();
      this.listeners.set(type, set);
    }
    set.add(fn);
  }

  removeEventListener(type, fn) {
    this.listeners.get(type)?.delete(fn);
  }

  emitOpen() {
    this.onopen?.({});
  }

  emitError() {
    this.onerror?.({});
  }

  emit(type, data) {
    for (const fn of this.listeners.get(type) ?? []) {
      fn({ data });
    }
  }

  close() {
    this.closed = true;
  }
}

test("SSE 连接池复用同 URL 连接并分发给多个订阅者", () => {
  const created = [];
  const pool = createSSEPool({
    createEventSource: (url) => {
      const es = new FakeEventSource(url);
      created.push(es);
      return es;
    },
    closeDelayMs: 0,
  });

  const gotA = [];
  const gotB = [];
  const statusesB = [];
  const unsubA = pool.subscribe(
    "/api/tasks/1/events",
    "task",
    (raw) => gotA.push(raw),
    () => {},
  );
  const unsubB = pool.subscribe(
    "/api/tasks/1/events",
    "task",
    (raw) => gotB.push(raw),
    (s) => statusesB.push(s),
  );

  assert.equal(created.length, 1);
  assert.equal(pool.activeCount(), 1);

  created[0].emitOpen();
  created[0].emit("task", '{"id":"1"}');

  assert.deepEqual(gotA, ['{"id":"1"}']);
  assert.deepEqual(gotB, ['{"id":"1"}']);
  assert.equal(statusesB.at(-1), "open");

  // 退订 A 不影响 B
  unsubA();
  assert.equal(created[0].closed, false);
  created[0].emit("task", '{"id":"2"}');
  assert.deepEqual(gotA, ['{"id":"1"}']);
  assert.deepEqual(gotB, ['{"id":"1"}', '{"id":"2"}']);

  // 全部退订后关闭底层 EventSource
  unsubB();
  assert.equal(created[0].closed, true);
  assert.equal(pool.activeCount(), 0);
});

test("SSE 连接池在延迟回收窗口内重订阅会复用旧连接", async () => {
  const created = [];
  const pool = createSSEPool({
    createEventSource: (url) => {
      const es = new FakeEventSource(url);
      created.push(es);
      return es;
    },
    closeDelayMs: 40,
  });

  const unsub1 = pool.subscribe(
    "/api/tasks/2/events",
    "task",
    () => {},
    () => {},
  );
  unsub1();
  assert.equal(created[0].closed, false);

  // 在 40ms 内立即重新订阅，应复用原连接
  const unsub2 = pool.subscribe(
    "/api/tasks/2/events",
    "task",
    () => {},
    () => {},
  );
  assert.equal(created.length, 1);

  await new Promise((r) => setTimeout(r, 60));
  assert.equal(created[0].closed, false);

  unsub2();
  await new Promise((r) => setTimeout(r, 60));
  assert.equal(created[0].closed, true);
  assert.equal(pool.activeCount(), 0);
});
