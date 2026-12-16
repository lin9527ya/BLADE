import {
  Activity,
  BellRing,
  Blocks,
  BookOpen,
  Bot,
  Brain,
  Bug,
  ClipboardCheck,
  FileCheck2,
  FolderKanban,
  FolderOpen,
  HardDrive,
  KeyRound,
  LayoutDashboard,
  type LucideIcon,
  MessageSquare,
  Network,
  Plug,
  Radio,
  ScrollText,
  ServerCog,
  Settings2,
  ShieldAlert,
  ShieldCheck,
  Sparkles,
  Target,
  Terminal,
  Trophy,
  Wrench,
} from "lucide-react";

export type NavBadge = "new" | "soon";

export interface NavSubItem {
  id: string;
  title: string;
  url: string;
  matchUrls?: readonly string[];
  keywords?: readonly string[];
  icon?: LucideIcon;
  badge?: NavBadge;
  disabled?: boolean;
  newTab?: boolean;
}

interface NavItemBase {
  id: string;
  title: string;
  icon?: LucideIcon;
  badge?: NavBadge;
  /** liveBadge：需要实时计数的角标（目前只有拦截待审批）。声明式挂载可确保折叠与改名不丢失红点。 */
  liveBadge?: "intercept_pending";
  keywords?: readonly string[];
  disabled?: boolean;
  newTab?: boolean;
}

export interface NavMainLinkItem extends NavItemBase {
  url: string;
  matchUrls?: readonly string[];
  subItems?: never;
}

export interface NavMainParentItem extends NavItemBase {
  subItems: NavSubItem[];
}

export type NavMainItem = NavMainLinkItem | NavMainParentItem;

export interface NavGroup {
  id: number;
  label?: string;
  items: NavMainItem[];
}

export interface QuickSearchAlias {
  id: string;
  group: string;
  title: string;
  subtitle: string;
  url: string;
  keywords: readonly string[];
  icon?: LucideIcon;
}

export const sidebarItems: NavGroup[] = [
  {
    id: 1,
    label: "核心作战",
    items: [
      { id: "dashboard", title: "仪表盘", url: "/dashboard", icon: LayoutDashboard },
      { id: "chat", title: "对话", url: "/chat", icon: MessageSquare },
      {
        id: "tasks",
        title: "任务",
        url: "/function/tasks",
        matchUrls: ["/function/tasks", "/function/schedules"],
        keywords: ["计划任务", "已归档", "schedule", "cron"],
        icon: Target,
      },
      { id: "findings", title: "发现", url: "/function/findings", icon: Bug },
      {
        id: "assets",
        title: "资产",
        url: "/function/assets",
        matchUrls: ["/function/assets", "/function/companies", "/function/sync"],
        keywords: ["企业", "ScopeSentry", "资产同步", "FOFA"],
        icon: Network,
      },
      {
        id: "loot",
        title: "战果",
        url: "/function/loot",
        matchUrls: ["/function/loot", "/function/credentials", "/function/footholds"],
        keywords: ["战果台账", "凭据工作台", "据点与隧道", "账号尝试", "遗留物"],
        icon: Trophy,
      },
      { id: "traffic", title: "流量", url: "/function/traffic", keywords: ["真机", "MITM", "Pinning"], icon: Activity },
    ],
  },
  {
    id: 2,
    label: "编排与审计",
    items: [
      {
        id: "projects-delivery",
        title: "项目与交付",
        url: "/function/delivery",
        matchUrls: ["/function/delivery", "/function/campaigns", "/function/deliverables", "/function/coverage"],
        keywords: ["战役", "交付物", "覆盖与检测", "campaign", "deliverable", "coverage"],
        icon: FolderKanban,
      },
      {
        id: "knowledge-base",
        title: "知识库",
        url: "/function/knowledge",
        matchUrls: ["/function/knowledge", "/function/playbooks", "/function/cve"],
        keywords: ["打法库", "CVE 库", "playbook", "cve"],
        icon: BookOpen,
      },
      {
        id: "global-audit",
        title: "全局审计",
        url: "/function/audit",
        matchUrls: [
          "/function/audit",
          "/function/broadcast",
          "/function/commands",
          "/function/verification-ledger",
          "/function/workspace",
        ],
        keywords: ["全局播报", "工具执行", "工作空间", "验证台账", "broadcast", "commands", "workspace"],
        icon: ClipboardCheck,
      },
    ],
  },
  {
    id: 3,
    label: "系统与运维",
    items: [
      {
        id: "capabilities",
        title: "能力与模型",
        url: "/system/capabilities",
        matchUrls: [
          "/system/capabilities",
          "/system/tools",
          "/system/skills",
          "/system/mcp",
          "/system/llm",
          "/system/agents",
        ],
        keywords: ["工具", "技能", "MCP", "LLM 配置", "Agent 管理"],
        icon: Blocks,
      },
      {
        id: "intercept",
        title: "拦截与审批",
        url: "/system/intercept",
        matchUrls: ["/system/intercept"],
        keywords: ["审批记录", "资产黑名单", "命令拦截"],
        icon: ShieldAlert,
        liveBadge: "intercept_pending",
      },
      {
        id: "channels-notify",
        title: "通知与 IM",
        url: "/system/notifications",
        matchUrls: ["/system/notifications", "/system/notify", "/system/im"],
        keywords: ["通知推送", "IM 控制", "钉钉", "飞书", "notify", "im"],
        icon: BellRing,
      },
      {
        id: "ops-observability",
        title: "运维与观测",
        url: "/system/ops",
        matchUrls: ["/system/ops", "/system/diagnostics", "/system/logs", "/system/storage", "/function/llm-records"],
        keywords: ["运行体检", "实时日志", "存储管理", "LLM 录制", "diagnostics", "logs", "storage"],
        icon: ServerCog,
      },
      {
        id: "settings",
        title: "系统配置",
        url: "/system/settings",
        matchUrls: ["/system/settings", "/system/api-tokens"],
        keywords: ["API 令牌", "审计", "代理", "搜索", "策略"],
        icon: Settings2,
      },
    ],
  },
];

// 收编进 Tabs / PageShell 的高频直达别名，保证 Cmd/Ctrl + J 仍可一键搜达。
export const quickSearchAliases: readonly QuickSearchAlias[] = [
  {
    id: "schedules",
    group: "核心作战",
    title: "计划任务",
    subtitle: "任务 → 计划任务（Cron 定时建任务）",
    url: "/function/tasks?tab=schedules",
    keywords: ["计划任务", "定时", "schedule", "cron"],
    icon: Target,
  },
  {
    id: "sync",
    group: "核心作战",
    title: "资产同步",
    subtitle: "资产 → ScopeSentry 外部同步",
    url: "/function/assets?action=sync",
    keywords: ["资产同步", "scopesentry", "sync", "外部数据源"],
    icon: Network,
  },
  {
    id: "credentials",
    group: "核心作战",
    title: "凭据工作台",
    subtitle: "战果 → 凭据工作台（核验 / 标失效）",
    url: "/function/loot?tab=credentials",
    keywords: ["凭据", "credential", "口令", "密码", "密钥"],
    icon: KeyRound,
  },
  {
    id: "footholds",
    group: "核心作战",
    title: "据点与隧道",
    subtitle: "战果 → 据点与隧道（存活检查 / SOCKS）",
    url: "/function/loot?tab=footholds",
    keywords: ["据点", "隧道", "foothold", "tunnel", "socks", "webshell"],
    icon: Terminal,
  },
  {
    id: "verification-ledger",
    group: "全局审计",
    title: "验证台账",
    subtitle: "工具执行 → 验证视角（状态与退出码汇总）",
    url: "/function/commands?view=verification",
    keywords: ["验证台账", "verification", "退出码"],
    icon: ShieldCheck,
  },
  {
    id: "api-tokens",
    group: "系统与运维",
    title: "API 令牌",
    subtitle: "系统配置 → API 令牌与操作审计",
    url: "/system/settings?section=tokens",
    keywords: ["api", "token", "令牌", "审计", "prometheus"],
    icon: KeyRound,
  },
  {
    id: "campaigns",
    group: "编排与审计",
    title: "战役",
    subtitle: "项目与交付 → 战役",
    url: "/function/delivery?tab=campaigns",
    keywords: ["战役", "campaign", "项目", "作业"],
    icon: FolderKanban,
  },
  {
    id: "deliverables",
    group: "编排与审计",
    title: "交付物",
    subtitle: "项目与交付 → 交付物",
    url: "/function/delivery?tab=deliverables",
    keywords: ["交付物", "deliverable", "版本", "签收"],
    icon: FileCheck2,
  },
  {
    id: "coverage",
    group: "编排与审计",
    title: "覆盖与检测",
    subtitle: "项目与交付 → 覆盖与检测",
    url: "/function/delivery?tab=coverage",
    keywords: ["覆盖", "检测", "ATT&CK", "coverage", "detection"],
    icon: ShieldCheck,
  },
  {
    id: "playbooks",
    group: "编排与审计",
    title: "打法库",
    subtitle: "知识库 → 打法库",
    url: "/function/knowledge?tab=playbooks",
    keywords: ["打法", "playbook", "知识库"],
    icon: BookOpen,
  },
  {
    id: "cves",
    group: "编排与审计",
    title: "CVE 库",
    subtitle: "知识库 → CVE 库",
    url: "/function/knowledge?tab=cve",
    keywords: ["cve", "漏洞库", "知识库"],
    icon: ShieldAlert,
  },
  {
    id: "broadcast",
    group: "编排与审计",
    title: "全局播报",
    subtitle: "全局审计 → 全局播报",
    url: "/function/audit?tab=broadcast",
    keywords: ["全局播报", "broadcast", "事件流", "活动"],
    icon: Radio,
  },
  {
    id: "commands",
    group: "编排与审计",
    title: "工具执行",
    subtitle: "全局审计 → 工具执行",
    url: "/function/audit?tab=commands",
    keywords: ["工具执行", "命令历史", "验证台账", "verification", "commands"],
    icon: Terminal,
  },
  {
    id: "workspace",
    group: "编排与审计",
    title: "工作空间",
    subtitle: "全局审计 → 工作空间",
    url: "/function/audit?tab=workspace",
    keywords: ["工作空间", "文件", "workspace", "产物"],
    icon: FolderOpen,
  },
  {
    id: "tools",
    group: "系统与运维",
    title: "工具",
    subtitle: "能力与模型 → 工具",
    url: "/system/capabilities?tab=tools",
    keywords: ["工具", "tool", "自定义工具"],
    icon: Wrench,
  },
  {
    id: "skills",
    group: "系统与运维",
    title: "技能",
    subtitle: "能力与模型 → 技能",
    url: "/system/capabilities?tab=skills",
    keywords: ["技能", "skill"],
    icon: Sparkles,
  },
  {
    id: "mcp",
    group: "系统与运维",
    title: "MCP",
    subtitle: "能力与模型 → MCP",
    url: "/system/capabilities?tab=mcp",
    keywords: ["mcp", "服务器", "工具服务器"],
    icon: Plug,
  },
  {
    id: "llm",
    group: "系统与运维",
    title: "LLM 配置",
    subtitle: "能力与模型 → LLM 配置",
    url: "/system/capabilities?tab=llm",
    keywords: ["llm", "模型", "配置", "profile"],
    icon: Brain,
  },
  {
    id: "agents",
    group: "系统与运维",
    title: "Agent 管理",
    subtitle: "能力与模型 → Agent 管理",
    url: "/system/capabilities?tab=agents",
    keywords: ["agent", "提示词", "prompt"],
    icon: Bot,
  },
  {
    id: "notify",
    group: "系统与运维",
    title: "通知推送",
    subtitle: "通知与 IM → 通知推送",
    url: "/system/notifications?tab=notify",
    keywords: ["通知", "推送", "渠道", "notify", "webhook"],
    icon: BellRing,
  },
  {
    id: "im",
    group: "系统与运维",
    title: "IM 控制",
    subtitle: "通知与 IM → IM 控制",
    url: "/system/notifications?tab=im",
    keywords: ["im", "钉钉", "飞书", "远程控制"],
    icon: MessageSquare,
  },
  {
    id: "diagnostics",
    group: "系统与运维",
    title: "运行体检",
    subtitle: "运维与观测 → 运行体检",
    url: "/system/ops?tab=diagnostics",
    keywords: ["运行体检", "诊断", "缓存", "diagnostics"],
    icon: Activity,
  },
  {
    id: "logs",
    group: "系统与运维",
    title: "实时日志",
    subtitle: "运维与观测 → 实时日志",
    url: "/system/ops?tab=logs",
    keywords: ["日志", "logs", "实时"],
    icon: ScrollText,
  },
  {
    id: "storage",
    group: "系统与运维",
    title: "存储管理",
    subtitle: "运维与观测 → 存储管理",
    url: "/system/ops?tab=storage",
    keywords: ["存储", "清理", "storage", "保留天数"],
    icon: HardDrive,
  },
  {
    id: "llm-records",
    group: "系统与运维",
    title: "LLM 录制",
    subtitle: "运维与观测 → LLM 录制",
    url: "/system/ops?tab=llm-records",
    keywords: ["llm", "录制", "抓包", "raw", "sse", "调试"],
    icon: Radio,
  },
];
