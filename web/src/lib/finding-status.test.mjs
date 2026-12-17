import { findingCandidateStatus, findingConfirmedForDisplay, findingVisibleInChain } from "./finding-status.ts";
import assert from "node:assert/strict";
import test from "node:test";

test("only confirmed/resolved/fixed/risk_accepted appear in the exploration chain", () => {
  for (const status of ["confirmed", "resolved", "fixed", "risk_accepted"]) {
    assert.equal(findingConfirmedForDisplay(status), true, status);
  }
  for (const status of [
    "pending",
    "in_progress",
    "ruled_out",
    "open_proof_gap",
    "false_positive",
    "duplicate",
    "retracted",
    "ignored",
    undefined,
  ]) {
    assert.equal(findingConfirmedForDisplay(status), false, String(status));
  }
});

test("candidate/closed statuses are still recognized for the findings view", () => {
  for (const status of ["ruled_out", "open_proof_gap", "false_positive", "duplicate", "retracted", "ignored"]) {
    assert.equal(findingCandidateStatus(status), true, status);
  }
  for (const status of ["pending", "in_progress", "confirmed", "resolved", "fixed", "risk_accepted", undefined]) {
    assert.equal(findingCandidateStatus(status), false, String(status));
  }
});

test("exploration chain shows pending and confirmed findings by default", () => {
  for (const status of [
    "pending",
    "in_progress",
    "confirmed",
    "resolved",
    "fixed",
    "risk_accepted",
    "ruled_out",
    "open_proof_gap",
    undefined,
  ]) {
    assert.equal(findingVisibleInChain(status, false), true, String(status));
  }
  // 勾选隐藏候选/已排除后，仅排除候选闭合项，pending/confirmed 仍保留。
  for (const status of ["pending", "in_progress", "confirmed", "resolved", "fixed", "risk_accepted", undefined]) {
    assert.equal(findingVisibleInChain(status, true), true, String(status));
  }
  for (const status of ["ruled_out", "open_proof_gap", "false_positive", "duplicate", "retracted", "ignored"]) {
    assert.equal(findingVisibleInChain(status, true), false, status);
  }
});
