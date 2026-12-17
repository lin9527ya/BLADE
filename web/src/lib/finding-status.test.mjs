import { findingCandidateStatus, findingConfirmedForDisplay, findingPendingForChain } from "./finding-status.ts";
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

test("exploration chain only shows pending findings; others stay in broadcast", () => {
  assert.equal(findingPendingForChain("pending"), true);
  for (const status of [
    "in_progress",
    "confirmed",
    "resolved",
    "fixed",
    "risk_accepted",
    "ruled_out",
    "open_proof_gap",
    "false_positive",
    "duplicate",
    "retracted",
    "ignored",
    undefined,
  ]) {
    assert.equal(findingPendingForChain(status), false, String(status));
  }
});
