"use client";

import * as React from "react";

import dynamic from "next/dynamic";
import { useSearchParams } from "next/navigation";

import { ClipboardCheck as ClipboardCheckIcon } from "lucide-react";

import { PageShell, SectionNav } from "@/components/page-sections";

const BroadcastPanel = dynamic(() => import("./broadcast-panel").then((m) => m.BroadcastPanel), { ssr: false });
const CommandsPanel = dynamic(
  () => import("@/app/(main)/function/commands/_components/commands-workbench").then((m) => m.CommandsWorkbench),
  { ssr: false },
);
const WorkspacePanel = dynamic(() => import("./workspace-panel").then((m) => m.WorkspacePanel), { ssr: false });

export const AUDIT_SECTIONS = [
  { id: "broadcast", label: "全局播报" },
  { id: "commands", label: "工具执行" },
  { id: "workspace", label: "工作空间" },
] as const;

export type AuditSectionId = (typeof AUDIT_SECTIONS)[number]["id"];

function isAuditSection(v: string | null | undefined): v is AuditSectionId {
  return Boolean(v && AUDIT_SECTIONS.some((s) => s.id === v));
}

function AuditWorkbenchInner({ initialSection }: { initialSection?: AuditSectionId }) {
  const searchParams = useSearchParams();
  const tabParam = searchParams.get("tab");
  const [active, setActive] = React.useState<AuditSectionId>(
    initialSection ?? (isAuditSection(tabParam) ? tabParam : "broadcast"),
  );
  const prevTabParam = React.useRef<string | null>(tabParam);

  React.useEffect(() => {
    if (initialSection) return;
    if (isAuditSection(tabParam)) {
      setActive(tabParam);
    } else if (prevTabParam.current && !tabParam) {
      setActive("broadcast");
    }
    prevTabParam.current = tabParam;
  }, [initialSection, tabParam]);

  const handleSectionChange = React.useCallback(
    (id: string) => {
      const next = id as AuditSectionId;
      setActive(next);
      if (!initialSection && typeof window !== "undefined") {
        const url = new URL(window.location.href);
        if (next === "broadcast") url.searchParams.delete("tab");
        else url.searchParams.set("tab", next);
        window.history.replaceState(null, "", `${url.pathname}${url.search}${url.hash}`);
      }
    },
    [initialSection],
  );

  return (
    <PageShell
      nav={
        <SectionNav sections={AUDIT_SECTIONS} active={active} onChange={handleSectionChange} ariaLabel="全局审计分区" />
      }
    >
      <div>
        <h1 className="flex items-center gap-2 font-semibold text-xl tracking-tight">
          <ClipboardCheckIcon className="size-5 text-muted-foreground" /> 全局审计
        </h1>
        <p className="text-muted-foreground text-sm">全局播报、工具执行与工作空间的统一入口。</p>
      </div>

      {active === "broadcast" && <BroadcastPanel />}
      {active === "commands" && <CommandsPanel />}
      {active === "workspace" && <WorkspacePanel />}
    </PageShell>
  );
}

export function AuditWorkbench(props: { initialSection?: AuditSectionId }) {
  return (
    <React.Suspense fallback={null}>
      <AuditWorkbenchInner {...props} />
    </React.Suspense>
  );
}
