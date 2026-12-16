"use client";

import { DeliveryWorkbench } from "../delivery/_components/delivery-workbench";

// 兼容别名：覆盖与检测已合入「项目与交付」工作台。
export default function CoveragePage() {
  return <DeliveryWorkbench initialSection="coverage" />;
}
