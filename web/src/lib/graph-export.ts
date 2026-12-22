// 探索图状态分类与导出工具（Mermaid / 独立矢量 SVG）。
// 纯函数实现，无浏览器 DOM 依赖，便于单元测试与离线导出。

export interface ExportableNode {
  id: string;
  type: string;
  state?: string;
  data?: unknown;
}

export interface ExportableEdge {
  src: string;
  dst: string;
  rel: string;
}

export type NodeGovernanceFilter = "all" | "pinned" | "vetoed" | "invalidated" | "verified";

function parseNodeDataObj(data: unknown): Record<string, unknown> {
  if (!data) return {};
  if (typeof data === "object" && !Array.isArray(data)) return data as Record<string, unknown>;
  if (typeof data === "string") {
    try {
      const parsed = JSON.parse(data) as unknown;
      if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) {
        return parsed as Record<string, unknown>;
      }
    } catch {
      return {};
    }
  }
  return {};
}

export function matchesGovernanceFilter(node: ExportableNode, filter: NodeGovernanceFilter): boolean {
  if (filter === "all") return true;
  const obj = parseNodeDataObj(node.data);
  const st = (node.state ?? "").toLowerCase();
  if (filter === "pinned") {
    return obj.pinned === true;
  }
  if (filter === "vetoed") {
    return obj.vetoed === true || st === "vetoed" || st === "refuted";
  }
  if (filter === "invalidated") {
    return (
      st === "invalidated" ||
      st === "stale" ||
      st === "superseded" ||
      Boolean(obj.invalidated_by) ||
      Boolean(obj.invalidated_at)
    );
  }
  if (filter === "verified") {
    return (
      st === "verified" ||
      st === "confirmed" ||
      st === "achieved" ||
      st === "done" ||
      obj.verified === true ||
      obj.validation_status === "verified"
    );
  }
  return true;
}

function mermaidSafeId(id: string): string {
  return `n_${id.replace(/[^a-zA-Z0-9_]/g, "_")}`;
}

function mermaidSafeLabel(text: string): string {
  return text.replaceAll('"', "'").replaceAll("\r", " ").replaceAll("\n", " ").replace(/\s+/g, " ").trim().slice(0, 72);
}

/**
 * 导出探索图为 Mermaid `flowchart LR` 源码，可直接粘贴到报告或 Markdown 编辑器。
 */
export function exportGraphToMermaid(
  nodes: ExportableNode[],
  edges: ExportableEdge[],
  opts: {
    getKindLabel: (n: ExportableNode) => string;
    getSummary: (n: ExportableNode) => string;
    getRelLabel?: (rel: string) => string;
  },
): string {
  const lines: string[] = ["flowchart LR"];
  const nodeIds = new Set(nodes.map((n) => n.id));
  for (const n of nodes) {
    const kind = opts.getKindLabel(n);
    const summary = mermaidSafeLabel(opts.getSummary(n) || n.id);
    const stateTag = n.state ? ` (${n.state})` : "";
    const label = mermaidSafeLabel(`#${n.id} [${kind}]${stateTag} ${summary}`);
    lines.push(`  ${mermaidSafeId(n.id)}["${label}"]`);
  }
  for (const e of edges) {
    if (!nodeIds.has(e.src) || !nodeIds.has(e.dst)) continue;
    const rel = mermaidSafeLabel(opts.getRelLabel?.(e.rel) ?? e.rel);
    lines.push(`  ${mermaidSafeId(e.src)} -->|${rel}| ${mermaidSafeId(e.dst)}`);
  }
  return `${lines.join("\n")}\n`;
}

function xmlEscape(s: string): string {
  return s
    .replaceAll("&", "&amp;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;")
    .replaceAll("'", "&#39;");
}

/**
 * 导出探索图为独立矢量 SVG（不依赖外部截图库，离线可用，缩放不失真）。
 */
export function exportGraphToSvg(
  nodes: ExportableNode[],
  edges: ExportableEdge[],
  positions: Map<string, { x: number; y: number }>,
  opts: {
    getKindLabel: (n: ExportableNode) => string;
    getSummary: (n: ExportableNode) => string;
    getColor: (n: ExportableNode) => string;
    getRelColor?: (rel: string) => string;
    getRelLabel?: (rel: string) => string;
  },
): string {
  const cardW = 240;
  const cardH = 68;
  const pad = 40;

  if (nodes.length === 0) {
    return `<svg xmlns="http://www.w3.org/2000/svg" width="320" height="100" viewBox="0 0 320 100"><rect width="100%" height="100%" fill="#f8fafc"/><text x="160" y="54" text-anchor="middle" font-family="sans-serif" font-size="13" fill="#64748b">Empty Exploration Graph</text></svg>`;
  }

  let minX = Number.POSITIVE_INFINITY;
  let minY = Number.POSITIVE_INFINITY;
  let maxX = Number.NEGATIVE_INFINITY;
  let maxY = Number.NEGATIVE_INFINITY;

  const coords = new Map<string, { x: number; y: number }>();
  nodes.forEach((n, i) => {
    const p = positions.get(n.id) ?? { x: (i % 5) * (cardW + 40), y: Math.floor(i / 5) * (cardH + 36) };
    coords.set(n.id, p);
    if (p.x < minX) minX = p.x;
    if (p.y < minY) minY = p.y;
    if (p.x + cardW > maxX) maxX = p.x + cardW;
    if (p.y + cardH > maxY) maxY = p.y + cardH;
  });

  const width = Math.max(400, Math.round(maxX - minX + pad * 2));
  const height = Math.max(240, Math.round(maxY - minY + pad * 2));
  const ox = -minX + pad;
  const oy = -minY + pad;

  const parts: string[] = [
    `<svg xmlns="http://www.w3.org/2000/svg" width="${width}" height="${height}" viewBox="0 0 ${width} ${height}">`,
    `<defs><marker id="arrow" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="6" markerHeight="6" orient="auto-start-reverse"><path d="M 0 1 L 10 5 L 0 9 z" fill="#64748b"/></marker></defs>`,
    `<rect width="100%" height="100%" fill="#f8fafc"/>`,
  ];

  // Edges first (underneath nodes)
  for (const e of edges) {
    const s = coords.get(e.src);
    const d = coords.get(e.dst);
    if (!s || !d) continue;
    const x1 = s.x + ox + cardW;
    const y1 = s.y + oy + cardH / 2;
    const x2 = d.x + ox;
    const y2 = d.y + oy + cardH / 2;
    const mx = (x1 + x2) / 2;
    const color = opts.getRelColor?.(e.rel) ?? "#94a3b8";
    parts.push(
      `<path d="M ${x1} ${y1} C ${mx} ${y1}, ${mx} ${y2}, ${x2} ${y2}" fill="none" stroke="${xmlEscape(color)}" stroke-width="1.6" stroke-opacity="0.75" marker-end="url(#arrow)"/>`,
    );
    const label = opts.getRelLabel?.(e.rel) ?? e.rel;
    if (label) {
      parts.push(
        `<text x="${mx}" y="${(y1 + y2) / 2 - 4}" text-anchor="middle" font-family="ui-sans-serif, system-ui, sans-serif" font-size="10" fill="#475569">${xmlEscape(label.slice(0, 24))}</text>`,
      );
    }
  }

  // Nodes
  for (const n of nodes) {
    const p = coords.get(n.id);
    if (!p) continue;
    const x = p.x + ox;
    const y = p.y + oy;
    const accent = opts.getColor(n);
    const kind = opts.getKindLabel(n);
    const summary = (opts.getSummary(n) || n.id).replace(/\s+/g, " ").trim().slice(0, 34);
    parts.push(`<g transform="translate(${x}, ${y})">`);
    parts.push(`<rect width="${cardW}" height="${cardH}" rx="8" fill="#ffffff" stroke="#cbd5e1" stroke-width="1.2"/>`);
    parts.push(`<rect width="5" height="${cardH}" rx="2" fill="${xmlEscape(accent)}"/>`);
    parts.push(
      `<text x="14" y="22" font-family="ui-sans-serif, system-ui, sans-serif" font-size="11" font-weight="600" fill="${xmlEscape(accent)}">${xmlEscape(`#${n.id} · ${kind}${n.state ? ` (${n.state})` : ""}`)}</text>`,
    );
    parts.push(
      `<text x="14" y="45" font-family="ui-sans-serif, system-ui, sans-serif" font-size="12" fill="#0f172a">${xmlEscape(summary)}</text>`,
    );
    parts.push("</g>");
  }

  parts.push("</svg>");
  return parts.join("\n");
}
