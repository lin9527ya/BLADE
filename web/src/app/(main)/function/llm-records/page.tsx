"use client";

import { OpsWorkbench } from "../../system/ops/_components/ops-workbench";

// 兼容别名：LLM 录制已合入「运维与观测」工作台。
export default function LLMRecordsPage() {
  return <OpsWorkbench initialSection="llm-records" />;
}
