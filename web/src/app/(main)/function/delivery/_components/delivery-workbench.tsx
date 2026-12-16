"use client";

import * as React from "react";

import dynamic from "next/dynamic";

import { FolderKanban as FolderKanbanIcon } from "lucide-react";

import { PanelSkeleton, useWorkbenchTab, WorkbenchShell, WorkbenchSkeleton } from "@/components/workbench";

const CampaignsPanel = dynamic(() => import("./campaigns-panel").then((m) => m.CampaignsPanel), {
  ssr: false,
  loading: () => <PanelSkeleton />,
});
const DeliverablesPanel = dynamic(() => import("./deliverables-panel").then((m) => m.DeliverablesPanel), {
  ssr: false,
  loading: () => <PanelSkeleton />,
});
const CoveragePanel = dynamic(() => import("./coverage-panel").then((m) => m.CoveragePanel), {
  ssr: false,
  loading: () => <PanelSkeleton />,
});

export const DELIVERY_SECTIONS = [
  { id: "campaigns", label: "战役" },
  { id: "deliverables", label: "交付物" },
  { id: "coverage", label: "覆盖与检测" },
] as const;

export type DeliverySectionId = (typeof DELIVERY_SECTIONS)[number]["id"];

function DeliveryWorkbenchInner({ initialSection }: { initialSection?: DeliverySectionId }) {
  const [active, setActive] = useWorkbenchTab({
    sections: DELIVERY_SECTIONS,
    initialSection,
    defaultSection: "campaigns",
  });

  return (
    <WorkbenchShell
      sections={DELIVERY_SECTIONS}
      active={active}
      onChange={setActive}
      ariaLabel="项目与交付分区"
      icon={<FolderKanbanIcon />}
      title="项目与交付"
      description="战役、交付物与 ATT&CK 覆盖 / 检测的统一入口。"
    >
      {active === "campaigns" && <CampaignsPanel />}
      {active === "deliverables" && <DeliverablesPanel />}
      {active === "coverage" && <CoveragePanel />}
    </WorkbenchShell>
  );
}

export function DeliveryWorkbench(props: { initialSection?: DeliverySectionId }) {
  return (
    <React.Suspense fallback={<WorkbenchSkeleton />}>
      <DeliveryWorkbenchInner {...props} />
    </React.Suspense>
  );
}
