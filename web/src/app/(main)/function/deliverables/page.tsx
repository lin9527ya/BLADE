"use client";

import { DeliveryWorkbench } from "../delivery/_components/delivery-workbench";

// 兼容别名：交付物已合入「项目与交付」工作台。
export default function DeliverablesPage() {
  return <DeliveryWorkbench initialSection="deliverables" />;
}
