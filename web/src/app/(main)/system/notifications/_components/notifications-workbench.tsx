"use client";

import * as React from "react";

import dynamic from "next/dynamic";
import { useSearchParams } from "next/navigation";

import { BellRing as BellRingIcon } from "lucide-react";

import { PageShell, SectionNav } from "@/components/page-sections";

const NotifyPanel = dynamic(() => import("./notify-panel").then((m) => m.NotifyPanel), { ssr: false });
const IMPanel = dynamic(() => import("./im-panel").then((m) => m.IMPanel), { ssr: false });

export const NOTIFICATIONS_SECTIONS = [
  { id: "notify", label: "通知推送" },
  { id: "im", label: "IM 控制" },
] as const;

export type NotificationsSectionId = (typeof NOTIFICATIONS_SECTIONS)[number]["id"];

function isNotificationsSection(v: string | null | undefined): v is NotificationsSectionId {
  return Boolean(v && NOTIFICATIONS_SECTIONS.some((s) => s.id === v));
}

function NotificationsWorkbenchInner({ initialSection }: { initialSection?: NotificationsSectionId }) {
  const searchParams = useSearchParams();
  const tabParam = searchParams.get("tab");
  const [active, setActive] = React.useState<NotificationsSectionId>(
    initialSection ?? (isNotificationsSection(tabParam) ? tabParam : "notify"),
  );
  const prevTabParam = React.useRef<string | null>(tabParam);

  React.useEffect(() => {
    if (initialSection) return;
    if (isNotificationsSection(tabParam)) {
      setActive(tabParam);
    } else if (prevTabParam.current && !tabParam) {
      setActive("notify");
    }
    prevTabParam.current = tabParam;
  }, [initialSection, tabParam]);

  const handleSectionChange = React.useCallback(
    (id: string) => {
      const next = id as NotificationsSectionId;
      setActive(next);
      if (!initialSection && typeof window !== "undefined") {
        const url = new URL(window.location.href);
        if (next === "notify") url.searchParams.delete("tab");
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
          sections={NOTIFICATIONS_SECTIONS}
          active={active}
          onChange={handleSectionChange}
          ariaLabel="通知与 IM 分区"
        />
      }
    >
      <div>
        <h1 className="flex items-center gap-2 font-semibold text-xl tracking-tight">
          <BellRingIcon className="size-5 text-muted-foreground" /> 通知与 IM
        </h1>
        <p className="text-muted-foreground text-sm">通知推送渠道与 IM 远程控制任务的统一入口。</p>
      </div>

      {active === "notify" && <NotifyPanel />}
      {active === "im" && <IMPanel />}
    </PageShell>
  );
}

export function NotificationsWorkbench(props: { initialSection?: NotificationsSectionId }) {
  return (
    <React.Suspense fallback={null}>
      <NotificationsWorkbenchInner {...props} />
    </React.Suspense>
  );
}
