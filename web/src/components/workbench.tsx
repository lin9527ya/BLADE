"use client";

import * as React from "react";

import { useSearchParams } from "next/navigation";

import { PageHeader, PageShell, SectionNav } from "@/components/page-sections";
import { Skeleton } from "@/components/ui/skeleton";
import { buildWorkbenchUrl, isWorkbenchSection, resolveWorkbenchSection } from "@/lib/workbench-tab";

/** 工作台统一的 ?tab= 同步：别名壳页固定 initialSection，其它情况回写 URL（保留其它参数）。 */
export interface TabSection<Id extends string = string> {
  readonly id: Id;
  readonly label: string;
  readonly badge?: number;
}

export function useWorkbenchTab<Id extends string>({
  sections,
  initialSection,
  defaultSection,
  param = "tab",
}: {
  sections: readonly TabSection<Id>[];
  initialSection?: Id;
  defaultSection: Id;
  param?: string;
}): readonly [Id, (id: Id) => void] {
  const searchParams = useSearchParams();
  const tabParam = searchParams.get(param);
  const [active, setActive] = React.useState<Id>(
    resolveWorkbenchSection({ sections, initialSection, tab: tabParam, defaultSection }),
  );
  const prevTabParam = React.useRef<string | null>(tabParam);
  const sectionsRef = React.useRef(sections);
  sectionsRef.current = sections;

  React.useEffect(() => {
    if (initialSection) return;
    if (isWorkbenchSection(sectionsRef.current, tabParam)) {
      setActive(tabParam);
    } else if (prevTabParam.current && !tabParam) {
      setActive(defaultSection);
    }
    prevTabParam.current = tabParam;
  }, [initialSection, tabParam, defaultSection]);

  const change = React.useCallback(
    (id: Id) => {
      setActive(id);
      if (initialSection || typeof window === "undefined") return;
      const next = buildWorkbenchUrl({
        href: window.location.href,
        section: id,
        defaultSection,
        param,
      });
      window.history.replaceState(null, "", next);
    },
    [initialSection, defaultSection, param],
  );

  return [active, change] as const;
}

/** 工作台外壳：左侧分区导航 + 唯一 h1 页头 + 当前分区面板。 */
export function WorkbenchShell<Id extends string>({
  sections,
  active,
  onChange,
  ariaLabel,
  icon,
  title,
  description,
  children,
}: {
  sections: readonly TabSection<Id>[];
  active: Id;
  onChange: (id: Id) => void;
  ariaLabel: string;
  icon?: React.ReactNode;
  title: React.ReactNode;
  description?: React.ReactNode;
  children: React.ReactNode;
}) {
  return (
    <PageShell
      nav={
        <SectionNav sections={sections} active={active} onChange={(id) => onChange(id as Id)} ariaLabel={ariaLabel} />
      }
    >
      <div className="flex min-w-0 flex-col gap-6">
        <PageHeader icon={icon} title={title} description={description} />
        {children}
      </div>
    </PageShell>
  );
}

/** 动态面板懒加载时的占位，避免切分区闪白。 */
export function PanelSkeleton({ rows = 6 }: { rows?: number }) {
  return (
    <div role="status" aria-label="正在加载" className="flex flex-col gap-3">
      <div className="flex items-center justify-between gap-3">
        <div className="flex flex-col gap-2">
          <Skeleton className="h-5 w-32" />
          <Skeleton className="h-3.5 w-72 max-w-full" />
        </div>
        <Skeleton className="h-8 w-24" />
      </div>
      <div className="flex flex-col gap-2">
        {Array.from({ length: rows }).map((_, i) => (
          <Skeleton key={i} className="h-10 w-full" />
        ))}
      </div>
    </div>
  );
}

/** 工作台外层 Suspense 的兜底：模仿 PageShell 布局，避免首帧白屏。 */
export function WorkbenchSkeleton() {
  return (
    <div role="status" aria-label="正在加载" className="flex flex-col gap-6 lg:flex-row lg:items-start lg:gap-8">
      <div className="flex gap-1 lg:w-44 lg:flex-col">
        {Array.from({ length: 4 }).map((_, i) => (
          <Skeleton key={i} className="h-8 w-24 lg:w-full" />
        ))}
      </div>
      <div className="flex min-w-0 flex-1 flex-col gap-6">
        <div className="flex flex-col gap-2">
          <Skeleton className="h-6 w-40" />
          <Skeleton className="h-4 w-80 max-w-full" />
        </div>
        <PanelSkeleton />
      </div>
    </div>
  );
}
