"use client";

import { NotificationsWorkbench } from "../notifications/_components/notifications-workbench";

// 兼容别名：IM 控制已合入「通知与 IM」工作台。
export default function IMPage() {
  return <NotificationsWorkbench initialSection="im" />;
}
