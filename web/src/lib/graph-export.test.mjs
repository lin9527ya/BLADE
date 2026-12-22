import { exportGraphToMermaid, exportGraphToSvg, matchesGovernanceFilter } from "./graph-export.ts";
import assert from "node:assert/strict";
import test from "node:test";

test("matchesGovernanceFilter 正确识别 Pin / Veto / Invalidated / Verified 节点", () => {
  const pinnedNode = { id: "1", type: "fact", state: "open", data: JSON.stringify({ pinned: true }) };
  const vetoedNode = { id: "2", type: "fact", state: "vetoed", data: { vetoed: true } };
  const staleNode = { id: "3", type: "intent", state: "invalidated", data: { invalidated_by: "fact#2" } };
  const verifiedNode = { id: "4", type: "finding", state: "verified", data: { verified: true } };

  assert.equal(matchesGovernanceFilter(pinnedNode, "pinned"), true);
  assert.equal(matchesGovernanceFilter(pinnedNode, "vetoed"), false);
  assert.equal(matchesGovernanceFilter(vetoedNode, "vetoed"), true);
  assert.equal(matchesGovernanceFilter(staleNode, "invalidated"), true);
  assert.equal(matchesGovernanceFilter(verifiedNode, "verified"), true);
  assert.equal(matchesGovernanceFilter(verifiedNode, "all"), true);
});

test("exportGraphToMermaid 与 exportGraphToSvg 生成合法输出", () => {
  const nodes = [
    { id: "10", type: "intent", state: "done", data: {} },
    { id: "11", type: "finding", state: "verified", data: {} },
  ];
  const edges = [{ src: "10", dst: "11", rel: "proves" }];
  const mmd = exportGraphToMermaid(nodes, edges, {
    getKindLabel: (n) => n.type,
    getSummary: (n) => (n.id === "11" ? 'SQLi "users"' : "Scan login"),
  });
  assert.ok(mmd.startsWith("flowchart LR\n"));
  assert.ok(mmd.includes("n_11[\"#11 [finding] (verified) SQLi 'users'\"]"));
  assert.ok(mmd.includes("n_10 -->|proves| n_11"));

  const pos = new Map([
    ["10", { x: 0, y: 0 }],
    ["11", { x: 300, y: 40 }],
  ]);
  const svg = exportGraphToSvg(nodes, edges, pos, {
    getKindLabel: (n) => n.type,
    getSummary: (n) => (n.id === "11" ? "SQLi <admin>" : "Scan login"),
    getColor: () => "#ef4444",
  });
  assert.ok(svg.startsWith("<svg "));
  assert.ok(svg.includes("SQLi &lt;admin&gt;"));
  assert.ok(svg.includes("</svg>"));
});
