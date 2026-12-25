"use client";

import * as React from "react";

import dynamic from "next/dynamic";
import { useSearchParams } from "next/navigation";

import { ClipboardCheck as ClipboardCheckIcon } from "lucide-react";

import { PanelSkeleton, useWorkbenchTab, WorkbenchShell, WorkbenchSkeleton } from "@/components/workbench";

const BroadcastPanel = dynamic(() => import("./broadcast-panel").then((m) => m.BroadcastPanel), {
  ssr: false,
  loading: () => <PanelSkeleton />,
});
const CommandsPanel = dynamic(
  () => import("@/app/(main)/function/commands/_components/commands-workbench").then((m) => m.CommandsWorkbench),
  { ssr: false, loading: () => <PanelSkeleton /> },
);
const WorkspacePanel = dynamic(() => import("./workspace-panel").then((m) => m.WorkspacePanel), {
  ssr: false,
  loading: () => <PanelSkeleton />,
});

export const AUDIT_SECTIONS = [
  { id: "broadcast", label: "全局播报" },
  { id: "commands", label: "工具执行" },
  { id: "workspace", label: "工作空间" },
] as const;

export type AuditSectionId = (typeof AUDIT_SECTIONS)[number]["id"];

function AuditWorkbenchInner({ initialSection }: { initialSection?: AuditSectionId }) {
  const searchParams = useSearchParams();
  const pathParam = searchParams.get("path") ?? "";
  const [active, setActive] = useWorkbenchTab({
    sections: AUDIT_SECTIONS,
    initialSection,
    defaultSection: "broadcast",
  });

  return (
    <WorkbenchShell
      sections={AUDIT_SECTIONS}
      active={active}
      onChange={setActive}
      ariaLabel="全局审计分区"
      icon={<ClipboardCheckIcon />}
      title="全局审计"
      description="全局播报、工具执行与工作空间的统一入口。"
    >
      {active === "broadcast" && <BroadcastPanel />}
      {active === "commands" && <CommandsPanel embedded />}
      {active === "workspace" && <WorkspacePanel initialPath={pathParam} />}
    </WorkbenchShell>
  );
}

export function AuditWorkbench(props: { initialSection?: AuditSectionId }) {
  return (
    <React.Suspense fallback={<WorkbenchSkeleton />}>
      <AuditWorkbenchInner {...props} />
    </React.Suspense>
  );
}
