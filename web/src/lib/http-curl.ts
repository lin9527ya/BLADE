// 将捕获到的原始 HTTP 请求报文转换为可直接在终端复现的 cURL 命令，
// 并提供响应体 JSON 安全美化工具（供流量页与证据预览共用）。

const SKIP_HEADERS = new Set([
  "host",
  "content-length",
  "connection",
  "proxy-connection",
  "keep-alive",
  "transfer-encoding",
  "te",
  "upgrade",
]);

function shellQuote(value: string): string {
  return `'${value.replaceAll("'", "'\\''")}'`;
}

export interface ParsedHttpRequest {
  method: string;
  target: string;
  headers: Array<[string, string]>;
  body: string;
  hostHeader: string;
}

export function parseRawHttpRequest(raw: string): ParsedHttpRequest | null {
  const normalized = raw.replaceAll("\r\n", "\n");
  const lines = normalized.split("\n");
  const firstLine = (lines[0] ?? "").trim();
  const match = /^([A-Z]+)\s+(\S+)(?:\s+HTTP\/\S+)?$/.exec(firstLine);
  if (!match) return null;

  const method = match[1];
  const target = match[2];
  const sep = lines.indexOf("");
  const headerLines = sep >= 0 ? lines.slice(1, sep) : lines.slice(1);
  const body = sep >= 0 ? lines.slice(sep + 1).join("\n") : "";

  const headers: Array<[string, string]> = [];
  let hostHeader = "";
  for (const line of headerLines) {
    const idx = line.indexOf(":");
    if (idx <= 0) continue;
    const name = line.slice(0, idx).trim();
    const val = line.slice(idx + 1).trim();
    if (!name) continue;
    if (name.toLowerCase() === "host") hostHeader = val;
    headers.push([name, val]);
  }
  return { method, target, headers, body, hostHeader };
}

/**
 * 把原始 HTTP 请求转成单行/多行可执行 curl 命令。
 * 优先使用 exchangeURL（已含 scheme/host/query），否则用请求行 + Host 头组装。
 */
export function rawHttpToCurl(raw: string, exchangeURL?: string): string {
  const parsed = parseRawHttpRequest(raw);
  if (!parsed) {
    return exchangeURL ? `curl -ik ${shellQuote(exchangeURL)}` : "";
  }

  let fullURL = exchangeURL?.trim() || "";
  if (!fullURL) {
    if (/^https?:\/\//i.test(parsed.target)) {
      fullURL = parsed.target;
    } else if (parsed.hostHeader) {
      const path = parsed.target.startsWith("/") ? parsed.target : `/${parsed.target}`;
      fullURL = `http://${parsed.hostHeader}${path}`;
    } else {
      fullURL = parsed.target;
    }
  }

  const parts: string[] = ["curl", "-ik"];
  if (parsed.method !== "GET") {
    parts.push("-X", shellQuote(parsed.method));
  }

  let wantsCompressed = false;
  for (const [name, val] of parsed.headers) {
    const lower = name.toLowerCase();
    if (SKIP_HEADERS.has(lower)) continue;
    if (lower === "accept-encoding") {
      if (/\b(gzip|deflate|br)\b/i.test(val)) wantsCompressed = true;
      continue;
    }
    parts.push("-H", shellQuote(`${name}: ${val}`));
  }

  if (wantsCompressed) {
    parts.push("--compressed");
  }

  if (parsed.body.length > 0) {
    parts.push("--data-raw", shellQuote(parsed.body));
  }

  parts.push(shellQuote(fullURL));
  return parts.join(" ");
}

/**
 * 尝试对 HTTP 报文体中的 JSON 做 2 空格缩进美化；失败时原样返回。
 */
export function formatHttpPacketJsonBody(raw: string): { formatted: string; changed: boolean } {
  const normalized = raw.replaceAll("\r\n", "\n");
  const sep = normalized.indexOf("\n\n");
  if (sep < 0) return { formatted: raw, changed: false };
  const head = normalized.slice(0, sep);
  const body = normalized.slice(sep + 2);
  const trimmed = body.trim();
  if (!(trimmed.startsWith("{") || trimmed.startsWith("["))) {
    return { formatted: raw, changed: false };
  }
  try {
    const pretty = JSON.stringify(JSON.parse(trimmed), null, 2);
    if (pretty === body) return { formatted: raw, changed: false };
    return { formatted: `${head}\n\n${pretty}`, changed: true };
  } catch {
    return { formatted: raw, changed: false };
  }
}
