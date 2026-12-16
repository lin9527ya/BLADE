"use client";

import { OpsWorkbench } from "../ops/_components/ops-workbench";

// 兼容别名：存储管理已合入「运维与观测」工作台。
export default function StoragePage() {
  return <OpsWorkbench initialSection="storage" />;
}
