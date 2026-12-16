"use client";

import * as React from "react";

import dynamic from "next/dynamic";

import { Blocks as BlocksIcon } from "lucide-react";

import { PanelSkeleton, useWorkbenchTab, WorkbenchShell, WorkbenchSkeleton } from "@/components/workbench";

const ToolsPanel = dynamic(() => import("./tools-panel").then((m) => m.ToolsPanel), {
  ssr: false,
  loading: () => <PanelSkeleton />,
});
const SkillsPanel = dynamic(() => import("./skills-panel").then((m) => m.SkillsPanel), {
  ssr: false,
  loading: () => <PanelSkeleton />,
});
const MCPPanel = dynamic(() => import("./mcp-panel").then((m) => m.MCPPanel), {
  ssr: false,
  loading: () => <PanelSkeleton />,
});
const LLMPanel = dynamic(() => import("./llm-panel").then((m) => m.LLMPanel), {
  ssr: false,
  loading: () => <PanelSkeleton />,
});
const AgentsPanel = dynamic(() => import("./agents-panel").then((m) => m.AgentsPanel), {
  ssr: false,
  loading: () => <PanelSkeleton />,
});

export const CAPABILITY_SECTIONS = [
  { id: "tools", label: "工具" },
  { id: "skills", label: "技能" },
  { id: "mcp", label: "MCP" },
  { id: "llm", label: "LLM 配置" },
  { id: "agents", label: "Agent 管理" },
] as const;

export type CapabilitySectionId = (typeof CAPABILITY_SECTIONS)[number]["id"];

function CapabilitiesWorkbenchInner({ initialSection }: { initialSection?: CapabilitySectionId }) {
  const [active, setActive] = useWorkbenchTab({
    sections: CAPABILITY_SECTIONS,
    initialSection,
    defaultSection: "tools",
  });

  return (
    <WorkbenchShell
      sections={CAPABILITY_SECTIONS}
      active={active}
      onChange={setActive}
      ariaLabel="能力与模型分区"
      icon={<BlocksIcon />}
      title="能力与模型"
      description="工具、技能、MCP 与模型 / Agent 的统一配置入口。"
    >
      {active === "tools" && <ToolsPanel />}
      {active === "skills" && <SkillsPanel />}
      {active === "mcp" && <MCPPanel />}
      {active === "llm" && <LLMPanel />}
      {active === "agents" && <AgentsPanel />}
    </WorkbenchShell>
  );
}

export function CapabilitiesWorkbench(props: { initialSection?: CapabilitySectionId }) {
  return (
    <React.Suspense fallback={<WorkbenchSkeleton />}>
      <CapabilitiesWorkbenchInner {...props} />
    </React.Suspense>
  );
}
