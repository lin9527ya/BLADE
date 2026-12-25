"use client";

import * as React from "react";

import dynamic from "next/dynamic";
import { useSearchParams } from "next/navigation";

import { ServerCog as ServerCogIcon } from "lucide-react";

import { PanelSkeleton, useWorkbenchTab, WorkbenchShell, WorkbenchSkeleton } from "@/components/workbench";

const DiagnosticsPanel = dynamic(() => import("./diagnostics-panel").then((m) => m.DiagnosticsPanel), {
  ssr: false,
  loading: () => <PanelSkeleton />,
});
const LogsPanel = dynamic(() => import("./logs-panel").then((m) => m.LogsPanel), {
  ssr: false,
  loading: () => <PanelSkeleton />,
});
const StoragePanel = dynamic(() => import("./storage-panel").then((m) => m.StoragePanel), {
  ssr: false,
  loading: () => <PanelSkeleton />,
});
const LLMRecordsPanel = dynamic(() => import("./llm-records-panel").then((m) => m.LLMRecordsPanel), {
  ssr: false,
  loading: () => <PanelSkeleton />,
});

export const OPS_SECTIONS = [
  { id: "diagnostics", label: "运行体检" },
  { id: "logs", label: "实时日志" },
  { id: "storage", label: "存储管理" },
  { id: "llm-records", label: "LLM 录制" },
] as const;

export type OpsSectionId = (typeof OPS_SECTIONS)[number]["id"];

function OpsWorkbenchInner({ initialSection }: { initialSection?: OpsSectionId }) {
  const searchParams = useSearchParams();
  const taskParam = searchParams.get("task") ?? "";
  const [active, setActive] = useWorkbenchTab({
    sections: OPS_SECTIONS,
    initialSection,
    defaultSection: "diagnostics",
  });

  return (
    <WorkbenchShell
      sections={OPS_SECTIONS}
      active={active}
      onChange={setActive}
      ariaLabel="运维与观测分区"
      icon={<ServerCogIcon />}
      title="运维与观测"
      description="运行体检、实时日志、存储管理与 LLM 录制的统一入口。"
    >
      {active === "diagnostics" && <DiagnosticsPanel />}
      {active === "logs" && <LogsPanel />}
      {active === "storage" && <StoragePanel />}
      {active === "llm-records" && <LLMRecordsPanel initialTaskId={taskParam} />}
    </WorkbenchShell>
  );
}

export function OpsWorkbench(props: { initialSection?: OpsSectionId }) {
  return (
    <React.Suspense fallback={<WorkbenchSkeleton />}>
      <OpsWorkbenchInner {...props} />
    </React.Suspense>
  );
}
