import {
  canConfirmSrcGeneration,
  hasActiveSrcGeneration,
  pickInitialSrcFindingId,
  shouldAutoPromptSrcGenerate,
  srcReportStatusMeta,
} from "./src-report-helpers.ts";
import assert from "node:assert/strict";
import test from "node:test";

test("srcReportStatusMeta maps all lifecycle states", () => {
  assert.deepEqual(srcReportStatusMeta(null), { label: "未生成", tone: "idle" });
  assert.deepEqual(srcReportStatusMeta({ status: "pending" }), { label: "生成中", tone: "running" });
  assert.deepEqual(srcReportStatusMeta({ status: "running" }), { label: "生成中", tone: "running" });
  assert.deepEqual(srcReportStatusMeta({ status: "completed" }), { label: "已生成", tone: "success" });
  assert.deepEqual(srcReportStatusMeta({ status: "failed" }), { label: "生成失败", tone: "danger" });
  assert.deepEqual(srcReportStatusMeta({ status: "stopped" }), { label: "已中断", tone: "muted" });
});

test("shouldAutoPromptSrcGenerate triggers once per ungenerated finding", () => {
  const ungenerated = { finding_id: 11, latest_report: null };
  const generated = { finding_id: 12, latest_report: { id: 1, status: "completed" } };
  const running = { finding_id: 13, latest_report: { id: 2, status: "running" } };

  const prompted = new Set();
  assert.equal(shouldAutoPromptSrcGenerate(ungenerated, prompted), true);
  prompted.add(11);
  assert.equal(shouldAutoPromptSrcGenerate(ungenerated, prompted), false);
  assert.equal(shouldAutoPromptSrcGenerate(generated, new Set()), false);
  assert.equal(shouldAutoPromptSrcGenerate(running, new Set()), false);
});

test("canConfirmSrcGeneration blocks generation when Burp/Yakit MCP is missing or unreachable", () => {
  assert.equal(canConfirmSrcGeneration(null, true, false), false);
  assert.equal(canConfirmSrcGeneration({ ready: false, missing_mcp: true, message: "missing" }, false, false), false);
  assert.equal(
    canConfirmSrcGeneration({ ready: false, missing_mcp: false, message: "unreachable" }, false, false),
    false,
  );
  assert.equal(canConfirmSrcGeneration({ ready: true, missing_mcp: false, message: "ok" }, false, false), true);
  assert.equal(canConfirmSrcGeneration({ ready: true, missing_mcp: false, message: "ok" }, false, true), false);
});

test("pickInitialSrcFindingId and hasActiveSrcGeneration handle list selections", () => {
  const findings = [
    { finding_id: 1, latest_report: null },
    { finding_id: 2, latest_report: { id: 9, status: "completed" } },
  ];
  assert.equal(pickInitialSrcFindingId(findings), 2);
  assert.equal(pickInitialSrcFindingId([{ finding_id: 5, latest_report: null }]), 5);
  assert.equal(hasActiveSrcGeneration(findings), false);
  assert.equal(hasActiveSrcGeneration([{ finding_id: 3, latest_report: { id: 10, status: "pending" } }]), true);
});
