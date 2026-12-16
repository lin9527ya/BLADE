import { buildWorkbenchUrl, isWorkbenchSection, resolveWorkbenchSection } from "./workbench-tab.ts";
import assert from "node:assert/strict";
import test from "node:test";

const SECTIONS = [{ id: "tools" }, { id: "skills" }, { id: "mcp" }];
const DEFAULT = "tools";

test("合法 tab 命中对应分区", () => {
  assert.equal(resolveWorkbenchSection({ sections: SECTIONS, tab: "mcp", defaultSection: DEFAULT }), "mcp");
  assert.ok(isWorkbenchSection(SECTIONS, "skills"));
});

test("缺失或非法 tab 回落默认分区", () => {
  assert.equal(resolveWorkbenchSection({ sections: SECTIONS, tab: null, defaultSection: DEFAULT }), DEFAULT);
  assert.equal(resolveWorkbenchSection({ sections: SECTIONS, tab: "nope", defaultSection: DEFAULT }), DEFAULT);
  assert.equal(resolveWorkbenchSection({ sections: SECTIONS, tab: "", defaultSection: DEFAULT }), DEFAULT);
  assert.equal(isWorkbenchSection(SECTIONS, "nope"), false);
});

test("别名壳页的 initialSection 优先于 URL 参数", () => {
  assert.equal(
    resolveWorkbenchSection({ sections: SECTIONS, initialSection: "skills", tab: "mcp", defaultSection: DEFAULT }),
    "skills",
  );
});

test("切换非默认分区写入 tab，并保留其它查询参数与 hash", () => {
  assert.equal(
    buildWorkbenchUrl({
      href: "http://127.0.0.1:9898/function/loot?kind=cred&x=1#top",
      section: "attempts",
      defaultSection: "ledger",
    }),
    "/function/loot?kind=cred&x=1&tab=attempts#top",
  );
});

test("切回默认分区删除 tab，其它参数不变", () => {
  assert.equal(
    buildWorkbenchUrl({
      href: "http://127.0.0.1:9898/function/loot?kind=cred&tab=attempts",
      section: "ledger",
      defaultSection: "ledger",
    }),
    "/function/loot?kind=cred",
  );
  assert.equal(
    buildWorkbenchUrl({
      href: "http://127.0.0.1:9898/system/capabilities?tab=mcp",
      section: "tools",
      defaultSection: "tools",
    }),
    "/system/capabilities",
  );
});
