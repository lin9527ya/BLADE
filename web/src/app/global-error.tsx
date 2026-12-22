"use client";

import * as React from "react";

export default function GlobalError({ error, reset }: { error: Error & { digest?: string }; reset: () => void }) {
  return (
    <html lang="zh-CN">
      <body className="flex min-h-screen items-center justify-center bg-background p-6 text-foreground">
        <div className="w-full max-w-lg space-y-4 rounded-xl border bg-card p-6 shadow-sm">
          <div className="space-y-1">
            <h1 className="font-semibold text-lg">界面渲染出现意外异常</h1>
            <p className="text-muted-foreground text-sm">
              页面未能完成渲染，但后端任务仍在正常运行。你可以点击重试或刷新浏览器恢复。
            </p>
          </div>
          {error?.message && (
            <pre className="max-h-40 overflow-auto whitespace-pre-wrap break-all rounded-md border bg-muted/40 p-3 font-mono text-xs">
              {error.message}
              {error.digest ? `\ndigest: ${error.digest}` : ""}
            </pre>
          )}
          <div className="flex flex-wrap gap-2">
            <button
              type="button"
              onClick={() => reset()}
              className="inline-flex h-9 items-center justify-center rounded-md bg-primary px-4 font-medium text-primary-foreground text-sm hover:bg-primary/90"
            >
              重试渲染
            </button>
            <button
              type="button"
              onClick={() => {
                window.location.href = "/dashboard";
              }}
              className="inline-flex h-9 items-center justify-center rounded-md border bg-background px-4 font-medium text-sm hover:bg-accent"
            >
              返回仪表盘
            </button>
          </div>
        </div>
      </body>
    </html>
  );
}
