"use client";

import * as React from "react";

import { BookOpenIcon, Loader2Icon } from "lucide-react";
import { toast } from "sonner";

import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
} from "@/components/ui/dialog";
import { api } from "@/lib/api";
import type { Finding } from "@/lib/types";

const BLOCKED_STATUSES = new Set(["false_positive", "retracted", "ruled_out", "duplicate"]);

/**
 * PromotePlaybookDialog：在发现详情页确认后，由服务端调用当前激活的大模型阅读
 * 这条漏洞的摘要/报告/证据与关联资产真实指纹，自动总结成打法卡并写入全局打法库。
 * 与 Agent 的 record_playbook 共用 UpsertPlaybookWithTerms 写入路径：同（指纹+手法）
 * 更新已有卡，写入前自动脱敏客户域名/IP/凭据等敏感信息。
 */
export function PromotePlaybookDialog({ finding }: { finding: Finding }) {
  const [open, setOpen] = React.useState(false);
  const [busy, setBusy] = React.useState(false);

  const fid = finding.finding_id ?? finding.id;
  const blocked = BLOCKED_STATUSES.has(finding.status);
  const title = finding.name || finding.vulnclass || `漏洞 #${fid}`;

  async function submit() {
    if (blocked) {
      toast.error("该发现当前为误报/已撤回/已排除/重复，不能沉淀为打法");
      return;
    }
    setBusy(true);
    try {
      const result = await api.promoteFindingPlaybook(fid);
      const verb = result.inserted ? "已沉淀为打法卡" : "已更新已有打法卡";
      toast.success(
        `${verb} #${result.playbook.id}：${result.playbook.title}${result.redacted ? "（来源敏感信息已自动脱敏）" : ""}`,
      );
      setOpen(false);
    } catch (e) {
      toast.error(`沉淀失败：${(e as Error).message}`);
    } finally {
      setBusy(false);
    }
  }

  return (
    <Dialog
      open={open}
      onOpenChange={(next) => {
        if (!busy) setOpen(next);
      }}
    >
      <DialogTrigger asChild>
        <Button
          size="sm"
          variant="outline"
          className="h-7 px-2 text-xs"
          title="由大模型总结这条漏洞并沉淀为全局打法库卡片（同指纹+手法会更新已有卡，来源自动脱敏）"
        >
          <BookOpenIcon className="size-3.5" />
          沉淀到打法库
        </Button>
      </DialogTrigger>
      <DialogContent className="max-w-lg">
        <DialogHeader>
          <DialogTitle>沉淀为打法卡</DialogTitle>
          <DialogDescription>
            将调用当前激活的大模型，阅读这条漏洞的摘要、报告、证据与关联资产的真实指纹，自动总结成可复用的打法卡并写入全局打法库。
          </DialogDescription>
        </DialogHeader>
        <div className="flex flex-col gap-3 text-sm">
          <div className="rounded-md border p-3">
            <p className="text-muted-foreground text-xs">当前漏洞</p>
            <p className="mt-1 font-medium">{title}</p>
            {finding.summary && <p className="text-muted-foreground mt-1 line-clamp-3 text-xs">{finding.summary}</p>}
          </div>
          <ul className="text-muted-foreground list-disc space-y-1 pl-5 text-xs">
            <li>大模型会总结标题、适用条件、完整步骤与可复现证据，并判断是完整打法还是过程技巧。</li>
            <li>同（指纹 + 手法）会更新已有卡片，不会重复创建；不会修改或废弃漏洞本身。</li>
            <li>客户域名/IP、Cookie、令牌等来源敏感信息会在写入前自动脱敏。</li>
            <li>需要消耗一次模型调用，通常需要几秒到几十秒，请保持页面打开等待结果。</li>
          </ul>
          {blocked && (
            <p className="rounded-md border border-amber-500/40 bg-amber-500/10 p-2 text-amber-700 text-xs dark:text-amber-400">
              当前发现状态为 {finding.status}（误报/已撤回/已排除/重复之一），不能沉淀为打法。
            </p>
          )}
        </div>
        <DialogFooter>
          <Button size="sm" variant="outline" disabled={busy} onClick={() => setOpen(false)}>
            取消
          </Button>
          <Button size="sm" disabled={busy || blocked} onClick={() => void submit()}>
            {busy ? (
              <>
                <Loader2Icon className="size-3.5 animate-spin" />
                大模型总结中…
              </>
            ) : (
              "确认沉淀"
            )}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
