// findings.status 中代表「漏洞已确认存在」的集合。report_finding 默认写 pending，
// 候选闭合写 ruled_out/open_proof_gap；这些都不是可展示的漏洞。
const CONFIRMED_FINDING_STATUSES = new Set(["confirmed", "resolved", "fixed", "risk_accepted"]);

export function findingConfirmedForDisplay(status: string | undefined): boolean {
  return !!status && CONFIRMED_FINDING_STATUSES.has(status);
}

// 探索链路的显示口径：只展示待处理（pending）漏洞——这是 worker 刚上报、尚待人工
// triage 的研究产出。已确认/已解决/风险接受等已处置状态以及候选/已排除项统一在
// 播报板查看，避免链路图被已定论节点占满。
export function findingPendingForChain(status: string | undefined): boolean {
  return status === "pending";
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
