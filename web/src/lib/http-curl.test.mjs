import { formatHttpPacketJsonBody, rawHttpToCurl } from "./http-curl.ts";
import assert from "node:assert/strict";
import test from "node:test";

test("rawHttpToCurl 生成可执行命令并正确转义单引号与过滤 hop-by-hop 头", () => {
  const raw = [
    "POST /api/login?next=1 HTTP/1.1",
    "Host: example.com",
    "Content-Type: application/json",
    "Content-Length: 28",
    "Accept-Encoding: gzip, deflate",
    "X-Note: it's ok",
    "",
    '{"user":"admin","pass":"a\'b"}',
  ].join("\r\n");

  const cmd = rawHttpToCurl(raw, "https://example.com/api/login?next=1");
  assert.match(cmd, /^curl -ik -X 'POST' /);
  assert.ok(cmd.includes("-H 'Content-Type: application/json'"));
  assert.ok(cmd.includes("-H 'X-Note: it'\\''s ok'"));
  assert.ok(!cmd.includes("Content-Length"));
  assert.ok(!cmd.includes("Host:"));
  assert.ok(cmd.includes("--compressed"));
  assert.ok(cmd.includes('--data-raw \'{"user":"admin","pass":"a\'\\\'\'b"}\''));
  assert.ok(cmd.endsWith("'https://example.com/api/login?next=1'"));
});

test("formatHttpPacketJsonBody 美化合法 JSON 并对非 JSON 原样返回", () => {
  const raw = 'HTTP/1.1 200 OK\r\nContent-Type: application/json\r\n\r\n{"a":1,"b":[2,3]}';
  const res = formatHttpPacketJsonBody(raw);
  assert.equal(res.changed, true);
  assert.ok(res.formatted.includes('\n  "a": 1,'));

  const html = "HTTP/1.1 200 OK\r\nContent-Type: text/html\r\n\r\n<html>hi</html>";
  assert.equal(formatHttpPacketJsonBody(html).changed, false);
});
