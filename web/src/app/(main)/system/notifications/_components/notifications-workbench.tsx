"use client";

import * as React from "react";

import dynamic from "next/dynamic";

import { BellRing as BellRingIcon } from "lucide-react";

import { PanelSkeleton, useWorkbenchTab, WorkbenchShell, WorkbenchSkeleton } from "@/components/workbench";

const NotifyPanel = dynamic(() => import("./notify-panel").then((m) => m.NotifyPanel), {
  ssr: false,
  loading: () => <PanelSkeleton />,
});
const IMPanel = dynamic(() => import("./im-panel").then((m) => m.IMPanel), {
  ssr: false,
  loading: () => <PanelSkeleton />,
});

export const NOTIFICATIONS_SECTIONS = [
  { id: "notify", label: "通知推送" },
  { id: "im", label: "IM 控制" },
] as const;

export type NotificationsSectionId = (typeof NOTIFICATIONS_SECTIONS)[number]["id"];

function NotificationsWorkbenchInner({ initialSection }: { initialSection?: NotificationsSectionId }) {
  const [active, setActive] = useWorkbenchTab({
    sections: NOTIFICATIONS_SECTIONS,
    initialSection,
    defaultSection: "notify",
  });

  return (
    <WorkbenchShell
      sections={NOTIFICATIONS_SECTIONS}
      active={active}
      onChange={setActive}
      ariaLabel="通知与 IM 分区"
      icon={<BellRingIcon />}
      title="通知与 IM"
      description="通知推送渠道与 IM 远程控制任务的统一入口。"
    >
      {active === "notify" && <NotifyPanel />}
      {active === "im" && <IMPanel />}
    </WorkbenchShell>
  );
}

export function NotificationsWorkbench(props: { initialSection?: NotificationsSectionId }) {
  return (
    <React.Suspense fallback={<WorkbenchSkeleton />}>
      <NotificationsWorkbenchInner {...props} />
    </React.Suspense>
  );
}
