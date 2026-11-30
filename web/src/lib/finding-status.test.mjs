import assert from "node:assert/strict";
import test from "node:test";
import { findingCandidateStatus, findingConfirmedForDisplay } from "./finding-status.ts";

test("only confirmed/resolved/fixed/risk_accepted appear in the exploration chain", () => {
  for (const status of ["confirmed", "resolved", "fixed", "risk_accepted"]) {
    assert.equal(findingConfirmedForDisplay(status), true, status);
  }
  for (const status of ["pending", "in_progress", "ruled_out", "open_proof_gap", "false_positive", "duplicate", "retracted", "ignored", undefined]) {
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
