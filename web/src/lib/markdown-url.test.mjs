import { markdownImagePolicy } from "./markdown-url.ts";
import assert from "node:assert/strict";
import test from "node:test";

test("同源相对路径与 /api 截图允许加载", () => {
  assert.equal(markdownImagePolicy("/api/tasks/1/mobile/screenshots/a.png").kind, "load");
  assert.equal(markdownImagePolicy("./a.png").kind, "load");
  assert.equal(markdownImagePolicy("../a.png").kind, "load");
});

test("外部 http(s) 图片不自动加载，只渲染为外链", () => {
  for (const u of ["http://honeypot.example/x.png", "https://honeypot.example/x.png", "//honeypot.example/x.png"]) {
    const d = markdownImagePolicy(u);
    assert.equal(d.kind, "external", u);
    assert.equal(d.external, true, u);
  }
});

test("data 仅允许光栅图片，blob 允许；svg/javascript/file 拒绝", () => {
  assert.equal(markdownImagePolicy("data:image/png;base64,AAAA").kind, "load");
  assert.equal(markdownImagePolicy("data:image/jpeg;base64,AAAA").kind, "load");
  assert.equal(markdownImagePolicy("blob:https://app/123").kind, "load");
  for (const u of [
    "data:image/svg+xml;base64,AAAA",
    "javascript:alert(1)",
    "file:///etc/passwd",
    "vbscript:msgbox(1)",
    "",
  ]) {
    assert.equal(markdownImagePolicy(u).kind, "blocked", u);
  }
});
