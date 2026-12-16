"use client";

import { KnowledgeWorkbench } from "../knowledge/_components/knowledge-workbench";

// 兼容别名：CVE 库已合入「知识库」工作台。
export default function CVEPage() {
  return <KnowledgeWorkbench initialSection="cve" />;
}
