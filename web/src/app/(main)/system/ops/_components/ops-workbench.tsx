"use client";

import * as React from "react";

import dynamic from "next/dynamic";
import { useSearchParams } from "next/navigation";

import { ServerCog as ServerCogIcon } from "lucide-react";

import { PageShell, SectionNav } from "@/components/page-sections";

const DiagnosticsPanel = dynamic(() => import("./diagnostics-panel").then((m) => m.DiagnosticsPanel), { ssr: false });
const LogsPanel = dynamic(() => import("./logs-panel").then((m) => m.LogsPanel), { ssr: false });
const StoragePanel = dynamic(() => import("./storage-panel").then((m) => m.StoragePanel), { ssr: false });
const LLMRecordsPanel = dynamic(() => import("./llm-records-panel").then((m) => m.LLMRecordsPanel), { ssr: false });

export const OPS_SECTIONS = [
  { id: "diagnostics", label: "运行体检" },
  { id: "logs", label: "实时日志" },
  { id: "storage", label: "存储管理" },
  { id: "llm-records", label: "LLM 录制" },
] as const;

export type OpsSectionId = (typeof OPS_SECTIONS)[number]["id"];

function isOpsSection(v: string | null | undefined): v is OpsSectionId {
  return Boolean(v && OPS_SECTIONS.some((s) => s.id === v));
}

function OpsWorkbenchInner({ initialSection }: { initialSection?: OpsSectionId }) {
  const searchParams = useSearchParams();
  const tabParam = searchParams.get("tab");
  const [active, setActive] = React.useState<OpsSectionId>(
    initialSection ?? (isOpsSection(tabParam) ? tabParam : "diagnostics"),
  );
  const prevTabParam = React.useRef<string | null>(tabParam);

  React.useEffect(() => {
    if (initialSection) return;
    if (isOpsSection(tabParam)) {
      setActive(tabParam);
    } else if (prevTabParam.current && !tabParam) {
      setActive("diagnostics");
    }
    prevTabParam.current = tabParam;
  }, [initialSection, tabParam]);

  const handleSectionChange = React.useCallback(
    (id: string) => {
      const next = id as OpsSectionId;
      setActive(next);
      if (!initialSection && typeof window !== "undefined") {
        const url = new URL(window.location.href);
        if (next === "diagnostics") url.searchParams.delete("tab");
        else url.searchParams.set("tab", next);
        window.history.replaceState(null, "", `${url.pathname}${url.search}${url.hash}`);
      }
    },
    [initialSection],
  );

  return (
    <PageShell
      nav={
        <SectionNav sections={OPS_SECTIONS} active={active} onChange={handleSectionChange} ariaLabel="运维与观测分区" />
      }
    >
      <div>
        <h1 className="flex items-center gap-2 font-semibold text-xl tracking-tight">
          <ServerCogIcon className="size-5 text-muted-foreground" /> 运维与观测
        </h1>
        <p className="text-muted-foreground text-sm">运行体检、实时日志、存储管理与 LLM 录制的统一入口。</p>
      </div>

      {active === "diagnostics" && <DiagnosticsPanel />}
      {active === "logs" && <LogsPanel />}
      {active === "storage" && <StoragePanel />}
      {active === "llm-records" && <LLMRecordsPanel />}
    </PageShell>
  );
}

export function OpsWorkbench(props: { initialSection?: OpsSectionId }) {
  return (
    <React.Suspense fallback={null}>
      <OpsWorkbenchInner {...props} />
    </React.Suspense>
  );
}
