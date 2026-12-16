"use client";

import { CapabilitiesWorkbench } from "../capabilities/_components/capabilities-workbench";

// 兼容别名：技能已合入「能力与模型」工作台。
export default function SkillsPage() {
  return <CapabilitiesWorkbench initialSection="skills" />;
}
