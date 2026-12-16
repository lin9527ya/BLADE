"use client";

import * as React from "react";

import dynamic from "next/dynamic";

import { BookOpen as BookOpenIcon } from "lucide-react";

import { PanelSkeleton, useWorkbenchTab, WorkbenchShell, WorkbenchSkeleton } from "@/components/workbench";

const PlaybooksPanel = dynamic(() => import("./playbooks-panel").then((m) => m.PlaybooksPanel), {
  ssr: false,
  loading: () => <PanelSkeleton />,
});
const CVEPanel = dynamic(() => import("./cve-panel").then((m) => m.CVEPanel), {
  ssr: false,
  loading: () => <PanelSkeleton />,
});

export const KNOWLEDGE_SECTIONS = [
  { id: "playbooks", label: "打法库" },
  { id: "cve", label: "CVE 库" },
] as const;

export type KnowledgeSectionId = (typeof KNOWLEDGE_SECTIONS)[number]["id"];

function KnowledgeWorkbenchInner({ initialSection }: { initialSection?: KnowledgeSectionId }) {
  const [active, setActive] = useWorkbenchTab({
    sections: KNOWLEDGE_SECTIONS,
    initialSection,
    defaultSection: "playbooks",
  });

  return (
    <WorkbenchShell
      sections={KNOWLEDGE_SECTIONS}
      active={active}
      onChange={setActive}
      ariaLabel="知识库分区"
      icon={<BookOpenIcon />}
      title="知识库"
      description="打法库与 CVE 库的统一浏览和编辑入口。"
    >
      {active === "playbooks" && <PlaybooksPanel />}
      {active === "cve" && <CVEPanel />}
    </WorkbenchShell>
  );
}

export function KnowledgeWorkbench(props: { initialSection?: KnowledgeSectionId }) {
  return (
    <React.Suspense fallback={<WorkbenchSkeleton />}>
      <KnowledgeWorkbenchInner {...props} />
    </React.Suspense>
  );
}
