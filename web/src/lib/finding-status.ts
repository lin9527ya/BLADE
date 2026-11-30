// findings.status 中代表「漏洞已确认存在」的集合。report_finding 默认写 pending，
// 候选闭合写 ruled_out/open_proof_gap；这些都不是可展示的漏洞。
const CONFIRMED_FINDING_STATUSES = new Set(["confirmed", "resolved", "fixed", "risk_accepted"]);

export function findingConfirmedForDisplay(status: string | undefined): boolean {
  return !!status && CONFIRMED_FINDING_STATUSES.has(status);
}

// findings.status 中属于「候选闭合/已被否定」的状态：这些记录只留在发现页/审计里，
// 不作为当前漏洞进入案例成员或探索链路。
export function findingCandidateStatus(status: string | undefined): boolean {
  return (
    status === "ruled_out" ||
    status === "open_proof_gap" ||
    status === "false_positive" ||
    status === "duplicate" ||
    status === "retracted" ||
    status === "ignored"
  );
}
