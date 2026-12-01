"use client";

import * as React from "react";

import { CheckIcon, CopyIcon, FileDownIcon, FileTextIcon } from "lucide-react";
import { toast } from "sonner";

import { Markdown } from "@/components/markdown";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Tabs, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { api } from "@/lib/api";
import { copyText } from "@/lib/utils";

import { SrcReportPanel } from "./_components/src-report-panel";

export function ReportTab({ taskId }: { taskId: string }) {
  const [reportType, setReportType] = React.useState<"pentest" | "src">("pentest");
  const [srcOpenPulse, setSrcOpenPulse] = React.useState(0);
  const [report, setReport] = React.useState<string>("");
  const [loading, setLoading] = React.useState(true);
  const [error, setError] = React.useState("");
  const [copied, setCopied] = React.useState(false);
  const [downloading, setDownloading] = React.useState<"md" | "docx" | null>(null);

  const load = React.useCallback(
    (active: () => boolean = () => true) => {
      setLoading(true);
      setError("");
      // 报告前先归纳一次痕迹，保证自动扫描结果已落库；归纳失败不阻断报告。
      api
        .scanTaskFootprints(taskId)
        .catch(() => null)
        .then(() => api.report(taskId))
        .then((text) => {
          if (active()) setReport(text);
        })
        .catch((e) => {
          if (active()) {
            setReport("");
            setError(e instanceof Error ? e.message : "报告生成失败");
          }
        })
        .finally(() => {
          if (active()) setLoading(false);
        });
    },
    [taskId],
  );

  React.useEffect(() => {
    let active = true;
    load(() => active);
    return () => {
      active = false;
    };
  }, [load]);

  async function copy() {
    if (!report) return;
    const ok = await copyText(report);
    if (ok) {
      setCopied(true);
      toast.success("已复制 Markdown");
      setTimeout(() => setCopied(false), 1500);
    } else {
      toast.error("复制失败，请手动选择文本复制");
    }
  }

  async function download(format: "md" | "docx") {
    if (!report) return;
    setDownloading(format);
    try {
      await api.downloadReport(taskId, format);
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "下载失败");
    } finally {
      setDownloading(null);
    }
  }

  let content: React.ReactNode;
  if (loading) {
    content = (
      <div className="flex flex-col items-center justify-center gap-2 rounded-md border border-dashed py-16 text-muted-foreground text-sm">
        <FileTextIcon className="size-8 opacity-40" />
        加载中…
      </div>
    );
  } else if (report) {
    content = (
      <div className="max-h-[60vh] overflow-auto rounded-md border bg-muted/20 p-4">
        <Markdown text={report} />
      </div>
    );
  } else if (error) {
    content = (
      <div className="flex flex-col items-center justify-center gap-3 rounded-md border border-red-500/40 border-dashed py-16 text-sm">
        <FileTextIcon className="size-8 opacity-40" />
        <span className="text-muted-foreground">报告加载失败：{error}</span>
        <Button size="sm" variant="outline" onClick={() => load()}>
          重试
        </Button>
      </div>
    );
  } else {
    content = (
      <div className="flex flex-col items-center justify-center gap-2 rounded-md border border-dashed py-16 text-muted-foreground text-sm">
        <FileTextIcon className="size-8 opacity-40" />
        暂无报告
      </div>
    );
  }

  function switchReportType(next: string) {
    if (next === "src") {
      setReportType("src");
      setSrcOpenPulse((v) => v + 1);
      return;
    }
    setReportType("pentest");
  }

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <Tabs value={reportType} onValueChange={switchReportType}>
          <TabsList>
            <TabsTrigger value="pentest">渗透测试报告</TabsTrigger>
            <TabsTrigger value="src">SRC 报告</TabsTrigger>
          </TabsList>
        </Tabs>
      </div>

      {reportType === "pentest" ? (
        <Card>
          <CardHeader className="flex-row items-center justify-between">
            <CardTitle className="flex items-center gap-2 text-sm">
              <FileTextIcon className="size-4" /> 渗透测试报告（Markdown）
            </CardTitle>
            <div className="flex gap-2">
              {report && (
                <>
                  <Button size="sm" variant="outline" onClick={() => download("md")} disabled={downloading !== null}>
                    <FileDownIcon /> {downloading === "md" ? "下载中…" : "Markdown"}
                  </Button>
                  <Button size="sm" variant="outline" onClick={() => download("docx")} disabled={downloading !== null}>
                    <FileDownIcon /> {downloading === "docx" ? "下载中…" : "DOCX"}
                  </Button>
                  <Button size="sm" variant="outline" onClick={copy}>
                    {copied ? <CheckIcon /> : <CopyIcon />} 复制
                  </Button>
                </>
              )}
            </div>
          </CardHeader>
          <CardContent>{content}</CardContent>
        </Card>
      ) : (
        <SrcReportPanel taskId={taskId} openPulse={srcOpenPulse} />
      )}
    </div>
  );
}
