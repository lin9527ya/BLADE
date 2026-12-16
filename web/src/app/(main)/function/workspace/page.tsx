"use client";

import { AuditWorkbench } from "../audit/_components/audit-workbench";

// 兼容别名：工作空间已合入「全局审计」工作台。
export default function WorkspacePage() {
  return <AuditWorkbench initialSection="workspace" />;
}
