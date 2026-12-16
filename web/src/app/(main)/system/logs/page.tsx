"use client";

import { OpsWorkbench } from "../ops/_components/ops-workbench";

// 兼容别名：实时日志已合入「运维与观测」工作台。
export default function LogsPage() {
  return <OpsWorkbench initialSection="logs" />;
}
