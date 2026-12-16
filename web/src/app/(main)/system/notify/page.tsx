"use client";

import { NotificationsWorkbench } from "../notifications/_components/notifications-workbench";

// 兼容别名：通知推送已合入「通知与 IM」工作台。
export default function NotifyPage() {
  return <NotificationsWorkbench initialSection="notify" />;
}
