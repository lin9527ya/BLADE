// 工作台分区（SectionNav）的纯逻辑：解析活动分区与生成切换后的 URL。
// 抽出来是为了让所有工作台共用同一套 ?tab= 语义，并能在 node:test 里直接断言。

export interface TabSection<Id extends string = string> {
  readonly id: Id;
  readonly label: string;
  readonly badge?: number;
}

export function isWorkbenchSection<Id extends string>(
  sections: readonly { readonly id: Id }[],
  value: string | null | undefined,
): value is Id {
  return Boolean(value && sections.some((s) => s.id === value));
}

/** 别名壳页（initialSection）固定分区；否则读 ?tab=，非法值回落默认分区。 */
export function resolveWorkbenchSection<Id extends string>({
  sections,
  initialSection,
  tab,
  defaultSection,
}: {
  sections: readonly { readonly id: Id }[];
  initialSection?: Id;
  tab?: string | null;
  defaultSection: Id;
}): Id {
  if (initialSection) return initialSection;
  return isWorkbenchSection(sections, tab) ? tab : defaultSection;
}

/** 切换分区后的相对 URL：默认分区删掉参数，其它参数（如 kind）原样保留。 */
export function buildWorkbenchUrl({
  href,
  section,
  defaultSection,
  param = "tab",
}: {
  href: string;
  section: string;
  defaultSection: string;
  param?: string;
}): string {
  const url = new URL(href);
  if (section === defaultSection) url.searchParams.delete(param);
  else url.searchParams.set(param, section);
  return `${url.pathname}${url.search}${url.hash}`;
}
