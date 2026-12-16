"use client";

import ReactMarkdown, { type Components } from "react-markdown";
import remarkGfm from "remark-gfm";

import { markdownImagePolicy } from "@/lib/markdown-url";

// Tailwind-styled element overrides (no typography plugin in this project, so we
// style each element). `node` is stripped — it's not a valid DOM attribute.
const components: Components = {
  // 标题保留原生 h1–h4 语义（读屏与文档大纲按标题导航）：此前渲染成 div，
  // 视觉没问题但层级在无障碍树里完全丢失。行高/间距与旧样式对齐。
  h1: ({ node, ...p }) => <h1 className="mt-2.5 font-semibold text-base" {...p} />,
  h2: ({ node, ...p }) => <h2 className="mt-2 font-semibold text-sm" {...p} />,
  h3: ({ node, ...p }) => <h3 className="mt-1.5 font-medium text-foreground/90 text-sm" {...p} />,
  h4: ({ node, ...p }) => <h4 className="mt-1.5 font-medium text-foreground/90 text-sm" {...p} />,
  h5: ({ node, ...p }) => <h5 className="mt-1.5 font-medium text-foreground/90 text-sm" {...p} />,
  h6: ({ node, ...p }) => <h6 className="mt-1.5 font-medium text-foreground/90 text-sm" {...p} />,
  p: ({ node, ...p }) => <p className="leading-relaxed" {...p} />,
  ul: ({ node, ...p }) => <ul className="my-1 list-disc space-y-0.5 pl-5" {...p} />,
  ol: ({ node, ...p }) => <ol className="my-1 list-decimal space-y-0.5 pl-5" {...p} />,
  strong: ({ node, ...p }) => <strong className="font-semibold" {...p} />,
  a: ({ node, ...p }) => (
    <a className="text-primary underline underline-offset-2" target="_blank" rel="noopener noreferrer" {...p} />
  ),
  // 目标内容里的远程图片默认不自动加载（防蜜罐回连信标暴露操作台 IP/确认有人在看）。
  img: ({ node, alt, src, title }) => {
    const d = markdownImagePolicy(typeof src === "string" ? src : "");
    if (d.kind === "load") {
      return (
        <img
          alt={alt ?? ""}
          src={d.src}
          title={title}
          referrerPolicy="no-referrer"
          loading="lazy"
          className="my-2 max-h-[560px] w-auto max-w-full rounded-md border bg-background object-contain shadow-xs"
        />
      );
    }
    if (d.kind === "external") {
      return (
        <a
          href={d.src}
          target="_blank"
          rel="noopener noreferrer"
          referrerPolicy="no-referrer"
          className="my-1 inline-flex items-center gap-1 rounded border border-dashed px-1.5 py-0.5 text-muted-foreground text-xs underline-offset-2 hover:underline"
          title={d.src}
        >
          外部图片（不自动加载）{alt ? `：${alt}` : ""}
        </a>
      );
    }
    return <span className="text-muted-foreground text-xs">[已阻止不安全的图片地址]</span>;
  },
  hr: () => <hr className="my-2 border-border" />,
  blockquote: ({ node, ...p }) => (
    <blockquote className="my-1 border-border border-l-2 pl-2.5 text-muted-foreground" {...p} />
  ),
  pre: ({ node, ...p }) => (
    <pre className="my-1.5 overflow-auto rounded-md bg-muted/70 p-2.5 text-xs leading-relaxed" {...p} />
  ),
  code: ({ node, className, children, ...rest }) => {
    const block = /language-/.test(className || "");
    return block ? (
      <code className={`font-mono text-xs${className || ""}`} {...rest}>
        {children}
      </code>
    ) : (
      <code className="break-all rounded bg-muted px-1 py-0.5 font-mono text-[0.85em]" {...rest}>
        {children}
      </code>
    );
  },
  table: ({ node, ...p }) => (
    <div className="my-1.5 overflow-x-auto">
      <table className="w-full border-collapse text-xs" {...p} />
    </div>
  ),
  th: ({ node, ...p }) => <th className="border border-border bg-muted/60 px-2 py-1 text-left font-medium" {...p} />,
  td: ({ node, ...p }) => <td className="border border-border px-2 py-1 align-top" {...p} />,
};

export function Markdown({ text }: { text: string }) {
  return (
    <div className="min-w-0 space-y-1.5 text-sm [&>*:first-child]:mt-0">
      <ReactMarkdown remarkPlugins={[remarkGfm]} components={components}>
        {text}
      </ReactMarkdown>
    </div>
  );
}
