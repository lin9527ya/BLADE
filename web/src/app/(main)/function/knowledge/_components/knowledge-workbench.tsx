"use client";

import * as React from "react";

import dynamic from "next/dynamic";
import { useSearchParams } from "next/navigation";

import { BookOpen as BookOpenIcon } from "lucide-react";

import { PageShell, SectionNav } from "@/components/page-sections";

const PlaybooksPanel = dynamic(() => import("./playbooks-panel").then((m) => m.PlaybooksPanel), { ssr: false });
const CVEPanel = dynamic(() => import("./cve-panel").then((m) => m.CVEPanel), { ssr: false });

export const KNOWLEDGE_SECTIONS = [
  { id: "playbooks", label: "打法库" },
  { id: "cve", label: "CVE 库" },
] as const;

export type KnowledgeSectionId = (typeof KNOWLEDGE_SECTIONS)[number]["id"];

function isKnowledgeSection(v: string | null | undefined): v is KnowledgeSectionId {
  return Boolean(v && KNOWLEDGE_SECTIONS.some((s) => s.id === v));
}

function KnowledgeWorkbenchInner({ initialSection }: { initialSection?: KnowledgeSectionId }) {
  const searchParams = useSearchParams();
  const tabParam = searchParams.get("tab");
  const [active, setActive] = React.useState<KnowledgeSectionId>(
    initialSection ?? (isKnowledgeSection(tabParam) ? tabParam : "playbooks"),
  );
  const prevTabParam = React.useRef<string | null>(tabParam);

  React.useEffect(() => {
    if (initialSection) return;
    if (isKnowledgeSection(tabParam)) {
      setActive(tabParam);
    } else if (prevTabParam.current && !tabParam) {
      setActive("playbooks");
    }
    prevTabParam.current = tabParam;
  }, [initialSection, tabParam]);

  const handleSectionChange = React.useCallback(
    (id: string) => {
      const next = id as KnowledgeSectionId;
      setActive(next);
      if (!initialSection && typeof window !== "undefined") {
        const url = new URL(window.location.href);
        if (next === "playbooks") url.searchParams.delete("tab");
        else url.searchParams.set("tab", next);
        window.history.replaceState(null, "", `${url.pathname}${url.search}${url.hash}`);
      }
    },
    [initialSection],
  );

  return (
    <PageShell
      nav={
        <SectionNav
          sections={KNOWLEDGE_SECTIONS}
          active={active}
          onChange={handleSectionChange}
          ariaLabel="知识库分区"
        />
      }
    >
      <div>
        <h1 className="flex items-center gap-2 font-semibold text-xl tracking-tight">
          <BookOpenIcon className="size-5 text-muted-foreground" /> 知识库
        </h1>
        <p className="text-muted-foreground text-sm">打法库与 CVE 库的统一浏览和编辑入口。</p>
      </div>

      {active === "playbooks" && <PlaybooksPanel />}
      {active === "cve" && <CVEPanel />}
    </PageShell>
  );
}

export function KnowledgeWorkbench(props: { initialSection?: KnowledgeSectionId }) {
  return (
    <React.Suspense fallback={null}>
      <KnowledgeWorkbenchInner {...props} />
    </React.Suspense>
  );
}
