"use client";

import * as React from "react";

import {
  CheckCircle2Icon,
  DownloadIcon,
  ExternalLinkIcon,
  RefreshCwIcon,
  RotateCcwIcon,
  TriangleAlertIcon,
} from "lucide-react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Progress } from "@/components/ui/progress";
import { api, sseUrl } from "@/lib/api";
import { abortableDelay, HttpError } from "@/lib/request-lifecycle";
import type { UpdateCheck, UpdateProgress } from "@/lib/types";
import { waitForVersion } from "@/lib/update-recovery";

/** 等待新版本上线的最长时间。一次升级要经过三次进程启动（暂存 → 换装 → 新版），
 *  每次都是秒级，三分钟足够覆盖慢磁盘和 Docker 容器重建。 */
const RESTART_TIMEOUT_MS = 180_000;

// 更新日志入口默认隐藏：把项目交给他人使用时，避免 release 链接暴露项目地址。
// 后端 server/update.go 的 exposeUpdateSource 同步关闭时会连 API 字段一起省略；
// 需要恢复时两处一起打开。
const SHOW_UPDATE_CHANGELOG = false;

function humanSize(n?: number): string {
  if (!n || n <= 0) return "";
  const units = ["B", "KB", "MB", "GB"];
  let v = n;
  let i = 0;
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024;
    i++;
  }
  return `${v.toFixed(i === 0 ? 0 : 1)} ${units[i]}`;
}

const pendingKey = "blade.pending-update";
function rememberUpdate(from: string, target?: string) {
  try {
    if (target) sessionStorage.setItem(pendingKey, JSON.stringify({ from, target }));
    else sessionStorage.removeItem(pendingKey);
  } catch {
    /* Optional browser storage. */
  }
}
function pendingUpdate(): { from: string; target: string } | null {
  try {
    const p = JSON.parse(sessionStorage.getItem(pendingKey) ?? "null");
    return p && typeof p.from === "string" && typeof p.target === "string" ? p : null;
  } catch {
    return null;
  }
}

export function UpdateCard() {
  const [info, setInfo] = React.useState<UpdateCheck | null>(null);
  const [checking, setChecking] = React.useState(true);
  const [progress, setProgress] = React.useState<UpdateProgress | null>(null);
  // 与 progress 分开：暂存完成后进程就没了，SSE 会断，此时要切到轮询 /api/health。
  const [restarting, setRestarting] = React.useState(false);
  const [busy, setBusy] = React.useState(false);
  const streamRef = React.useRef<EventSource | null>(null);
  const restartRef = React.useRef<AbortController | null>(null);
  React.useEffect(
    () => () => {
      streamRef.current?.close();
      restartRef.current?.abort();
      streamRef.current = null;
    },
    [],
  );
  // 释放源是私有仓库：release 接口要 GitHub token。**只存不回显**——这里只显示是否已配，
  // 输入框留空 = 不改；点保存才提交（值不回填，所以"已配置"不等于能把旧值读出来）。
  const [tokenSet, setTokenSet] = React.useState(false);
  const [token, setToken] = React.useState("");
  const [savingToken, setSavingToken] = React.useState(false);
  React.useEffect(() => {
    api
      .settings()
      .then((s) => setTokenSet(!!s.update_token_set))
      .catch(() => {});
  }, []);
  async function saveToken() {
    if (!token.trim()) {
      toast.error("先填入 token（留空不提交）");
      return;
    }
    setSavingToken(true);
    try {
      await api.setSettings({ update_github_token: token.trim() });
      setToken("");
      setTokenSet(true);
      toast.success("已保存更新用的 GitHub token（立即生效）");
    } catch (e) {
      toast.error(`保存失败：${(e as Error).message}`);
    } finally {
      setSavingToken(false);
    }
  }

  // quiet 同时决定要不要绕过后端缓存：进页面时的自动检查用缓存（顶栏刚查过），
  // 用户手动点「检查更新」则强制回源，否则刚发布的版本要等缓存过期才看得到。
  const check = React.useCallback((quiet = false) => {
    setChecking(true);
    api
      .checkUpdate(!quiet)
      .then((r) => {
        setInfo(r);
        if (!quiet) {
          if (r.error) toast.error(`检查更新失败：${r.error}`);
          else if (r.has_update) toast.success(`发现新版本 ${r.latest}`);
          else if (r.comparable) toast.success("当前已是最新版本");
        }
      })
      .catch((e) => {
        if (!quiet) toast.error(`检查更新失败：${(e as Error).message}`);
      })
      .finally(() => setChecking(false));
  }, []);

  React.useEffect(() => {
    check(true);
  }, [check]);

  // health 只报告就绪；版本身份必须来自需认证的 system/info。
  // 换装期间旧进程会短暂重新起来一次，连得上不等于升级成功。
  const waitForNewVersion = React.useCallback(async (fromVersion: string, target?: string) => {
    restartRef.current?.abort();
    const controller = new AbortController();
    restartRef.current = controller;
    rememberUpdate(fromVersion, target);
    setRestarting(true);
    try {
      const version = await waitForVersion({
        from: fromVersion,
        target,
        signal: controller.signal,
        timeoutMs: RESTART_TIMEOUT_MS,
        wait: abortableDelay,
        terminalError: (error) => error instanceof HttpError && (error.status === 401 || error.status === 403),
        probe: async (signal) => {
          const init = { cache: "no-store" as const, signal };
          if (!(await api.health(init)).ok) return null;
          return (await api.systemInfo(init)).version;
        },
      });
      if (controller.signal.aborted) return;
      rememberUpdate("");
      toast.success(`已切换到 ${version}，正在重新加载页面`);
      await abortableDelay(800, controller.signal);
      window.location.reload();
    } catch (error) {
      if (!controller.signal.aborted) rememberUpdate("");
      if (!controller.signal.aborted) toast.error(error instanceof Error ? error.message : "等待服务重启失败");
    } finally {
      if (!controller.signal.aborted) {
        restartRef.current = null;
        setRestarting(false);
        setBusy(false);
      }
    }
  }, []);

  // 订阅更新进度。SSE 不走 Next 的 /api 重写（那层会缓冲，事件推不出来）。
  const openStream = React.useCallback(
    (fromVersion: string, target?: string) => {
      streamRef.current?.close();
      const es = new EventSource(sseUrl("/api/update/stream"));
      streamRef.current = es;
      es.onmessage = (ev) => {
        let p: UpdateProgress;
        try {
          p = JSON.parse(ev.data) as UpdateProgress;
        } catch {
          return;
        }
        if (streamRef.current !== es) return;
        if (p.phase !== "idle" && p.phase !== "failed") rememberUpdate(fromVersion, p.version || target);
        setProgress(p);
        if (p.phase === "failed") {
          rememberUpdate("");
          es.close();
          streamRef.current = null;
          setBusy(false);
          toast.error(`更新失败：${p.error || p.message}`);
          return;
        }
        if (p.phase === "staged") {
          es.close();
          streamRef.current = null;
          void waitForNewVersion(fromVersion, p.version || target);
        }
      };
      return es;
    },
    [waitForNewVersion],
  );

  React.useEffect(() => {
    let active = true;
    let checking = false;
    const poll = async () => {
      if (checking || (restartRef.current && !restartRef.current.signal.aborted)) return;
      checking = true;
      try {
        const local = await api.updateStatus();
        if (!active) return;
        if (local.progress.phase === "staged") {
          setBusy(true);
          setProgress(local.progress);
          void waitForNewVersion(local.current, local.progress.version);
          return;
        }
        if (local.running) {
          setBusy(true);
          setProgress(local.progress);
          rememberUpdate(local.current, local.progress.version);
          if (!streamRef.current) openStream(local.current, local.progress.version);
        } else if (local.progress.phase === "failed") {
          rememberUpdate("");
          streamRef.current?.close();
          streamRef.current = null;
          setProgress(local.progress);
          setBusy(false);
        } else {
          const pending = pendingUpdate();
          if (pending) {
            streamRef.current?.close();
            streamRef.current = null;
            void waitForNewVersion(pending.from, pending.target);
          }
        }
      } catch {
        /* Service may be restarting. */
      } finally {
        checking = false;
      }
    };
    void poll();
    const timer = setInterval(() => {
      if (!document.hidden) void poll();
    }, 3000);
    return () => {
      active = false;
      clearInterval(timer);
    };
  }, [openStream, waitForNewVersion]);

  const doUpdate = () => {
    if (!info) return;
    const from = info.current;
    const ok = window.confirm(
      `确定更新到 ${info.latest}？\n\n` +
        "更新会重启程序，正在运行的任务会被中断。\n" +
        (info.mode === "docker"
          ? "\n注意：容器内更新会写入持久化运行卷（blade_runtime），同镜像重建容器仍保留；" +
            "但不会更新镜像里的 playwright / nmap 等工具链，拉取或重建新镜像后会以镜像内版本为准。" +
            "若新版本依赖新工具，请改用 docker compose pull blade && docker compose up -d --no-build。"
          : ""),
    );
    if (!ok) return;

    setBusy(true);
    setProgress({ phase: "downloading", percent: 0, message: "准备中…" });
    const es = openStream(from, info.latest);
    api
      .applyUpdate()
      .then((r) => rememberUpdate(from, r.target))
      .catch(async (e) => {
        if (e?.status === 409) {
          const local = await api.updateStatus().catch(() => null);
          if (local?.running || local?.progress.phase === "staged") {
            setProgress(local.progress);
            return;
          }
        }
        es.close();
        streamRef.current = null;
        setBusy(false);
        setProgress(null);
        toast.error(`启动更新失败：${(e as Error).message}`);
      });
  };

  const doRollback = () => {
    if (!info) return;
    if (
      !window.confirm(
        "回滚到上一版本？\n\n程序会重启，正在运行的任务会被中断。\n注意：数据库结构不会回退，旧版本可能无法识别新版写入的数据。",
      )
    )
      return;
    const from = info.current;
    setBusy(true);
    api
      .rollbackUpdate()
      .then(() => {
        toast.success("已切换到上一版本，正在重启…");
        void waitForNewVersion(from);
      })
      .catch((e) => {
        setBusy(false);
        toast.error(`回滚失败：${(e as Error).message}`);
      });
  };

  const phase = progress?.phase;
  const showProgress = busy || restarting;
  // 只有下载阶段拿得到真实百分比（按 Content-Length 算）。校验/解压/等待重启都是
  // 时长不可知的阶段，进度条填满并加个脉冲动画表示"在忙但说不准还要多久"。
  const downloading = !restarting && phase === "downloading";
  const pct = downloading ? Math.max(progress?.percent ?? 0, 0) : 100;

  return (
    // 设置页是多列瀑布流布局，卡片自己负责行间距并禁止跨列断开（见 page.tsx 的注释）。
    <Card className="mb-4 break-inside-avoid md:mb-6">
      <CardHeader>
        <CardTitle className="flex items-center gap-2 text-base">
          <DownloadIcon className="size-4" />
          版本与更新
        </CardTitle>
        <CardDescription>从 GitHub 检查并安装新版本。更新会重启程序，正在运行的任务会被中断。</CardDescription>
      </CardHeader>
      <CardContent className="space-y-4">
        <div className="flex flex-wrap items-center gap-2 text-sm">
          <span className="text-muted-foreground">当前版本</span>
          <Badge variant="secondary" className="font-mono">
            {info?.current ?? "…"}
          </Badge>
          {info && (
            <>
              <Badge variant="outline" className="font-mono">
                {info.os}/{info.arch}
              </Badge>
              <Badge variant="outline">{info.mode === "docker" ? "Docker" : "独立程序"}</Badge>
            </>
          )}
          {info?.latest && (
            <>
              <span className="text-muted-foreground">最新版本</span>
              <Badge variant={info.has_update ? "default" : "secondary"} className="font-mono">
                {info.latest}
              </Badge>
            </>
          )}
          {SHOW_UPDATE_CHANGELOG && info?.html_url && (
            <a
              href={info.html_url}
              target="_blank"
              rel="noreferrer"
              className="inline-flex items-center gap-1 text-muted-foreground text-xs underline-offset-4 hover:underline"
            >
              更新日志 <ExternalLinkIcon className="size-3" />
            </a>
          )}
        </div>

        {info?.boot_notice && (
          <p className="flex items-start gap-2 rounded-md border border-amber-500/40 bg-amber-500/10 p-2 text-amber-700 text-xs dark:text-amber-400">
            <TriangleAlertIcon className="mt-0.5 size-3.5 shrink-0" />
            {info.boot_notice}
          </p>
        )}

        {info?.error && (
          <p className="flex items-start gap-2 rounded-md border border-destructive/40 bg-destructive/10 p-2 text-destructive text-xs">
            <TriangleAlertIcon className="mt-0.5 size-3.5 shrink-0" />
            无法连接 GitHub：{info.error}
            {"　"}可在设置页的「网络与代理」里配置全局代理后重试。
          </p>
        )}

        {info && !info.comparable && info.reason && <p className="text-muted-foreground text-xs">{info.reason}</p>}

        {info?.has_update && info.asset_available === false && (
          <p className="flex items-start gap-2 rounded-md border border-destructive/40 bg-destructive/10 p-2 text-destructive text-xs">
            <TriangleAlertIcon className="mt-0.5 size-3.5 shrink-0" />
            {info.latest} 没有提供 {info.os}/{info.arch} 的发布包（缺少 {info.asset}），无法自动更新。
          </p>
        )}

        {info?.has_update && info.asset_available !== false && (
          <p className="text-muted-foreground text-xs">
            将下载 <span className="font-mono">{info.asset}</span>
            {info.size ? `（${humanSize(info.size)}）` : ""}，校验 SHA256 并冒烟测试后才会替换，失败自动保留当前版本。
          </p>
        )}

        {info && !info.has_update && info.comparable && !info.error && (
          <p className="flex items-center gap-2 text-muted-foreground text-xs">
            <CheckCircle2Icon className="size-3.5 text-emerald-600" />
            当前已是最新版本。
          </p>
        )}

        {info?.mode === "docker" && info.has_update && (
          <p className="text-muted-foreground text-xs">
            Docker 下的更新会写入持久化运行卷（<span className="font-mono">blade_runtime</span>
            ），同镜像重建容器仍保留；但不会更新镜像里的 playwright / nmap
            等工具链，拉取或重建新镜像后会以镜像内版本为准。需要连镜像一起升级请执行
            <span className="font-mono"> docker compose pull blade &amp;&amp; docker compose up -d --no-build</span>。
          </p>
        )}

        {showProgress && (
          <div className="space-y-1.5">
            <Progress value={pct} className={downloading ? undefined : "animate-pulse"} />
            <p className="text-muted-foreground text-xs">
              {restarting ? "正在重启并应用新版本，请稍候（页面会自动刷新）…" : progress?.message}
            </p>
          </div>
        )}

        <div className="grid gap-2 border-t pt-3">
          <Label className="text-muted-foreground text-xs">
            发布源访问令牌（GitHub token{tokenSet ? "：已配置" : "：未配置"}）
          </Label>
          <div className="flex flex-wrap items-center gap-2">
            <Input
              type="password"
              className="h-8 max-w-72 font-mono text-xs"
              placeholder={tokenSet ? "已配置（留空即不改）" : "ghp_… / github_pat_…"}
              value={token}
              onChange={(e) => setToken(e.target.value)}
            />
            <Button variant="outline" size="sm" onClick={() => void saveToken()} disabled={savingToken}>
              {savingToken ? "保存中…" : "保存令牌"}
            </Button>
          </div>
          <p className="text-muted-foreground text-xs leading-relaxed">
            发布源是私有仓库时，GitHub 的 release 接口需要带令牌才读得到；令牌只存不回显、 只在 github.com 与
            api.github.com 上发送（下载重定向到对象存储时不会带上）。
          </p>
        </div>

        <div className="flex flex-wrap gap-2">
          <Button variant="outline" size="sm" onClick={() => check(false)} disabled={checking || busy || restarting}>
            <RefreshCwIcon className={checking ? "size-4 animate-spin" : "size-4"} />
            检查更新
          </Button>
          <Button
            size="sm"
            onClick={doUpdate}
            disabled={busy || restarting || !info?.has_update || info?.asset_available === false}
          >
            <DownloadIcon className="size-4" />
            {info?.has_update ? `更新到 ${info.latest}` : "立即更新"}
          </Button>
          {info?.has_backup && (
            <Button variant="ghost" size="sm" onClick={doRollback} disabled={busy || restarting}>
              <RotateCcwIcon className="size-4" />
              回滚到上一版本
            </Button>
          )}
        </div>

        <p className="text-muted-foreground text-xs">
          一键更新依赖守护脚本重启程序。请通过 <span className="font-mono">start.sh</span>（Windows 为
          <span className="font-mono"> start.bat</span>）启动 BLADE；直接运行 blade 本体时，程序退出后不会被自动拉起。
        </p>
      </CardContent>
    </Card>
  );
}
