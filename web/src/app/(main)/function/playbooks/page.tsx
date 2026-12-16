"use client";

import { KnowledgeWorkbench } from "../knowledge/_components/knowledge-workbench";

// 兼容别名：打法库已合入「知识库」工作台。
export default function PlaybooksPage() {
  return <KnowledgeWorkbench initialSection="playbooks" />;
}
