"use client";

import * as React from "react";

import dynamic from "next/dynamic";
import { useSearchParams } from "next/navigation";

import { Blocks as BlocksIcon } from "lucide-react";

import { PageShell, SectionNav } from "@/components/page-sections";

const ToolsPanel = dynamic(() => import("./tools-panel").then((m) => m.ToolsPanel), { ssr: false });
const SkillsPanel = dynamic(() => import("./skills-panel").then((m) => m.SkillsPanel), { ssr: false });
const MCPPanel = dynamic(() => import("./mcp-panel").then((m) => m.MCPPanel), { ssr: false });
const LLMPanel = dynamic(() => import("./llm-panel").then((m) => m.LLMPanel), { ssr: false });
const AgentsPanel = dynamic(() => import("./agents-panel").then((m) => m.AgentsPanel), { ssr: false });

export const CAPABILITY_SECTIONS = [
  { id: "tools", label: "工具" },
  { id: "skills", label: "技能" },
  { id: "mcp", label: "MCP" },
  { id: "llm", label: "LLM 配置" },
  { id: "agents", label: "Agent 管理" },
] as const;

export type CapabilitySectionId = (typeof CAPABILITY_SECTIONS)[number]["id"];

function isCapabilitySection(v: string | null | undefined): v is CapabilitySectionId {
  return Boolean(v && CAPABILITY_SECTIONS.some((s) => s.id === v));
}

function CapabilitiesWorkbenchInner({ initialSection }: { initialSection?: CapabilitySectionId }) {
  const searchParams = useSearchParams();
  const tabParam = searchParams.get("tab");
  const [active, setActive] = React.useState<CapabilitySectionId>(
    initialSection ?? (isCapabilitySection(tabParam) ? tabParam : "tools"),
  );
  const prevTabParam = React.useRef<string | null>(tabParam);

  React.useEffect(() => {
    if (initialSection) return;
    if (isCapabilitySection(tabParam)) {
      setActive(tabParam);
    } else if (prevTabParam.current && !tabParam) {
      setActive("tools");
    }
    prevTabParam.current = tabParam;
  }, [initialSection, tabParam]);

  const handleSectionChange = React.useCallback(
    (id: string) => {
      const next = id as CapabilitySectionId;
      setActive(next);
      if (!initialSection && typeof window !== "undefined") {
        const url = new URL(window.location.href);
        if (next === "tools") url.searchParams.delete("tab");
        else url.searchParams.set("tab", next);
        window.history.replaceState(null, "", `${url.pathname}${url.search}${url.hash}`);
      }
    },
    [initialSection],
  );

  return (
    <PageShell
      nav={
        <SectionNav
          sections={CAPABILITY_SECTIONS}
          active={active}
          onChange={handleSectionChange}
          ariaLabel="能力与模型分区"
        />
      }
    >
      <div>
        <h1 className="flex items-center gap-2 font-semibold text-xl tracking-tight">
          <BlocksIcon className="size-5 text-muted-foreground" /> 能力与模型
        </h1>
        <p className="text-muted-foreground text-sm">工具、技能、MCP 与模型 / Agent 的统一配置入口。</p>
      </div>

      {active === "tools" && <ToolsPanel />}
      {active === "skills" && <SkillsPanel />}
      {active === "mcp" && <MCPPanel />}
      {active === "llm" && <LLMPanel />}
      {active === "agents" && <AgentsPanel />}
    </PageShell>
  );
}

export function CapabilitiesWorkbench(props: { initialSection?: CapabilitySectionId }) {
  return (
    <React.Suspense fallback={null}>
      <CapabilitiesWorkbenchInner {...props} />
    </React.Suspense>
  );
}
