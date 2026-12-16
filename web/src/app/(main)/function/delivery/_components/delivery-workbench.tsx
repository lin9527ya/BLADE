"use client";

import * as React from "react";

import dynamic from "next/dynamic";
import { useSearchParams } from "next/navigation";

import { FolderKanban as FolderKanbanIcon } from "lucide-react";

import { PageShell, SectionNav } from "@/components/page-sections";

const CampaignsPanel = dynamic(() => import("./campaigns-panel").then((m) => m.CampaignsPanel), { ssr: false });
const DeliverablesPanel = dynamic(() => import("./deliverables-panel").then((m) => m.DeliverablesPanel), {
  ssr: false,
});
const CoveragePanel = dynamic(() => import("./coverage-panel").then((m) => m.CoveragePanel), { ssr: false });

export const DELIVERY_SECTIONS = [
  { id: "campaigns", label: "战役" },
  { id: "deliverables", label: "交付物" },
  { id: "coverage", label: "覆盖与检测" },
] as const;

export type DeliverySectionId = (typeof DELIVERY_SECTIONS)[number]["id"];

function isDeliverySection(v: string | null | undefined): v is DeliverySectionId {
  return Boolean(v && DELIVERY_SECTIONS.some((s) => s.id === v));
}

function DeliveryWorkbenchInner({ initialSection }: { initialSection?: DeliverySectionId }) {
  const searchParams = useSearchParams();
  const tabParam = searchParams.get("tab");
  const [active, setActive] = React.useState<DeliverySectionId>(
    initialSection ?? (isDeliverySection(tabParam) ? tabParam : "campaigns"),
  );
  const prevTabParam = React.useRef<string | null>(tabParam);

  React.useEffect(() => {
    if (initialSection) return;
    if (isDeliverySection(tabParam)) {
      setActive(tabParam);
    } else if (prevTabParam.current && !tabParam) {
      setActive("campaigns");
    }
    prevTabParam.current = tabParam;
  }, [initialSection, tabParam]);

  const handleSectionChange = React.useCallback(
    (id: string) => {
      const next = id as DeliverySectionId;
      setActive(next);
      if (!initialSection && typeof window !== "undefined") {
        const url = new URL(window.location.href);
        if (next === "campaigns") url.searchParams.delete("tab");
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
          sections={DELIVERY_SECTIONS}
          active={active}
          onChange={handleSectionChange}
          ariaLabel="项目与交付分区"
        />
      }
    >
      <div>
        <h1 className="flex items-center gap-2 font-semibold text-xl tracking-tight">
          <FolderKanbanIcon className="size-5 text-muted-foreground" /> 项目与交付
        </h1>
        <p className="text-muted-foreground text-sm">战役、交付物与 ATT&CK 覆盖 / 检测的统一入口。</p>
      </div>

      {active === "campaigns" && <CampaignsPanel />}
      {active === "deliverables" && <DeliverablesPanel />}
      {active === "coverage" && <CoveragePanel />}
    </PageShell>
  );
}

export function DeliveryWorkbench(props: { initialSection?: DeliverySectionId }) {
  return (
    <React.Suspense fallback={null}>
      <DeliveryWorkbenchInner {...props} />
    </React.Suspense>
  );
}
