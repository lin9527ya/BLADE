"use client";

import * as React from "react";

import { BookOpenIcon } from "lucide-react";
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
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { NativeSelect, NativeSelectOption } from "@/components/ui/native-select";
import { Textarea } from "@/components/ui/textarea";
import { api } from "@/lib/api";
import type { Finding, FindingPlaybookDraft, PlaybookFingerprint } from "@/lib/types";

const BLOCKED_STATUSES = new Set(["false_positive", "retracted", "ruled_out", "duplicate"]);

type FormState = {
  title: string;
  summary: string;
  steps: string;
  evidence: string;
  confidence: string;
  cardKind: string;
  barriers: string;
  techniqueKey: string;
  technologies: string;
  favicon: string;
  serviceName: string;
  port: string;
  pageTitle: string;
};

function splitList(raw: string): string[] {
  return raw
    .split(/[,，\n]/)
    .map((s) => s.trim())
    .filter(Boolean);
}

function formFromFinding(finding: Finding): FormState {
  return {
    title: finding.name || finding.vulnclass || "",
    summary: finding.summary || "",
    steps: finding.report || finding.evidence || "",
    evidence: finding.evidence || "",
    confidence: finding.confidence || "high",
    cardKind: "exploit",
    barriers: "",
    techniqueKey: "",
    technologies: "",
    favicon: "",
    serviceName: "",
    port: "",
    pageTitle: "",
  };
}

function formFromDraft(d: FindingPlaybookDraft, finding: Finding): FormState {
  const fp = d.fingerprint ?? {};
  return {
    title: d.title || finding.name || finding.vulnclass || "",
    summary: d.summary || "",
    steps: d.steps || "",
    evidence: d.evidence || "",
    confidence: d.confidence || "high",
    cardKind: d.card_kind || "exploit",
    barriers: (d.barriers ?? []).join(", "),
    techniqueKey: d.technique_key || "",
    technologies: (fp.technologies ?? []).join(", "),
    favicon: fp.favicon_mmh3 ?? "",
    serviceName: fp.service_name ?? "",
    port: fp.port ? String(fp.port) : "",
    pageTitle: fp.page_title ?? "",
  };
}

/**
 * PromotePlaybookDialog：在发现详情页把一条漏洞手工沉淀为全局打法库卡片。
 * 与 Agent 的 record_playbook 共用 UpsertPlaybookWithTerms 写入路径：同（指纹+手法）
 * 更新已有卡片，写入前自动脱敏客户域名/IP/凭据等来源信息。
 */
export function PromotePlaybookDialog({ finding }: { finding: Finding }) {
  const [open, setOpen] = React.useState(false);
  const [loading, setLoading] = React.useState(false);
  const [loadError, setLoadError] = React.useState("");
  const [busy, setBusy] = React.useState(false);
  const [form, setForm] = React.useState<FormState>(() => formFromFinding(finding));

  const fid = finding.finding_id ?? finding.id;
  const blocked = BLOCKED_STATUSES.has(finding.status);
  const hasAssets = (finding.assets?.length ?? 0) > 0;
  // 只按「打开」触发草稿拉取；详情页刷新 finding 对象时不能把正在编辑的表单冲掉。
  const findingRef = React.useRef(finding);
  findingRef.current = finding;

  React.useEffect(() => {
    if (!open) return;
    let alive = true;
    const current = findingRef.current;
    setLoading(true);
    setLoadError("");
    setForm(formFromFinding(current));
    void api
      .findingPlaybookDraft(fid)
      .then((d) => {
        if (alive) setForm(formFromDraft(d, current));
      })
      .catch((e) => {
        if (alive) setLoadError((e as Error).message);
      })
      .finally(() => {
        if (alive) setLoading(false);
      });
    return () => {
      alive = false;
    };
  }, [open, fid]);

  function setField<K extends keyof FormState>(key: K, value: FormState[K]) {
    setForm((prev) => ({ ...prev, [key]: value }));
  }

  async function submit() {
    if (blocked) {
      toast.error("该发现当前为误报/已撤回/已排除/重复，不能沉淀为打法");
      return;
    }
    if (!form.title.trim()) {
      toast.error("标题必填");
      return;
    }
    if (!form.steps.trim()) {
      toast.error("步骤必填：要能换一个同指纹目标照着做");
      return;
    }
    if (!form.evidence.trim()) {
      toast.error("证据必填：写出证明真实可复现的命令、请求与关键回显");
      return;
    }
    const barriers = splitList(form.barriers);
    if (form.cardKind === "technique" && barriers.length === 0) {
      toast.error("技巧卡至少填一个障碍标签（waf/cdn/captcha/rate_limit/auth/tls/other）");
      return;
    }
    let portNum: number | undefined;
    if (form.port.trim()) {
      const n = Number(form.port.trim());
      if (!Number.isInteger(n) || n <= 0 || n > 65535) {
        toast.error("端口必须是 1-65535 的整数");
        return;
      }
      portNum = n;
    }
    const fingerprint: PlaybookFingerprint = {
      technologies: splitList(form.technologies),
      favicon_mmh3: form.favicon.trim(),
      service_name: form.serviceName.trim(),
      port: portNum,
      page_title: form.pageTitle.trim(),
    };
    if (!fingerprint.technologies?.length && !fingerprint.favicon_mmh3 && !fingerprint.service_name && !hasAssets) {
      toast.error("指纹至少填写技术栈、favicon 或服务名之一");
      return;
    }
    setBusy(true);
    try {
      const result = await api.promoteFindingPlaybook(fid, {
        title: form.title.trim(),
        summary: form.summary.trim(),
        steps: form.steps.trim(),
        evidence: form.evidence.trim(),
        confidence: form.confidence,
        card_kind: form.cardKind,
        barriers,
        technique_key: form.techniqueKey.trim(),
        fingerprint,
      });
      const verb = result.inserted ? "已沉淀为打法卡" : "已更新已有打法卡";
      toast.success(`${verb} #${result.playbook.id}${result.redacted ? "（来源敏感信息已自动脱敏）" : ""}`);
      setOpen(false);
    } catch (e) {
      toast.error(`沉淀失败：${(e as Error).message}`);
    } finally {
      setBusy(false);
    }
  }

  return (
    <Dialog open={open} onOpenChange={setOpen}>
      <DialogTrigger asChild>
        <Button
          size="sm"
          variant="outline"
          className="h-7 px-2 text-xs"
          title="把这条漏洞手工沉淀为全局打法库卡片（同指纹+手法会更新已有卡，来源自动脱敏）"
        >
          <BookOpenIcon className="size-3.5" />
          沉淀到打法库
        </Button>
      </DialogTrigger>
      <DialogContent className="max-w-2xl max-h-[88vh] overflow-y-auto">
        <DialogHeader>
          <DialogTitle>沉淀为打法卡</DialogTitle>
          <DialogDescription>
            把这条漏洞沉淀到全局指纹打法库。仅建议沉淀已确认、可复现的方法；同（指纹 + 手法）会更新已有卡而不是重复创建，写入前自动脱敏客户域名/IP/凭据等敏感信息。
          </DialogDescription>
        </DialogHeader>
        {loading && <p className="text-muted-foreground text-xs">正在读取漏洞与绑定资产指纹…</p>}
        {loadError && (
          <p className="rounded-md border border-destructive/40 bg-destructive/10 p-2 text-destructive text-xs">
            读取草稿失败：{loadError}。仍可手工填写后尝试提交。
          </p>
        )}
        {blocked && (
          <p className="rounded-md border border-amber-500/40 bg-amber-500/10 p-2 text-amber-700 text-xs dark:text-amber-400">
            当前发现状态为 {finding.status}（误报/已撤回/已排除/重复之一），不能沉淀为打法。
          </p>
        )}
        <div className="flex flex-col gap-3">
          {hasAssets && (
            <p className="text-muted-foreground text-xs">
              已关联资产：{finding.assets?.map((a) => a.label).join("、")}。打开时会把资产上的技术栈/favicon/服务端口预填进指纹；保存时以本表单为准，指纹留空则回退资产指纹。
            </p>
          )}
          <div className="grid gap-2">
            <Label htmlFor="pb-title">打法名（一句话）</Label>
            <Input id="pb-title" value={form.title} onChange={(e) => setField("title", e.target.value)} disabled={busy} />
          </div>
          <div className="grid gap-2">
            <Label htmlFor="pb-summary">一行摘要（适用条件 + 效果）</Label>
            <Input id="pb-summary" value={form.summary} onChange={(e) => setField("summary", e.target.value)} disabled={busy} />
          </div>
          <div className="grid gap-3 sm:grid-cols-2">
            <div className="grid gap-2">
              <Label htmlFor="pb-kind">卡片类型</Label>
              <NativeSelect id="pb-kind" value={form.cardKind} onChange={(e) => setField("cardKind", e.target.value)}>
                <NativeSelectOption value="exploit">完整打法（exploit）</NativeSelectOption>
                <NativeSelectOption value="technique">过程技巧（technique）</NativeSelectOption>
              </NativeSelect>
            </div>
            <div className="grid gap-2">
              <Label htmlFor="pb-conf">置信度</Label>
              <NativeSelect id="pb-conf" value={form.confidence} onChange={(e) => setField("confidence", e.target.value)}>
                <NativeSelectOption value="high">高（可复现）</NativeSelectOption>
                <NativeSelectOption value="medium">中</NativeSelectOption>
                <NativeSelectOption value="low">低</NativeSelectOption>
              </NativeSelect>
            </div>
          </div>
          {form.cardKind === "technique" && (
            <div className="grid gap-2">
              <Label htmlFor="pb-barriers">障碍标签（逗号分隔，技巧卡必填）</Label>
              <Input
                id="pb-barriers"
                placeholder="waf, cdn, captcha, rate_limit, auth, tls, other"
                value={form.barriers}
                onChange={(e) => setField("barriers", e.target.value)}
                disabled={busy}
              />
            </div>
          )}
          <div className="grid gap-2">
            <Label htmlFor="pb-tech-key">手法 key（可选，留空由标题归一，用于去重）</Label>
            <Input
              id="pb-tech-key"
              placeholder="如 shiro-rememberme-deser / cloudflare-encoding-bypass"
              value={form.techniqueKey}
              onChange={(e) => setField("techniqueKey", e.target.value)}
              disabled={busy}
            />
          </div>
          <div className="rounded-md border p-3">
            <p className="mb-2 font-medium text-xs">目标指纹</p>
            <div className="grid gap-3 sm:grid-cols-2">
              <div className="grid gap-2">
                <Label htmlFor="pb-tech">技术栈（逗号分隔）</Label>
                <Input
                  id="pb-tech"
                  placeholder="wordpress, php"
                  value={form.technologies}
                  onChange={(e) => setField("technologies", e.target.value)}
                  disabled={busy}
                />
              </div>
              <div className="grid gap-2">
                <Label htmlFor="pb-favicon">favicon MMH3</Label>
                <Input
                  id="pb-favicon"
                  value={form.favicon}
                  onChange={(e) => setField("favicon", e.target.value)}
                  disabled={busy}
                />
              </div>
              <div className="grid gap-2">
                <Label htmlFor="pb-service">服务名</Label>
                <Input
                  id="pb-service"
                  placeholder="http / https / ssh"
                  value={form.serviceName}
                  onChange={(e) => setField("serviceName", e.target.value)}
                  disabled={busy}
                />
              </div>
              <div className="grid gap-2">
                <Label htmlFor="pb-port">端口</Label>
                <Input
                  id="pb-port"
                  inputMode="numeric"
                  value={form.port}
                  onChange={(e) => setField("port", e.target.value)}
                  disabled={busy}
                />
              </div>
              <div className="grid gap-2 sm:col-span-2">
                <Label htmlFor="pb-page-title">页面标题（弱信号）</Label>
                <Input
                  id="pb-page-title"
                  value={form.pageTitle}
                  onChange={(e) => setField("pageTitle", e.target.value)}
                  disabled={busy}
                />
              </div>
            </div>
            <p className="mt-2 text-muted-foreground text-xs">
              指纹至少需要技术栈、favicon、服务名之一；表单留空时保存会回退使用绑定资产上的真实指纹。
            </p>
          </div>
          <div className="grid gap-2">
            <Label htmlFor="pb-steps">完整步骤（Markdown，必填）</Label>
            <Textarea
              id="pb-steps"
              rows={7}
              placeholder="识别线索/障碍 → 验证 → 利用/绕过 → 落地/结果 → 坑与失败分支"
              value={form.steps}
              onChange={(e) => setField("steps", e.target.value)}
              disabled={busy}
            />
          </div>
          <div className="grid gap-2">
            <Label htmlFor="pb-evidence">原始证据（必填，写关键请求/命令与回显）</Label>
            <Textarea
              id="pb-evidence"
              rows={4}
              value={form.evidence}
              onChange={(e) => setField("evidence", e.target.value)}
              disabled={busy}
            />
          </div>
        </div>
        <DialogFooter>
          <Button size="sm" disabled={busy || loading || blocked} onClick={() => void submit()}>
            {busy ? "沉淀中…" : "沉淀到打法库"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
