"use client";

import * as React from "react";

import { useRouter } from "next/navigation";

import {
  ActivityIcon,
  BookOpenIcon,
  BugIcon,
  Clock3Icon,
  HardDriveIcon,
  KeyboardIcon,
  MoonIcon,
  NetworkIcon,
  OctagonXIcon,
  PlusCircleIcon,
  RadarIcon,
  SearchIcon,
  ShieldAlertIcon,
  SunIcon,
  TargetIcon,
} from "lucide-react";
import { useTheme } from "next-themes";
import { toast } from "sonner";

import { Button } from "@/components/ui/button";
import {
  Command,
  CommandDialog,
  CommandEmpty,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
  CommandSeparator,
} from "@/components/ui/command";
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Spinner } from "@/components/ui/spinner";
import { api } from "@/lib/api";
import { useI18n } from "@/lib/i18n";
import { getLocalStorageValue, setLocalStorageValue } from "@/lib/local-storage.client";
import type { GlobalSearchHit } from "@/lib/types";
import type { NavMainItem } from "@/navigation/sidebar/sidebar-items";
import { quickSearchAliases, sidebarItems } from "@/navigation/sidebar/sidebar-items";

type SearchItem = {
  id: string;
  groupId?: number;
  group: string;
  label: string;
  subtitle?: string;
  keywords?: readonly string[];
  url: string;
  icon?: NavMainItem["icon"];
  disabled?: boolean;
  newTab?: boolean;
  isAlias?: boolean;
};

type RecentItem = {
  title: string;
  subtitle?: string;
  url: string;
  kind: string;
};

const RECENT_KEY = "blade.recent";
const REMOTE_GROUPS: {
  key: keyof RemoteResults;
  label: string;
  icon: React.ComponentType<{ className?: string }>;
}[] = [
  { key: "tasks", label: "任务", icon: TargetIcon },
  { key: "findings", label: "发现", icon: BugIcon },
  { key: "assets", label: "资产", icon: NetworkIcon },
  { key: "cves", label: "CVE", icon: ShieldAlertIcon },
  { key: "playbooks", label: "打法", icon: BookOpenIcon },
];

type RemoteResults = {
  tasks: GlobalSearchHit[];
  findings: GlobalSearchHit[];
  assets: GlobalSearchHit[];
  cves: GlobalSearchHit[];
  playbooks: GlobalSearchHit[];
};

const EMPTY_REMOTE: RemoteResults = {
  tasks: [],
  findings: [],
  assets: [],
  cves: [],
  playbooks: [],
};

const sidebarGroupLabels = new Set(sidebarItems.flatMap((group) => (group.label ? [group.label] : [])));

function getSubItemGroup(groupLabel: string | undefined, itemTitle: string) {
  return sidebarGroupLabels.has(itemTitle) ? (groupLabel ?? "Other") : itemTitle;
}

// 原始（中文）结构：保留分组与别名关键词以便统一翻译与搜索，不改变分组归属关系。
const rawSearchItems: SearchItem[] = [
  ...sidebarItems.flatMap((group) =>
    group.items.flatMap((item) => {
      if (item.subItems) {
        return item.subItems.map((sub) => ({
          id: sub.id,
          group: getSubItemGroup(group.label, item.title),
          label: sub.title,
          keywords: sub.keywords,
          url: sub.url,
          icon: sub.icon ?? item.icon,
          disabled: sub.disabled,
          newTab: sub.newTab,
        }));
      }
      return [
        {
          id: item.id,
          groupId: group.id,
          group: group.label ?? "Other",
          label: item.title,
          keywords: item.keywords,
          url: item.url,
          icon: item.icon,
          disabled: item.disabled,
          newTab: item.newTab,
        },
      ];
    }),
  ),
  ...quickSearchAliases.map((alias) => ({
    id: alias.id,
    group: alias.group,
    label: alias.title,
    subtitle: alias.subtitle,
    keywords: alias.keywords,
    url: alias.url,
    icon: alias.icon,
    isAlias: true,
  })),
];

function getAvailableItems(items: SearchItem[]) {
  return items.filter((item) => !item.disabled && !item.isAlias && !item.url.includes("coming-soon"));
}

const rawRecommendations = getAvailableItems(rawSearchItems);

function groupBy(items: SearchItem[]) {
  const groups = [...new Set(items.map((item) => item.group))];
  return groups.map((group) => ({
    group,
    items: items.filter((item) => item.group === group),
  }));
}

function readRecent(): RecentItem[] {
  const raw = getLocalStorageValue(RECENT_KEY);
  if (!raw) return [];
  try {
    const parsed = JSON.parse(raw) as unknown;
    if (!Array.isArray(parsed)) return [];
    return parsed
      .filter(
        (item): item is RecentItem =>
          typeof item === "object" &&
          item !== null &&
          typeof (item as RecentItem).title === "string" &&
          typeof (item as RecentItem).url === "string",
      )
      .slice(0, 10);
  } catch {
    return [];
  }
}

function rememberRecent(item: RecentItem) {
  const next = [item, ...readRecent().filter((current) => current.url !== item.url)].slice(0, 10);
  setLocalStorageValue(RECENT_KEY, JSON.stringify(next));
}

export function SearchDialog() {
  const { t } = useI18n();
  const { resolvedTheme, setTheme } = useTheme();
  const [open, setOpen] = React.useState(false);
  const [shortcutsOpen, setShortcutsOpen] = React.useState(false);
  const [query, setQuery] = React.useState("");
  const [remote, setRemote] = React.useState<RemoteResults>(EMPTY_REMOTE);
  const [loading, setLoading] = React.useState(false);
  const [recent, setRecent] = React.useState<RecentItem[]>([]);
  const router = useRouter();
  const searchItems = React.useMemo(
    () =>
      rawSearchItems.map((item) => ({
        ...item,
        label: t(`nav.${item.id}`, item.label),
      })),
    [t],
  );
  const recommendations = React.useMemo(
    () =>
      rawRecommendations.map((item) => ({
        ...item,
        label: t(`nav.${item.id}`, item.label),
      })),
    [t],
  );

  React.useEffect(() => {
    const down = (e: KeyboardEvent) => {
      if ((e.key.toLowerCase() === "k" || e.key.toLowerCase() === "j") && (e.metaKey || e.ctrlKey)) {
        e.preventDefault();
        setOpen((prev) => !prev);
        return;
      }
      if (e.key === "?" && !e.metaKey && !e.ctrlKey && !e.altKey) {
        const target = e.target as HTMLElement | null;
        const tag = target?.tagName?.toLowerCase();
        if (tag === "input" || tag === "textarea" || tag === "select" || target?.isContentEditable) return;
        e.preventDefault();
        setShortcutsOpen((prev) => !prev);
      }
    };
    document.addEventListener("keydown", down);
    return () => document.removeEventListener("keydown", down);
  }, []);

  React.useEffect(() => {
    if (!open) return;
    setRecent(readRecent());
  }, [open]);

  const trimmed = query.trim();
  React.useEffect(() => {
    if (!open || trimmed.length === 0) {
      setRemote(EMPTY_REMOTE);
      setLoading(false);
      return;
    }
    let alive = true;
    setLoading(true);
    const timer = window.setTimeout(() => {
      api
        .globalSearch(trimmed, 5)
        .then((result) => {
          if (!alive) return;
          setRemote(result);
        })
        .catch(() => {
          if (!alive) return;
          setRemote(EMPTY_REMOTE);
        })
        .finally(() => {
          if (alive) setLoading(false);
        });
    }, 200);
    return () => {
      alive = false;
      window.clearTimeout(timer);
    };
  }, [open, trimmed]);

  const handleOpenChange = React.useCallback((value: boolean) => {
    setOpen(value);
    if (!value) {
      setQuery("");
      setRemote(EMPTY_REMOTE);
      setLoading(false);
    }
  }, []);

  const navigate = React.useCallback(
    (url: string, newTab?: boolean) => {
      handleOpenChange(false);
      if (newTab) {
        window.open(url, "_blank", "noopener,noreferrer");
      } else {
        router.push(url);
      }
    },
    [handleOpenChange, router],
  );

  const handleSelect = (item: SearchItem) => {
    if (item.disabled) return;
    rememberRecent({
      title: item.label,
      subtitle: item.subtitle,
      url: item.url,
      kind: "page",
    });
    navigate(item.url, item.newTab);
  };

  const handleRemoteSelect = (kind: string, item: GlobalSearchHit) => {
    rememberRecent({
      title: item.title,
      subtitle: item.subtitle,
      url: item.url,
      kind,
    });
    navigate(item.url);
  };

  const quickActions = React.useMemo(
    () => [
      {
        id: "action-new-task",
        label: "新建渗透任务",
        subtitle: "前往任务工作台创建新目标任务",
        keywords: ["new", "task", "create", "新建", "任务"],
        icon: PlusCircleIcon,
        run: () => navigate("/function/tasks"),
      },
      {
        id: "action-toggle-theme",
        label: resolvedTheme === "dark" ? "切换为浅色主题" : "切换为深色主题",
        subtitle: "立即切换控制台浅色 / 深色配色",
        keywords: ["theme", "dark", "light", "主题", "暗黑", "深色", "浅色"],
        icon: resolvedTheme === "dark" ? SunIcon : MoonIcon,
        run: () => {
          const next = resolvedTheme === "dark" ? "light" : "dark";
          setTheme(next);
          handleOpenChange(false);
          toast.success(next === "dark" ? "已切换为深色主题" : "已切换为浅色主题");
        },
      },
      {
        id: "action-intel-search",
        label: "多源情报资产搜索",
        subtitle: "FOFA / 360 Quake / 奇安信 Hunter / Shodan / crt.sh",
        keywords: ["fofa", "quake", "hunter", "shodan", "crtsh", "情报", "测绘"],
        icon: RadarIcon,
        run: () => navigate("/function/assets"),
      },
      {
        id: "action-kill-switch",
        label: "紧急停机开关与授权管控（RoE）",
        subtitle: "查看或触发平台级停机开关与作业时间窗",
        keywords: ["kill", "stop", "roe", "scope", "停机", "紧急", "授权"],
        icon: OctagonXIcon,
        run: () => navigate("/system/settings?section=scope"),
      },
      {
        id: "action-diagnostics",
        label: "运行体检与实时指标",
        subtitle: "SSE 订阅、Observer 纠偏、缓存诊断与 Prometheus 导出",
        keywords: ["metrics", "prometheus", "sse", "diagnostics", "诊断", "体检", "指标"],
        icon: ActivityIcon,
        run: () => navigate("/system/ops"),
      },
      {
        id: "action-storage",
        label: "存储体检与磁盘清理",
        subtitle: "按任务与表分类清理日志、转写与 content_artifacts",
        keywords: ["storage", "clean", "vacuum", "disk", "存储", "清理"],
        icon: HardDriveIcon,
        run: () => navigate("/system/storage"),
      },
      {
        id: "action-shortcuts",
        label: "查看键盘快捷键速查表",
        subtitle: "按 ? 随时打开快捷键说明",
        keywords: ["shortcut", "hotkey", "keyboard", "快捷键", "帮助"],
        icon: KeyboardIcon,
        run: () => {
          handleOpenChange(false);
          setShortcutsOpen(true);
        },
      },
    ],
    [resolvedTheme, setTheme, handleOpenChange, navigate],
  );

  const matchedActions = React.useMemo(() => {
    if (!trimmed) return quickActions;
    const needle = trimmed.toLowerCase();
    return quickActions.filter(
      (a) =>
        a.label.toLowerCase().includes(needle) ||
        a.subtitle.toLowerCase().includes(needle) ||
        a.keywords.some((k) => k.toLowerCase().includes(needle)),
    );
  }, [quickActions, trimmed]);

  const localPages = React.useMemo(() => {
    if (!trimmed) return [];
    const needle = trimmed.toLowerCase();
    return searchItems.filter(
      (item) =>
        !item.disabled &&
        (item.label.toLowerCase().includes(needle) ||
          item.group.toLowerCase().includes(needle) ||
          (item.subtitle?.toLowerCase().includes(needle) ?? false) ||
          (item.keywords?.some((kw) => kw.toLowerCase().includes(needle)) ?? false)),
    );
  }, [searchItems, trimmed]);

  const remoteGroups = REMOTE_GROUPS.map((config) => ({
    ...config,
    items: remote[config.key] ?? [],
  })).filter((group) => group.items.length > 0);

  const hasResults = matchedActions.length > 0 || localPages.length > 0 || remoteGroups.length > 0;

  const renderGroups = (items: SearchItem[]) =>
    groupBy(items).map(({ group, items: groupItems }, index) => (
      <React.Fragment key={group}>
        {index > 0 && <CommandSeparator />}
        <CommandGroup heading={group}>
          {groupItems.map((item) => (
            <CommandItem
              disabled={item.disabled}
              key={`${group}-${item.id}`}
              value={`page ${group} ${item.label} ${item.subtitle ?? ""}`}
              onSelect={() => handleSelect(item)}
            >
              <span className="flex min-w-0 items-center gap-2">
                {item.icon && <item.icon />}
                <span className="min-w-0">
                  <span className="block truncate">{item.label}</span>
                  {item.subtitle ? (
                    <span className="block truncate text-muted-foreground text-xs">{item.subtitle}</span>
                  ) : null}
                </span>
              </span>
            </CommandItem>
          ))}
        </CommandGroup>
      </React.Fragment>
    ));

  return (
    <>
      <Button
        onClick={() => handleOpenChange(true)}
        variant="link"
        className="px-0! font-normal text-muted-foreground hover:no-underline"
      >
        <SearchIcon data-icon="inline-start" />
        Search
        <kbd className="inline-flex h-5 select-none items-center gap-1 rounded border bg-muted px-1.5 font-medium text-[10px]">
          <span className="text-xs">⌘</span>K
        </kbd>
      </Button>
      <CommandDialog open={open} onOpenChange={handleOpenChange}>
        <Command shouldFilter={false}>
          <CommandInput
            placeholder={t("sidebar.searchMenu", "输入命令或搜索任务、发现、资产、CVE…（Ctrl/⌘ + K / J）")}
            value={query}
            onValueChange={setQuery}
          />
          <CommandList>
            {trimmed && !hasResults && !loading ? (
              <CommandEmpty>{t("sidebar.noResults", "没有匹配的结果")}</CommandEmpty>
            ) : null}
            {trimmed ? (
              <>
                {matchedActions.length > 0 && (
                  <CommandGroup heading="快捷操作">
                    {matchedActions.map((act) => {
                      const Icon = act.icon;
                      return (
                        <CommandItem key={act.id} value={`action ${act.label} ${act.subtitle}`} onSelect={act.run}>
                          <Icon className="size-4 text-primary" />
                          <span className="flex min-w-0 flex-col">
                            <span className="truncate">{act.label}</span>
                            <span className="truncate text-muted-foreground text-xs">{act.subtitle}</span>
                          </span>
                        </CommandItem>
                      );
                    })}
                  </CommandGroup>
                )}
                {matchedActions.length > 0 && localPages.length > 0 && <CommandSeparator />}
                {localPages.length > 0 && renderGroups(localPages)}
                {remoteGroups.map((group, index) => {
                  const Icon = group.icon;
                  return (
                    <React.Fragment key={group.key}>
                      {(index > 0 || localPages.length > 0 || matchedActions.length > 0) && <CommandSeparator />}
                      <CommandGroup heading={group.label}>
                        {group.items.map((item) => (
                          <CommandItem
                            key={`${group.key}-${item.id}`}
                            value={`${group.key} ${item.title} ${item.subtitle ?? ""}`}
                            onSelect={() => handleRemoteSelect(group.key, item)}
                          >
                            <span className="flex min-w-0 items-start gap-2">
                              <Icon className="mt-0.5 size-4 shrink-0 text-muted-foreground" />
                              <span className="min-w-0">
                                <span className="block truncate">{item.title}</span>
                                {item.subtitle ? (
                                  <span className="block truncate text-muted-foreground text-xs">{item.subtitle}</span>
                                ) : null}
                              </span>
                            </span>
                          </CommandItem>
                        ))}
                      </CommandGroup>
                    </React.Fragment>
                  );
                })}
                {loading && (
                  <div className="flex items-center justify-center gap-2 py-3 text-muted-foreground text-xs">
                    <Spinner className="size-3.5" /> 检索中…
                  </div>
                )}
              </>
            ) : (
              <>
                <CommandGroup heading="快捷操作">
                  {quickActions.map((act) => {
                    const Icon = act.icon;
                    return (
                      <CommandItem key={act.id} value={`action ${act.label} ${act.subtitle}`} onSelect={act.run}>
                        <Icon className="size-4 text-primary" />
                        <span className="flex min-w-0 flex-col">
                          <span className="truncate">{act.label}</span>
                          <span className="truncate text-muted-foreground text-xs">{act.subtitle}</span>
                        </span>
                      </CommandItem>
                    );
                  })}
                </CommandGroup>
                <CommandSeparator />
                {recent.length > 0 && (
                  <>
                    <CommandGroup heading="最近访问">
                      {recent.map((item) => (
                        <CommandItem
                          key={`recent-${item.url}`}
                          value={`recent ${item.title} ${item.url}`}
                          onSelect={() => {
                            rememberRecent(item);
                            navigate(item.url);
                          }}
                        >
                          <Clock3Icon className="size-4 text-muted-foreground" />
                          <span className="flex min-w-0 flex-col">
                            <span className="truncate">{item.title}</span>
                            {item.subtitle ? (
                              <span className="truncate text-muted-foreground text-xs">{item.subtitle}</span>
                            ) : null}
                          </span>
                        </CommandItem>
                      ))}
                    </CommandGroup>
                    <CommandSeparator />
                  </>
                )}
                {renderGroups(recommendations)}
              </>
            )}
          </CommandList>
        </Command>
      </CommandDialog>

      <Dialog open={shortcutsOpen} onOpenChange={setShortcutsOpen}>
        <DialogContent className="sm:max-w-md">
          <DialogHeader>
            <DialogTitle className="flex items-center gap-2">
              <KeyboardIcon className="size-4" />
              键盘快捷键速查
            </DialogTitle>
            <DialogDescription>全局与高频工作台快捷按键（在输入框聚焦时自动静默）。</DialogDescription>
          </DialogHeader>
          <div className="divide-y text-sm">
            {[
              ["Ctrl / ⌘ + K 或 J", "打开全局命令面板与搜索"],
              ["Ctrl / ⌘ + B", "展开 / 折叠左侧导航栏"],
              ["?", "打开 / 关闭此快捷键速查表"],
              ["Enter / Shift + Enter", "探索图搜索框：跳转下一个 / 上一个节点"],
              ["Esc", "关闭当前弹窗或清空图谱搜索"],
            ].map(([keys, desc]) => (
              <div key={keys} className="flex items-center justify-between gap-4 py-2.5">
                <span className="text-muted-foreground">{desc}</span>
                <kbd className="shrink-0 rounded border bg-muted px-2 py-0.5 font-mono text-xs">{keys}</kbd>
              </div>
            ))}
          </div>
        </DialogContent>
      </Dialog>
    </>
  );
}
