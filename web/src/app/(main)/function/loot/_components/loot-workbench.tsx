"use client";

import * as React from "react";

import { useSearchParams } from "next/navigation";

import { TrophyIcon } from "lucide-react";

import { PageHeader, PageShell, SectionNav } from "@/components/page-sections";
import { useWorkbenchTab, WorkbenchSkeleton } from "@/components/workbench";

import { CredentialsSection } from "./credentials-panel";
import { FootholdsSection } from "./footholds-panel";
import { LootAttemptsSection, LootLedgerSection } from "./loot-ledger-panel";

const SECTIONS = [
  { id: "ledger", label: "综合台账" },
  { id: "credentials", label: "凭据工作台" },
  { id: "footholds", label: "据点与隧道" },
  { id: "attempts", label: "账号尝试" },
] as const;

export type LootSectionId = (typeof SECTIONS)[number]["id"];

function LootWorkbenchInner({ initialSection }: { initialSection?: LootSectionId }) {
  const searchParams = useSearchParams();
  const kindParam = searchParams.get("kind") ?? undefined;
  const taskParam = searchParams.get("task") ?? undefined;
  const [active, setActive] = useWorkbenchTab({
    sections: SECTIONS,
    initialSection,
    defaultSection: "ledger",
  });
  const [initialKind, setInitialKind] = React.useState<string | undefined>(kindParam);

  React.useEffect(() => {
    setInitialKind(kindParam);
  }, [kindParam]);

  return (
    <PageShell
      nav={
        <SectionNav
          sections={SECTIONS}
          active={active}
          onChange={(id) => setActive(id as LootSectionId)}
          ariaLabel="战果工作台分区"
        />
      }
    >
      <PageHeader
        icon={<TrophyIcon />}
        title="战果与凭据工作台"
        description="统一检索战果台账与遗留物，并对在手凭据、据点与隧道进行存活核验或失效标记。"
      />

      {active === "ledger" && <LootLedgerSection initialKind={initialKind} initialTask={taskParam} />}
      {active === "credentials" && <CredentialsSection fixedTaskId={taskParam} />}
      {active === "footholds" && <FootholdsSection fixedTaskId={taskParam} />}
      {active === "attempts" && <LootAttemptsSection />}
    </PageShell>
  );
}

export function LootWorkbench({ initialSection }: { initialSection?: LootSectionId }) {
  return (
    <React.Suspense fallback={<WorkbenchSkeleton />}>
      <LootWorkbenchInner initialSection={initialSection} />
    </React.Suspense>
  );
}
