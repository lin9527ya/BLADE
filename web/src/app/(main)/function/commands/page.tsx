"use client";

import { AuditWorkbench } from "../audit/_components/audit-workbench";

// 兼容别名：工具执行已合入「全局审计」工作台。
export default function CommandsPage() {
  return <AuditWorkbench initialSection="commands" />;
}
