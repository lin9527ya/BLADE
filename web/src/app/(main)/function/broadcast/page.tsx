"use client";

import { AuditWorkbench } from "../audit/_components/audit-workbench";

// 兼容别名：全局播报已合入「全局审计」工作台。
export default function GlobalBroadcastPage() {
  return <AuditWorkbench initialSection="broadcast" />;
}
