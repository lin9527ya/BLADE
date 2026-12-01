import type { FindingSrcReport, SrcEligibleFindingItem, SrcMCPStatus } from "./types";

export type SrcReportStatusBadge = {
  label: string;
  tone: "idle" | "running" | "success" | "danger" | "muted";
};

export function srcReportStatusMeta(report?: FindingSrcReport | null): SrcReportStatusBadge {
  if (!report) {
    return { label: "未生成", tone: "idle" };
  }
  switch (report.status) {
    case "pending":
    case "running":
      return { label: "生成中", tone: "running" };
    case "completed":
      return { label: "已生成", tone: "success" };
    case "failed":
      return { label: "生成失败", tone: "danger" };
    case "stopped":
      return { label: "已中断", tone: "muted" };
    default:
      return { label: report.status || "未知", tone: "muted" };
  }
}

export function pickInitialSrcFindingId(findings: SrcEligibleFindingItem[]): number | null {
  if (!findings || findings.length === 0) return null;
  const activeOrDone = findings.find(
    (f) =>
      f.latest_report &&
      (f.latest_report.status === "completed" ||
        f.latest_report.status === "running" ||
        f.latest_report.status === "pending"),
  );
  return (activeOrDone ?? findings[0]).finding_id;
}

/**
 * Determines whether switching to or viewing an eligible finding in the SRC 报告
 * view should automatically pop up the generation prompt: only when the finding has
 * no report yet (neither completed/failed nor actively generating) and hasn't been
 * auto-prompted during this tab visit.
 */
export function shouldAutoPromptSrcGenerate(
  finding: SrcEligibleFindingItem | undefined,
  promptedIds: ReadonlySet<number>,
): boolean {
  if (!finding) return false;
  if (promptedIds.has(finding.finding_id)) return false;
  return !finding.latest_report;
}

export function canConfirmSrcGeneration(
  mcpStatus: SrcMCPStatus | null,
  loadingMCP: boolean,
  submitting: boolean,
): boolean {
  if (loadingMCP || submitting || !mcpStatus) return false;
  return mcpStatus.ready === true && !mcpStatus.missing_mcp;
}

export function hasActiveSrcGeneration(findings: SrcEligibleFindingItem[]): boolean {
  return findings.some((f) => f.latest_report?.status === "pending" || f.latest_report?.status === "running");
}
