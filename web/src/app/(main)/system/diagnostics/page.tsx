"use client";

import { OpsWorkbench } from "../ops/_components/ops-workbench";

// 兼容别名：运行体检已合入「运维与观测」工作台。
export default function DiagnosticsPage() {
  return <OpsWorkbench initialSection="diagnostics" />;
}
