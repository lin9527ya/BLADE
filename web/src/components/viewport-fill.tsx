"use client";

import * as React from "react";

import { cn } from "@/lib/utils";

const useIsomorphicLayoutEffect = typeof window !== "undefined" ? React.useLayoutEffect : React.useEffect;

/**
 * 让面板撑满「从自身顶部到视口底部」的剩余高度（减 bottomGap）。
 * 取代各页零散的 h-[calc(100vh-Xrem)]：主 header / SafetyBanner / 标题换行变化时自动重算，
 * 不足 minHeight 时取 minHeight，页面自然滚动而不截断内容。
 */
export function ViewportFill({
  children,
  className,
  minHeight = 420,
  bottomGap = 24,
  style,
  ...rest
}: React.ComponentProps<"div"> & {
  minHeight?: number;
  bottomGap?: number;
}) {
  const ref = React.useRef<HTMLDivElement>(null);
  const [height, setHeight] = React.useState<number | null>(null);

  useIsomorphicLayoutEffect(() => {
    const el = ref.current;
    if (!el) return;
    const update = () => {
      const top = el.getBoundingClientRect().top + window.scrollY;
      const next = Math.max(minHeight, Math.round(window.innerHeight - top - bottomGap));
      setHeight((prev) => (prev === next ? prev : next));
    };
    update();
    window.addEventListener("resize", update);
    window.visualViewport?.addEventListener("resize", update);
    const observer = typeof ResizeObserver !== "undefined" ? new ResizeObserver(update) : null;
    observer?.observe(document.body);
    return () => {
      window.removeEventListener("resize", update);
      window.visualViewport?.removeEventListener("resize", update);
      observer?.disconnect();
    };
  }, [minHeight, bottomGap]);

  return (
    <div
      ref={ref}
      {...rest}
      style={height === null ? style : { ...style, height }}
      className={cn("flex min-h-0 flex-col", className)}
    >
      {children}
    </div>
  );
}
