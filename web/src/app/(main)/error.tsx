"use client";

import * as React from "react";

import Link from "next/link";

import { AlertTriangleIcon, CopyIcon, HomeIcon, RotateCcwIcon } from "lucide-react";
import { toast } from "sonner";

import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";

export default function MainError({ error, reset }: { error: Error & { digest?: string }; reset: () => void }) {
  const copyDiagnostic = () => {
    const text = [
      `URL: ${typeof window !== "undefined" ? window.location.href : ""}`,
      `Message: ${error?.message ?? "Unknown error"}`,
      error?.digest ? `Digest: ${error.digest}` : "",
      error?.stack ? `\nStack:\n${error.stack}` : "",
    ]
      .filter(Boolean)
      .join("\n");
    void navigator.clipboard
      ?.writeText(text)
      .then(() => toast.success("已复制错误诊断信息"))
      .catch(() => toast.error("复制失败"));
  };

  return (
    <div className="flex min-h-[60vh] items-center justify-center p-6">
      <Card className="w-full max-w-xl">
        <CardHeader>
          <CardTitle className="flex items-center gap-2 text-base text-destructive">
            <AlertTriangleIcon className="size-4" />
            页面渲染发生异常
          </CardTitle>
        </CardHeader>
        <CardContent className="space-y-4">
          <p className="text-muted-foreground text-sm">
            当前视图渲染失败（不会影响后台正在执行的渗透任务）。可以点击重试恢复，或复制诊断信息排障。
          </p>
          {error?.message && (
            <pre className="max-h-48 overflow-auto whitespace-pre-wrap break-all rounded-md border bg-muted/40 p-3 font-mono text-xs">
              {error.message}
              {error.digest ? `\ndigest: ${error.digest}` : ""}
            </pre>
          )}
          <div className="flex flex-wrap gap-2">
            <Button size="sm" onClick={() => reset()}>
              <RotateCcwIcon className="size-3.5" />
              重试
            </Button>
            <Button size="sm" variant="outline" asChild>
              <Link href="/dashboard">
                <HomeIcon className="size-3.5" />
                返回仪表盘
              </Link>
            </Button>
            <Button size="sm" variant="ghost" onClick={copyDiagnostic}>
              <CopyIcon className="size-3.5" />
              复制错误详情
            </Button>
          </div>
        </CardContent>
      </Card>
    </div>
  );
}
