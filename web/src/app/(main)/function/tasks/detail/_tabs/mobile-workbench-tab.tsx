"use client";

import * as React from "react";

import {
  CameraIcon,
  CheckCircle2Icon,
  DownloadIcon,
  FolderOpenIcon,
  KeyRoundIcon,
  PlayIcon,
  RefreshCwIcon,
  ShieldAlertIcon,
  SmartphoneIcon,
  SquareIcon,
  TerminalIcon,
  UploadIcon,
  WifiIcon,
  ZapIcon,
} from "lucide-react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { NativeSelect, NativeSelectOption } from "@/components/ui/native-select";
import { Textarea } from "@/components/ui/textarea";
import { usePolling } from "@/hooks/use-polling";
import { api } from "@/lib/api";
import {
  deviceCapabilitySummary,
  formatSampleBytes,
  sampleReceiptText,
  uiElementDisplayLabel,
} from "@/lib/mobile-utils";
import type {
  AppUploadItem,
  FridaScriptSpec,
  MobileActionTrace,
  MobileDevice,
  MobileInstalledPackage,
  MobileIPCFuzzReport,
  MobileIPCProbeResult,
  MobileLogcatAuditReport,
  MobileProvisionStep,
  MobileReportHistory,
  MobileSandboxEntry,
  MobileSnapshotInfo,
  MobileStorageAuditReport,
  MobileUICrawlResult,
  MobileUIElement,
  MobileVerifyCaptureResult,
  TaskMobileState,
} from "@/lib/types";

import { MobileChecks, MobileSourceReview } from "./_components/mobile-report-details";

function staticSeverityVariant(sev: string): "destructive" | "default" | "outline" {
  if (sev === "high") return "destructive";
  if (sev === "medium") return "default";
  return "outline";
}

function ipcKindForType(type: string): string {
  if (type === "provider") return "provider";
  if (type === "receiver") return "broadcast";
  if (type === "service") return "service";
  return "activity";
}

export function MobileWorkbenchTab({ taskId }: { taskId: string }) {
  const [state, setState] = React.useState<TaskMobileState | null>(null);
  const [devices, setDevices] = React.useState<MobileDevice[]>([]);
  const [adbWarn, setAdbWarn] = React.useState("");
  const [scripts, setScripts] = React.useState<FridaScriptSpec[]>([]);
  const [loading, setLoading] = React.useState(true);
  const [busy, setBusy] = React.useState("");

  // Upload APK/WXAPKG to existing task
  const [uploadPct, setUploadPct] = React.useState<number | null>(null);
  const [hintAppID, setHintAppID] = React.useState("");
  const sampleInputRef = React.useRef<HTMLInputElement>(null);

  // Device connect / bind form
  const [wifiEndpoint, setWifiEndpoint] = React.useState("");
  const [pairEndpoint, setPairEndpoint] = React.useState("");
  const [pairCode, setPairCode] = React.useState("");
  const [selectedSerial, setSelectedSerial] = React.useState("");

  // Candidate domain scope approval
  const [checkedDomains, setCheckedDomains] = React.useState<string[]>([]);

  // Frida hooks
  const [fridaMode, setFridaMode] = React.useState<"spawn" | "attach">("spawn");
  const [fridaModules, setFridaModules] = React.useState<string[]>(["ssl_unpinning", "crypto_monitor"]);
  const [fridaCustomJS, setFridaCustomJS] = React.useState("");
  const [rpcMethod, setRpcMethod] = React.useState("");
  const [rpcArgsText, setRpcArgsText] = React.useState("[]");
  const [rpcOutput, setRpcOutput] = React.useState("");

  // Screen & UI automation
  const [screenPng, setScreenPng] = React.useState("");
  const screenImgRef = React.useRef<HTMLImageElement>(null);
  const [uiElements, setUIElements] = React.useState<MobileUIElement[]>([]);
  const [uiInputText, setUIInputText] = React.useState("");
  const [deeplinkInput, setDeeplinkInput] = React.useState("");
  const [crawlResult, setCrawlResult] = React.useState<MobileUICrawlResult | null>(null);

  // IPC probe & fuzz results
  const [ipcResult, setIPCResult] = React.useState<MobileIPCProbeResult | null>(null);
  const [ipcFuzz, setIPCFuzz] = React.useState<MobileIPCFuzzReport | null>(null);

  // Sandbox browser, storage & logcat audits
  const [sampleChoice, setSampleChoice] = React.useState(""),
    [runChoice, setRunChoice] = React.useState(""),
    [reloadRuns, setReloadRuns] = React.useState(0);
  const [lastUpload, setLastUpload] = React.useState<AppUploadItem | null>(null);
  const [readResult, setReadResult] = React.useState<{ key: string; value?: MobileReportHistory; error?: string }>();
  const sample = (state?.app_sample_paths ?? []).includes(sampleChoice)
    ? sampleChoice
    : (state?.app_sample_paths?.[0] ?? "");
  const reportKey = JSON.stringify([taskId, sample, runChoice, reloadRuns, state?.manual_source_review]);
  React.useEffect(() => {
    if (!sample) return;
    const ctl = new AbortController();
    api
      .mobileReports(taskId, sample, runChoice, ctl.signal)
      .then((value) => {
        if (!ctl.signal.aborted) setReadResult({ key: reportKey, value });
      })
      .catch((e) => {
        if (!ctl.signal.aborted) setReadResult({ key: reportKey, error: e.message });
      });
    return () => ctl.abort();
  }, [taskId, sample, runChoice, reportKey]);
  const review = readResult?.key === reportKey ? readResult.value : undefined;
  const reportError = readResult?.key === reportKey ? readResult.error : undefined;
  const manualReview = !!state?.manual_source_review && !!review?.manual_source_review;
  const reviewNotice = manualReview
    ? "凭据明文保真已开启，可按来源文件手工核验。"
    : "当前会话仅显示脱敏摘要和来源位置。";
  const [accountLabel, setAccountLabel] = React.useState("user_a");
  const [sandboxPath, setSandboxPath] = React.useState("");
  const [sandboxEntries, setSandboxEntries] = React.useState<MobileSandboxEntry[]>([]);
  const [sandboxPreview, setSandboxPreview] = React.useState("");
  const [storageAudit, setStorageAudit] = React.useState<MobileStorageAuditReport | null>(null);
  const [logcatAudit, setLogcatAudit] = React.useState<MobileLogcatAuditReport | null>(null);

  // Snapshots, causal ActionTraces, and async HITL assists
  const [snapshots, setSnapshots] = React.useState<MobileSnapshotInfo[]>([]);
  const [snapshotName, setSnapshotName] = React.useState("auth_user_a");
  const [selectedSnapshot, setSelectedSnapshot] = React.useState("");
  const [actionTraces, setActionTraces] = React.useState<MobileActionTrace[]>([]);
  const [assistNote, setAssistNote] = React.useState("");

  // Device installed-package pull & one-click environment provisioning
  const [devicePackages, setDevicePackages] = React.useState<MobileInstalledPackage[]>([]);
  const [packageFilter, setPackageFilter] = React.useState("");
  const [selectedPullPkg, setSelectedPullPkg] = React.useState("");
  const [provisionSteps, setProvisionSteps] = React.useState<MobileProvisionStep[]>([]);
  const [verifyCapture, setVerifyCapture] = React.useState<MobileVerifyCaptureResult | null>(null);

  const refreshState = React.useCallback(async () => {
    try {
      const [st, devRes, sc, traceRes, snapRes] = await Promise.all([
        api.taskMobileState(taskId, true),
        api.mobileDevices().catch(() => ({
          devices: [] as MobileDevice[],
          adb_warning: "设备列表读取失败，设备状态未知",
          ios_warning: "",
        })),
        api.fridaScripts().catch(() => []),
        api.taskMobileActionTraces(taskId, 12).catch(() => ({ traces: [] as MobileActionTrace[] })),
        api.taskMobileSnapshots(taskId).catch(() => ({ mode: "", snapshots: [] as MobileSnapshotInfo[] })),
      ]);
      setState(st);
      setDevices(devRes.devices ?? []);
      setAdbWarn([devRes.adb_warning, devRes.ios_warning].filter(Boolean).join(" · "));
      setScripts(sc);
      setActionTraces(traceRes.traces ?? []);
      setSnapshots(snapRes.snapshots ?? []);
      if (snapRes.snapshots?.length) {
        const firstSnap = snapRes.snapshots[0].name;
        setSelectedSnapshot((prev) => prev || firstSnap);
      }
      if (st.mobile_device_id) {
        setSelectedSerial(st.mobile_device_id);
      } else if (devRes.devices?.length) {
        const firstSerial = devRes.devices[0].serial;
        setSelectedSerial((prev) => prev || firstSerial);
      }
      if (st.manifest?.candidate_domains?.length) {
        const existing = new Set(st.scope_hosts ?? []);
        setCheckedDomains(st.manifest.candidate_domains.filter((d) => !existing.has(d.toLowerCase())));
      }
    } catch (e) {
      toast.error(`加载移动端状态失败：${(e as Error).message}`);
    } finally {
      setLoading(false);
    }
  }, [taskId]);

  React.useEffect(() => {
    void refreshState();
  }, [refreshState]);

  usePolling(
    async (alive) => {
      const st = await api.taskMobileState(taskId, true);
      if (alive()) setState(st);
    },
    8000,
    [taskId],
  );

  async function runAction(label: string, fn: () => Promise<void>) {
    setBusy(label);
    try {
      await fn();
      await refreshState();
    } catch (e) {
      toast.error(`${label}失败：${(e as Error).message}`);
    } finally {
      setBusy("");
    }
  }

  async function handleSampleUpload(files: FileList | null) {
    const file = files?.[0];
    if (!file) return;
    setUploadPct(0);
    try {
      const res = await api.uploadAppPackage("task", taskId, file, (pct) => setUploadPct(pct), hintAppID);
      setLastUpload(res.primary);
      setSampleChoice(res.primary.sample_path);
      setRunChoice("");
      setReloadRuns((n) => n + 1);
      if (res.primary.registration === "failed" || res.primary.inspection !== "complete")
        toast.warning(sampleReceiptText(res.primary));
      else toast.success(sampleReceiptText(res.primary));
      await refreshState();
    } catch (e) {
      toast.error(`上传应用包失败：${(e as Error).message}`);
    } finally {
      setUploadPct(null);
      if (sampleInputRef.current) sampleInputRef.current.value = "";
    }
  }

  async function refreshScreen() {
    setBusy("截屏");
    try {
      const res = await api.taskMobileScreen(taskId);
      setScreenPng(res.png_base64);
      setUIElements(res.ui_tree?.elements ?? []);
    } catch (e) {
      toast.error(`读取设备屏幕失败：${(e as Error).message}`);
    } finally {
      setBusy("");
    }
  }

  async function handleImageTap(ev: React.MouseEvent<HTMLButtonElement>) {
    const img = screenImgRef.current;
    if (!img) return;
    const rect = img.getBoundingClientRect();
    if (rect.width <= 0 || rect.height <= 0) return;
    const x = Math.round(((ev.clientX - rect.left) / rect.width) * img.naturalWidth);
    const y = Math.round(((ev.clientY - rect.top) / rect.height) * img.naturalHeight);
    await runAction("点击坐标", async () => {
      await api.runTaskMobileUI(taskId, { action: "tap", x, y });
      toast.success(`已点击 (${x}, ${y})`);
    });
    void refreshScreen();
  }

  async function openSandbox(path: string) {
    setBusy("沙箱读取");
    try {
      const res = await api.taskMobileSandbox(taskId, path);
      setSandboxPath(res.path);
      setSandboxEntries(res.entries ?? []);
      setSandboxPreview(res.preview ?? "");
    } catch (e) {
      toast.error(`读取 Root 沙箱失败：${(e as Error).message}`);
    } finally {
      setBusy("");
    }
  }

  const activeAudit = review?.audit;
  const latestManifest =
    review?.receipt?.manifest ?? (sample === state?.app_sample_paths?.[0] ? state?.manifest : undefined);
  const manifest = runChoice
    ? (activeAudit?.manifest_meta ?? latestManifest)
    : (latestManifest ?? activeAudit?.manifest_meta);
  const bound = state?.bound_device;
  const pendingAssists = (state?.assists ?? []).filter((a) => a.status === "pending");
  const scopeSet = new Set((state?.scope_hosts ?? []).map((h) => h.toLowerCase()));
  const displayedCheckedDomains = (manifest?.candidate_domains ?? []).filter(
    (domain) => checkedDomains.includes(domain) && !scopeSet.has(domain.toLowerCase()),
  );

  if (loading && !state) {
    return <div className="py-12 text-center text-muted-foreground text-sm">正在加载移动端工作台…</div>;
  }

  return (
    <div className="grid gap-4 lg:grid-cols-12">
      {/* Mobile Onboarding Preflight Readiness Bar */}
      {state?.preflight && state.preflight.checks.length > 0 && (
        <div className="grid gap-2 rounded-md border bg-muted/20 p-3 text-xs lg:col-span-12">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex flex-wrap items-center gap-1.5">
              <span className="font-medium">移动端接入环境体检</span>
              {state.preflight.checks.map((ck) => (
                <Badge
                  key={ck.key}
                  variant={ck.status === "error" ? "destructive" : ck.status === "ok" ? "secondary" : "outline"}
                  title={ck.action_hint ? `${ck.detail} · 建议：${ck.action_hint}` : ck.detail}
                >
                  {ck.label}: {ck.status === "ok" ? "✓" : ck.status === "error" ? "✕" : "!"} {ck.detail}
                </Badge>
              ))}
            </div>
            {state.mobile_device_id && (
              <div className="flex flex-wrap items-center gap-1.5">
                <Button
                  size="xs"
                  variant="default"
                  disabled={busy !== ""}
                  onClick={() =>
                    void runAction("一键准备环境", async () => {
                      const r = await api.provisionTaskMobileEnv(taskId, {
                        install_app: true,
                        push_ca: true,
                        proxy_mode: "auto",
                        scope_filter_mode: state.scope_filter_mode || "tag_noise",
                        start_frida: Boolean(bound?.rooted),
                        resume_task: false,
                      });
                      setProvisionSteps(r.steps ?? []);
                      if (r.ok) toast.success("移动端测试环境已一键就绪");
                      else toast.warning("环境准备已完成，部分步骤存在提示，请查看明细");
                    })
                  }
                >
                  <ZapIcon className="size-3" />
                  一键准备环境 (装包+CA+代理)
                </Button>
                <Button
                  size="xs"
                  variant="outline"
                  disabled={busy !== ""}
                  onClick={() =>
                    void runAction("准备并启动任务", async () => {
                      const r = await api.provisionTaskMobileEnv(taskId, {
                        install_app: true,
                        push_ca: true,
                        proxy_mode: "auto",
                        scope_filter_mode: state.scope_filter_mode || "tag_noise",
                        start_frida: Boolean(bound?.rooted),
                        resume_task: true,
                      });
                      setProvisionSteps(r.steps ?? []);
                      toast.success(r.ok ? "环境就绪并已启动自主探索" : "已尝试启动任务，部分准备项有提示");
                    })
                  }
                >
                  <PlayIcon className="size-3" />
                  一键准备并启动任务
                </Button>
              </div>
            )}
          </div>
          {state.preflight.warnings && state.preflight.warnings.length > 0 && (
            <div className="grid gap-1 text-[11px] text-amber-700 dark:text-amber-300">
              {state.preflight.warnings.map((w) => (
                <div key={w}>• {w}</div>
              ))}
            </div>
          )}
          {provisionSteps.length > 0 && (
            <div className="flex flex-wrap gap-1.5 border-t pt-2 font-mono text-[11px]">
              {provisionSteps.map((st) => (
                <Badge key={st.step} variant={st.ok ? (st.skipped ? "outline" : "secondary") : "destructive"}>
                  {st.step}: {st.message}
                </Badge>
              ))}
            </div>
          )}
        </div>
      )}

      {/* Pending Async HITL Assist Banner (non-blocking: API workers keep running in parallel) */}
      {pendingAssists.length > 0 && (
        <div className="grid gap-2 lg:col-span-12">
          {pendingAssists.map((assist) => (
            <Card key={assist.id} className="border-amber-500/60 bg-amber-500/5">
              <CardContent className="flex flex-col gap-3 p-3 sm:flex-row sm:items-center sm:justify-between">
                <div className="flex items-start gap-3">
                  {assist.screenshot && (
                    <a
                      href={api.taskMobileScreenshotUrl(taskId, assist.screenshot)}
                      target="_blank"
                      rel="noreferrer"
                      className="shrink-0 overflow-hidden rounded border bg-black/5"
                    >
                      <img
                        src={api.taskMobileScreenshotUrl(taskId, assist.screenshot)}
                        alt={`assist-${assist.id}`}
                        className="h-20 w-12 object-cover"
                      />
                    </a>
                  )}
                  <div className="grid gap-1 text-xs">
                    <div className="flex flex-wrap items-center gap-1.5 font-medium text-amber-700 dark:text-amber-300">
                      <ShieldAlertIcon className="size-4" />
                      <span>需要人工协助 #{assist.id}（非阻塞：其余无头 API 探索仍在并行推进）</span>
                      {assist.account_label && <Badge variant="outline">账号: {assist.account_label}</Badge>}
                    </div>
                    <div className="text-foreground">{assist.reason}</div>
                    <div className="text-[11px] text-muted-foreground">
                      请在真机或右侧「实时交互画面」完成验证码/登录后点击完成；系统将自动保存登录快照、提取会话并唤醒黑板中等待该登录态的意图。
                    </div>
                  </div>
                </div>
                <div className="flex flex-wrap items-center gap-1.5">
                  <Input
                    className="h-7 w-40 text-xs"
                    placeholder="备注（可选）"
                    value={assistNote}
                    onChange={(e) => setAssistNote(e.target.value)}
                  />
                  <Button
                    size="xs"
                    variant="default"
                    disabled={busy !== ""}
                    onClick={() =>
                      void runAction("完成人工协助", async () => {
                        const res = await api.resolveTaskMobileAssist(taskId, assist.id, {
                          status: "resolved",
                          note: assistNote.trim() || "操作者已在移动端完成验证",
                          account_label: assist.account_label || accountLabel,
                          save_snapshot: true,
                          extract_session: true,
                        });
                        setAssistNote("");
                        const parts = [
                          `协助 #${assist.id} 已完成`,
                          res.snapshot_name ? `快照=${res.snapshot_name}` : "",
                          res.session_name ? `会话=${res.session_name}(${res.extracted_count ?? 0}条)` : "",
                          res.woken_intents?.length ? `已唤醒 ${res.woken_intents.length} 条等待意图` : "",
                        ].filter(Boolean);
                        toast.success(parts.join(" · "));
                        if (res.warnings?.length) toast.info(res.warnings.join("；"));
                      })
                    }
                  >
                    <CheckCircle2Icon className="size-3.5" />
                    已完成协助并保存登录基线
                  </Button>
                  <Button
                    size="xs"
                    variant="ghost"
                    disabled={busy !== ""}
                    onClick={() =>
                      void runAction("忽略协助请求", async () => {
                        await api.resolveTaskMobileAssist(taskId, assist.id, { status: "dismissed" });
                        toast.info(`已忽略协助请求 #${assist.id}`);
                      })
                    }
                  >
                    忽略
                  </Button>
                </div>
              </CardContent>
            </Card>
          ))}
        </div>
      )}
      {/* Left column: Sample Static Profile & Candidate Scope + Frida + Sandbox */}
      <div className="grid gap-4 lg:col-span-7">
        {/* 1. Package & Static Assessment */}
        <Card>
          <CardHeader className="flex flex-row items-center justify-between gap-2 pb-3">
            <div>
              <CardTitle className="flex items-center gap-2 text-base">
                <SmartphoneIcon className="size-4" />
                应用样本与静态体检
              </CardTitle>
              <CardDescription>
                支持最大 1024 MiB APK / AAB / XAPK / IPA / WXAPKG(ZIP) 流式上传与纯原生解析
              </CardDescription>
            </div>
            <div className="flex flex-wrap items-center gap-1.5">
              <Input
                placeholder="可选 wxAppID"
                aria-label="可选微信小程序 AppID"
                value={hintAppID}
                onChange={(e) => setHintAppID(e.target.value)}
                className="h-8 w-28 font-mono text-xs"
              />
              {sample ? (
                <>
                  <Button
                    size="sm"
                    variant="outline"
                    disabled={busy !== "" || uploadPct !== null}
                    onClick={() =>
                      void runAction("SAST 复检", async () => {
                        await api.runTaskMobileStaticAudit(taskId, sample, hintAppID.trim() || undefined);
                        setReloadRuns((n) => n + 1);
                        toast.success("样本信息已刷新");
                      })
                    }
                  >
                    深度 SAST 体检
                  </Button>
                  <Button
                    size="sm"
                    variant="outline"
                    disabled={
                      busy !== "" ||
                      uploadPct !== null ||
                      !!manifest?.checks?.some((c) => c.name === "split_base_manifest")
                    }
                    onClick={() =>
                      void runAction("反编译白盒审计", async () => {
                        const r = await api.runTaskMobileDecompileAudit(taskId, {
                          sample_path: sample,
                          mode: "auto",
                          appid: hintAppID.trim() || undefined,
                        });
                        setRunChoice(r.audit.run_id ?? "");
                        setReloadRuns((n) => n + 1);
                        if (r.warning) {
                          toast.warning(r.warning);
                        } else {
                          toast.success(`报告已保存（${r.audit.quality_status}）`);
                        }
                      })
                    }
                  >
                    {manifest?.platform === "miniapp" ? "小程序解包审计" : "反编译白盒审计"}
                  </Button>
                </>
              ) : null}
              <input
                ref={sampleInputRef}
                type="file"
                accept=".apk,.aab,.xapk,.apkm,.apks,.ipa,.wxapkg,.zip"
                className="hidden"
                onChange={(e) => void handleSampleUpload(e.target.files)}
              />
              <Button
                size="sm"
                variant="outline"
                disabled={!!busy || uploadPct !== null}
                onClick={() => sampleInputRef.current?.click()}
              >
                <UploadIcon className="size-3.5" />
                {uploadPct !== null ? `上传中 ${uploadPct}%` : "上传应用包"}
              </Button>
            </div>
          </CardHeader>
          <CardContent className="grid gap-3 text-sm">
            {lastUpload && (
              <div role="status" className="mb-2 text-xs">
                {lastUpload.name} · {sampleReceiptText(lastUpload)}{" "}
                {lastUpload.registration === "failed" && (
                  <Button
                    size="sm"
                    disabled={!!busy}
                    onClick={() =>
                      runAction("登记样本", async () => {
                        const receipt = await api.retryMobileRegistration(taskId, lastUpload.sample_path);
                        setLastUpload(receipt);
                        setSampleChoice(receipt.sample_path);
                        setRunChoice("");
                        setReloadRuns((n) => n + 1);
                      })
                    }
                  >
                    重试登记
                  </Button>
                )}
              </div>
            )}
            {state?.pending_samples
              ?.filter((r) => r.sample_path !== lastUpload?.sample_path)
              .map((r) => (
                <div key={r.sample_path} className="text-xs">
                  {r.name} · {sampleReceiptText(r)}{" "}
                  <Button
                    size="sm"
                    disabled={!!busy}
                    onClick={() =>
                      runAction("登记样本", async () => {
                        setLastUpload(await api.retryMobileRegistration(taskId, r.sample_path));
                        setSampleChoice(r.sample_path);
                        setRunChoice("");
                        setReloadRuns((n) => n + 1);
                      })
                    }
                  >
                    重试登记
                  </Button>
                </div>
              ))}
            {!!state?.app_sample_paths?.length && (
              <div className="mb-3 flex flex-wrap gap-2 text-xs">
                <label>
                  当前样本{" "}
                  <select
                    disabled={!!busy || uploadPct !== null}
                    value={sample}
                    onChange={(e) => {
                      setSampleChoice(e.target.value);
                      setHintAppID("");
                      setRunChoice("");
                    }}
                  >
                    {state.app_sample_paths.map((p) => (
                      <option key={p} value={p}>
                        {p.split("/").pop()}
                      </option>
                    ))}
                  </select>
                </label>
                <label>
                  报告版本{" "}
                  <select
                    disabled={!!busy || uploadPct !== null}
                    value={runChoice}
                    onChange={(e) => setRunChoice(e.target.value)}
                  >
                    <option value="">最近一次</option>
                    {review?.history?.map((h) => (
                      <option key={h.run_id} value={h.run_id}>
                        {h.generated_at} · {h.run_id === "legacy" ? "历史报告" : h.run_id.slice(-8)}
                      </option>
                    ))}
                  </select>
                </label>
                <button type="button" onClick={() => setReloadRuns((n) => n + 1)}>
                  刷新报告
                </button>
              </div>
            )}
            {reportError && (
              <p role="alert" className="text-sm">
                {reportError}
              </p>
            )}
            {review?.receipt && <p className="text-xs">{sampleReceiptText(review.receipt)}</p>}
            {review && !activeAudit && <p className="text-muted-foreground text-xs">该样本暂无已完成的报告</p>}
            <MobileChecks checks={activeAudit?.checks ?? manifest?.checks} />
            {!!activeAudit?.extract?.warnings?.length && (
              <details className="text-xs">
                <summary>解包提示（{activeAudit.extract.warnings.length}）</summary>
                {Array.from(new Set(activeAudit.extract.warnings)).map((w) => (
                  <p key={w}>{w}</p>
                ))}
              </details>
            )}
            {!!activeAudit?.warnings?.length && (
              <details className="text-xs">
                <summary>本次报告提示</summary>
                {Array.from(new Set(activeAudit.warnings)).map((w) => (
                  <p key={w}>{w}</p>
                ))}
              </details>
            )}
            {activeAudit && (
              <p className="break-all font-mono text-xs">SHA-256 · {activeAudit.sample_sha256 ?? "未知"}</p>
            )}
            {activeAudit && (
              <p className="text-muted-foreground text-xs">
                {activeAudit.run_id === "legacy" ? "旧版报告共用源码目录，仅提供脱敏摘要和来源位置。" : reviewNotice}
              </p>
            )}
            {activeAudit && manualReview && (
              <MobileSourceReview key={activeAudit.run_id} taskId={taskId} report={activeAudit} />
            )}

            {manifest ? (
              <>
                <div className="flex flex-wrap items-center gap-2">
                  <Badge variant="secondary" className="font-mono">
                    {manifest.package_name || manifest.sample_name}
                  </Badge>
                  <Badge variant="outline">{manifest.platform.toUpperCase()}</Badge>
                  {manifest.version_name && <Badge variant="outline">v{manifest.version_name}</Badge>}
                  <span className="text-muted-foreground text-xs">{formatSampleBytes(manifest.size_bytes)}</span>
                  {manifest.frameworks?.map((fw) => (
                    <Badge key={fw} className="bg-sky-500/15 text-sky-600 dark:text-sky-400">
                      {fw}
                    </Badge>
                  ))}
                  {manifest.packers?.map((pk) => (
                    <Badge key={pk} className="bg-amber-500/15 text-amber-600 dark:text-amber-400">
                      壳: {pk}
                    </Badge>
                  ))}
                  {manifest.debuggable && <Badge variant="destructive">debuggable=true</Badge>}
                  {manifest.cleartext_traffic && <Badge variant="destructive">cleartext=true</Badge>}
                  {manifest.fairplay_encrypted && <Badge variant="secondary">FairPlay 加密</Badge>}
                  {manifest.hermes_bytecode && <Badge variant="secondary">Hermes Bytecode</Badge>}
                  {manifest.signature_schemes && manifest.signature_schemes.length > 0 && (
                    <Badge variant="outline">签名: {manifest.signature_schemes.join("/")}</Badge>
                  )}
                  {manifest.miniapp?.container_type && (
                    <Badge variant="outline">容器: {manifest.miniapp.container_type}</Badge>
                  )}
                  {manifest.miniapp?.encryption_detected && (
                    <Badge className="bg-amber-500/15 text-amber-600 dark:text-amber-400">V1MMWX 加密外壳</Badge>
                  )}
                </div>

                {manifest.platform === "miniapp" && manifest.miniapp && (
                  <div className="grid gap-2 rounded-md border border-emerald-500/30 bg-emerald-500/5 p-2.5 text-xs">
                    <div className="flex flex-wrap items-center justify-between gap-2 font-medium">
                      <span>微信小程序画像 ({manifest.miniapp.appid || manifest.package_name || "待补充 AppID"})</span>
                      <span className="font-mono text-[11px] text-muted-foreground">
                        子包 {manifest.miniapp.package_count ?? 1} · 内部文件 {manifest.miniapp.file_count ?? 0} · 路由{" "}
                        {manifest.miniapp.routes?.length ?? 0}
                      </span>
                    </div>
                    {manifest.miniapp.routes && manifest.miniapp.routes.length > 0 && (
                      <div className="flex flex-wrap gap-1 font-mono text-[11px]">
                        {manifest.miniapp.routes.slice(0, 12).map((rt) => (
                          <Badge key={rt} variant="secondary" className="font-mono text-[10px]">
                            {rt}
                          </Badge>
                        ))}
                        {manifest.miniapp.routes.length > 12 && (
                          <span className="text-muted-foreground">+{manifest.miniapp.routes.length - 12} 路由</span>
                        )}
                      </div>
                    )}
                    {(manifest.miniapp.cloud_envs?.length ||
                      manifest.miniapp.cloud_functions?.length ||
                      manifest.miniapp.cloud_collections?.length) && (
                      <div className="space-y-1 rounded bg-background/70 p-2 font-mono text-[11px]">
                        {manifest.miniapp.cloud_envs?.length ? (
                          <div>CloudEnv: {manifest.miniapp.cloud_envs.join(", ")}</div>
                        ) : null}
                        {manifest.miniapp.cloud_functions?.length ? (
                          <div>
                            云函数 ({manifest.miniapp.cloud_functions.length}):{" "}
                            {manifest.miniapp.cloud_functions.slice(0, 8).join(", ")}
                          </div>
                        ) : null}
                        {manifest.miniapp.cloud_collections?.length ? (
                          <div>
                            数据集合 ({manifest.miniapp.cloud_collections.length}):{" "}
                            {manifest.miniapp.cloud_collections.slice(0, 8).join(", ")}
                          </div>
                        ) : null}
                      </div>
                    )}
                  </div>
                )}

                {activeAudit && (
                  <div className="grid gap-1.5 rounded-md border bg-muted/20 p-2.5">
                    <div className="flex flex-wrap items-center justify-between gap-2 text-xs font-medium">
                      <span>解包与源码白盒审计 ({activeAudit.quality_status})</span>
                      <span className="font-mono text-[11px] text-muted-foreground">
                        扫描 {activeAudit.scanned_files} 文件 · 端点 {activeAudit.endpoints?.length ?? 0} · 秘钥提示{" "}
                        {activeAudit.secrets?.length ?? 0} · 签名候选 {activeAudit.sign_candidates?.length ?? 0} · 风险{" "}
                        {activeAudit.risks?.length ?? 0}
                      </span>
                    </div>
                    {activeAudit.endpoints && activeAudit.endpoints.length > 0 && (
                      <div className="max-h-28 space-y-1 overflow-auto font-mono text-[11px]">
                        {activeAudit.endpoints.slice(0, 12).map((ep, idx) => (
                          <div key={`${ep.url}:${ep.line}:${idx}`} className="truncate text-muted-foreground">
                            [{ep.method || "URL"}] {ep.url}{" "}
                            <span className="opacity-70">
                              ({ep.file}:{ep.line})
                            </span>
                          </div>
                        ))}
                      </div>
                    )}
                    {activeAudit.secrets && activeAudit.secrets.length > 0 && (
                      <div className="max-h-24 space-y-1 overflow-auto font-mono text-[11px]">
                        {activeAudit.secrets.slice(0, 8).map((sc, idx) => (
                          <div
                            key={`${sc.kind}:${sc.line}:${idx}`}
                            className="truncate text-amber-600 dark:text-amber-400"
                          >
                            [{sc.kind}] {sc.masked}{" "}
                            <span className="opacity-70">
                              ({sc.file}:{sc.line})
                            </span>
                          </div>
                        ))}
                      </div>
                    )}
                    {activeAudit.sign_candidates && activeAudit.sign_candidates.length > 0 && (
                      <div className="max-h-24 space-y-1 overflow-auto font-mono text-[11px]">
                        {activeAudit.sign_candidates.slice(0, 8).map((sg, idx) => (
                          <div key={`${sg.file}:${sg.line}:${idx}`} className="truncate text-sky-600 dark:text-sky-400">
                            [SIGN:{sg.hint}] {sg.snippet}{" "}
                            <span className="opacity-70">
                              ({sg.file}:{sg.line})
                            </span>
                          </div>
                        ))}
                      </div>
                    )}
                  </div>
                )}

                {manifest.static_findings && manifest.static_findings.length > 0 && (
                  <div className="grid gap-1.5 rounded-md border p-2.5">
                    <div className="flex items-center justify-between text-xs font-medium">
                      <span>静态 SAST 与二进制安全审计 ({manifest.static_findings.length})</span>
                      {manifest.sbom_hints && manifest.sbom_hints.length > 0 && (
                        <span className="truncate font-mono text-[10px] text-muted-foreground">
                          SBOM: {manifest.sbom_hints.slice(0, 4).join(", ")}
                        </span>
                      )}
                    </div>
                    <div className="max-h-40 space-y-1 overflow-auto">
                      {manifest.static_findings.map((sf) => (
                        <div
                          key={`${sf.id}:${sf.location ?? ""}`}
                          className="flex items-start justify-between gap-2 rounded bg-muted/40 px-2 py-1 text-xs"
                        >
                          <div className="min-w-0">
                            <div className="flex flex-wrap items-center gap-1.5">
                              <Badge variant={staticSeverityVariant(sf.severity)} className="text-[10px] uppercase">
                                {sf.severity}
                              </Badge>
                              {sf.masvs && (
                                <span className="font-mono text-[10px] text-muted-foreground">{sf.masvs}</span>
                              )}
                              <span className="font-medium">{sf.title}</span>
                            </div>
                            {sf.recommendation && (
                              <div className="mt-0.5 text-[11px] text-muted-foreground">{sf.recommendation}</div>
                            )}
                          </div>
                        </div>
                      ))}
                    </div>
                    {manifest.native_binaries && manifest.native_binaries.length > 0 && (
                      <div className="mt-1 flex flex-wrap gap-1.5 text-[11px]">
                        {manifest.native_binaries.slice(0, 8).map((nb) => (
                          <Badge key={nb.path} variant="outline" className="font-mono text-[10px]">
                            {nb.path.split("/").pop()} [{nb.format.toUpperCase()} {nb.pie ? "PIE" : "NoPIE"}{" "}
                            {nb.nx ? "NX" : "NoNX"} {nb.stack_canary ? "Canary" : "NoCanary"}
                            {nb.relro ? ` RELRO:${nb.relro}` : ""}]
                          </Badge>
                        ))}
                      </div>
                    )}
                  </div>
                )}

                {manifest.warnings && manifest.warnings.length > 0 && (
                  <div className="rounded-md border border-amber-500/30 bg-amber-500/5 p-2.5 text-xs text-amber-700 dark:text-amber-300">
                    {manifest.warnings.map((w) => (
                      <div key={w}>• {w}</div>
                    ))}
                  </div>
                )}

                {/* Candidate API Domains & Scope Approval */}
                {manifest.candidate_domains && manifest.candidate_domains.length > 0 && (
                  <div className="grid gap-2 rounded-md border p-3">
                    <div className="flex items-center justify-between">
                      <span className="font-medium text-xs">静态提取后端候选域名</span>
                      <Button
                        size="xs"
                        disabled={displayedCheckedDomains.length === 0 || busy !== ""}
                        onClick={() =>
                          void runAction("纳入授权范围", async () => {
                            const r = await api.approveTaskMobileScope(taskId, displayedCheckedDomains);
                            toast.success(`已将 ${r.added} 个域名纳入任务授权范围`);
                          })
                        }
                      >
                        将已选纳入任务范围
                      </Button>
                    </div>
                    <div className="flex flex-wrap gap-2">
                      {manifest.candidate_domains.map((dom) => {
                        const inScope = scopeSet.has(dom.toLowerCase());
                        const checked = checkedDomains.includes(dom);
                        return (
                          <label
                            key={dom}
                            className="flex items-center gap-1.5 rounded border px-2 py-1 font-mono text-xs"
                          >
                            <Checkbox
                              disabled={inScope}
                              checked={inScope || checked}
                              onCheckedChange={(v) => {
                                setCheckedDomains((prev) => (v ? [...prev, dom] : prev.filter((x) => x !== dom)));
                              }}
                            />
                            <span>{dom}</span>
                            {inScope && <Badge variant="secondary">已授权</Badge>}
                          </label>
                        );
                      })}
                    </div>
                  </div>
                )}

                {/* Exported Components & One-Click IPC Probe */}
                {manifest.exported_components && manifest.exported_components.length > 0 && (
                  <div className="grid gap-2">
                    <div className="flex items-center justify-between">
                      <span className="font-medium text-xs">
                        导出组件与 DeepLink ({manifest.exported_components.length})
                      </span>
                      <div className="flex items-center gap-1.5">
                        <Input
                          className="h-7 w-48 font-mono text-xs"
                          placeholder="scheme://host/path"
                          value={deeplinkInput}
                          onChange={(e) => setDeeplinkInput(e.target.value)}
                        />
                        <Button
                          size="xs"
                          variant="outline"
                          disabled={!deeplinkInput.trim() || !state?.mobile_device_id || busy !== ""}
                          onClick={() =>
                            void runAction("DeepLink 探测", async () => {
                              const r = await api.runTaskMobileIPCProbe(taskId, {
                                kind: "deeplink",
                                uri: deeplinkInput.trim(),
                              });
                              setIPCResult(r);
                            })
                          }
                        >
                          调起 DeepLink
                        </Button>
                        <Button
                          size="xs"
                          variant="secondary"
                          disabled={!state?.mobile_device_id || busy !== ""}
                          onClick={() =>
                            void runAction("批量 IPC Fuzz", async () => {
                              const rep = await api.runTaskMobileIPCFuzz(taskId, 25);
                              setIPCFuzz(rep);
                              toast.success(
                                `IPC 批量探测完成：共 ${rep.probed_count} 项，可直接访问 ${rep.accessible_count} 项`,
                              );
                            })
                          }
                        >
                          一键批量 Fuzz
                        </Button>
                      </div>
                    </div>
                    <div className="max-h-44 space-y-1 overflow-auto rounded-md border p-2">
                      {manifest.exported_components.map((c) => (
                        <div key={`${c.type}:${c.name}`} className="flex items-center justify-between gap-2 text-xs">
                          <div className="min-w-0 truncate font-mono">
                            <Badge variant="outline" className="mr-1.5 text-[10px]">
                              {c.type}
                            </Badge>
                            {c.name}
                          </div>
                          {(c.type === "activity" ||
                            c.type === "service" ||
                            c.type === "provider" ||
                            c.type === "receiver") && (
                            <Button
                              size="xs"
                              variant="ghost"
                              disabled={!state?.mobile_device_id || busy !== ""}
                              onClick={() =>
                                void runAction("IPC 探测", async () => {
                                  const kind = ipcKindForType(c.type);
                                  const res = await api.runTaskMobileIPCProbe(taskId, {
                                    kind,
                                    component: kind === "provider" ? undefined : c.name,
                                    uri:
                                      kind === "provider" && c.authorities ? `content://${c.authorities}/` : undefined,
                                  });
                                  setIPCResult(res);
                                })
                              }
                            >
                              探测
                            </Button>
                          )}
                        </div>
                      ))}
                    </div>
                  </div>
                )}

                {ipcFuzz && (
                  <div className="rounded-md border bg-muted/30 p-2.5 text-xs">
                    <div className="mb-1 flex items-center justify-between font-medium">
                      <span>
                        批量 IPC 边界测试：已测 {ipcFuzz.probed_count} · 可访问 {ipcFuzz.accessible_count} · 拒绝{" "}
                        {ipcFuzz.denied_count}
                      </span>
                    </div>
                    <div className="max-h-32 space-y-1 overflow-auto font-mono text-[11px]">
                      {ipcFuzz.results.map((r) => (
                        <div key={`${r.kind}:${r.target}`} className="flex items-center justify-between gap-2">
                          <span className="truncate">
                            [{r.kind}] {r.target}
                          </span>
                          <Badge variant={r.accessible ? "destructive" : "secondary"} className="text-[10px]">
                            {r.accessible ? "暴露可调起" : "受限/拒绝"}
                          </Badge>
                        </div>
                      ))}
                    </div>
                  </div>
                )}

                {ipcResult && (
                  <div className="rounded-md border bg-muted/40 p-2.5 font-mono text-xs">
                    <div className="mb-1 flex items-center justify-between">
                      <span>{ipcResult.command}</span>
                      <Badge variant={ipcResult.success ? "secondary" : "destructive"}>
                        exit {ipcResult.exit_code}
                      </Badge>
                    </div>
                    <pre className="max-h-28 overflow-auto whitespace-pre-wrap break-all text-muted-foreground">
                      {ipcResult.output || ipcResult.crash_log || "（无输出）"}
                    </pre>
                  </div>
                )}
              </>
            ) : (
              <div className="py-4 text-center text-muted-foreground text-xs">
                当前任务尚未关联移动应用安装包，可点击右上角「上传安装包」补充。
              </div>
            )}
          </CardContent>
        </Card>

        {/* 2. Frida Dynamic Hook Workbench */}
        <Card>
          <CardHeader className="pb-3">
            <CardTitle className="flex items-center gap-2 text-base">
              <TerminalIcon className="size-4" />
              Frida 动态插桩与 SSL Pinning 绕过
            </CardTitle>
            <CardDescription>
              {state?.pinning_alerts && state.pinning_alerts.length > 0 ? (
                <span className="inline-flex items-center gap-1 text-amber-600 dark:text-amber-400">
                  <ShieldAlertIcon className="size-3.5" />
                  检测到 {state.pinning_alerts.length} 个域名的 TLS Pinning 握手拒绝，建议开启 SSL Pinning Bypass
                </span>
              ) : (
                "面向授权测试：内置 ssl_unpinning / anti_detection / crypto_monitor / okhttp_plaintext 等模块"
              )}
            </CardDescription>
          </CardHeader>
          <CardContent className="grid gap-3">
            <div className="flex flex-wrap gap-2">
              {scripts.map((sc) => {
                const checked = fridaModules.includes(sc.id);
                return (
                  <label key={sc.id} className="flex items-center gap-1.5 rounded border px-2 py-1 text-xs">
                    <Checkbox
                      checked={checked}
                      onCheckedChange={(v) =>
                        setFridaModules((prev) => (v ? [...prev, sc.id] : prev.filter((x) => x !== sc.id)))
                      }
                    />
                    <span title={sc.description}>{sc.name}</span>
                  </label>
                );
              })}
            </div>
            <Textarea
              rows={3}
              className="font-mono text-xs"
              placeholder="可选自定义 Frida JS 脚本（如 rpc.exports = { sign: function(data) { ... } }）"
              value={fridaCustomJS}
              onChange={(e) => setFridaCustomJS(e.target.value)}
            />
            <div className="flex flex-wrap items-center gap-2">
              <NativeSelect
                size="sm"
                value={fridaMode}
                onChange={(e) => setFridaMode(e.target.value as "spawn" | "attach")}
              >
                <NativeSelectOption value="spawn">spawn（冷启动拦截早期校验）</NativeSelectOption>
                <NativeSelectOption value="attach">attach（附加当前运行进程）</NativeSelectOption>
              </NativeSelect>
              <Button
                size="sm"
                variant="outline"
                disabled={!state?.mobile_device_id || busy !== ""}
                onClick={() =>
                  void runAction("启动 frida-server", async () => {
                    const r = await api.startTaskFridaServer(taskId);
                    toast.success(r.message);
                  })
                }
              >
                启动 frida-server (Root)
              </Button>
              <Button
                size="sm"
                disabled={!state?.mobile_device_id || busy !== ""}
                onClick={() =>
                  void runAction("注入 Frida Hook", async () => {
                    await api.startTaskFridaSession(taskId, {
                      mode: fridaMode,
                      modules: fridaModules,
                      custom_js: fridaCustomJS,
                    });
                    toast.success("Frida 会话已注入启动");
                  })
                }
              >
                <PlayIcon className="size-3.5" />
                注入启动
              </Button>
            </div>

            {state?.frida_sessions && state.frida_sessions.length > 0 && (
              <div className="space-y-2">
                <div className="grid gap-1.5 rounded-md border bg-muted/20 p-2 text-xs">
                  <div className="font-medium">Frida rpc.exports 在线签名/函数调用测试</div>
                  <div className="flex flex-wrap gap-1.5">
                    <Input
                      className="h-7 w-36 font-mono text-xs"
                      placeholder="导出方法名 (如 calcSign)"
                      value={rpcMethod}
                      onChange={(e) => setRpcMethod(e.target.value)}
                    />
                    <Input
                      className="h-7 flex-1 font-mono text-xs"
                      placeholder='JSON 参数列表 (如 ["arg1"])'
                      value={rpcArgsText}
                      onChange={(e) => setRpcArgsText(e.target.value)}
                    />
                    <Button
                      size="xs"
                      variant="outline"
                      disabled={!rpcMethod.trim() || busy !== ""}
                      onClick={() =>
                        void runAction("Frida RPC 调用", async () => {
                          let args: unknown[] = [];
                          try {
                            const parsed = JSON.parse(rpcArgsText || "[]");
                            if (Array.isArray(parsed)) args = parsed;
                          } catch {
                            throw new Error("RPC 参数必须是合法 JSON 数组");
                          }
                          const res = await api.invokeTaskMobileFridaRPC(taskId, { method: rpcMethod.trim(), args });
                          setRpcOutput(res.raw);
                        })
                      }
                    >
                      执行 RPC
                    </Button>
                  </div>
                  {rpcOutput && (
                    <pre className="max-h-24 overflow-auto rounded bg-muted/40 p-1.5 font-mono text-[11px]">
                      {rpcOutput}
                    </pre>
                  )}
                </div>
                {state.frida_sessions.map((sess) => (
                  <div key={sess.id} className="rounded-md border p-2.5 text-xs">
                    <div className="mb-1 flex items-center justify-between gap-2">
                      <div className="flex items-center gap-2 font-mono">
                        <Badge variant={sess.running ? "default" : "secondary"}>
                          {sess.running ? "运行中" : "已结束"}
                        </Badge>
                        <span>{sess.package}</span>
                        <span className="text-muted-foreground">{sess.modules.join(", ")}</span>
                      </div>
                      {sess.running && (
                        <Button
                          size="xs"
                          variant="outline"
                          onClick={() =>
                            void runAction("停止 Frida", async () => {
                              await api.stopTaskFridaSession(taskId, sess.id);
                            })
                          }
                        >
                          <SquareIcon className="size-3" />
                          停止
                        </Button>
                      )}
                    </div>
                    {sess.exit_error && <div className="text-destructive">{sess.exit_error}</div>}
                    {sess.last_logs && sess.last_logs.length > 0 && (
                      <pre className="max-h-28 overflow-auto rounded bg-muted/40 p-2 font-mono text-[11px]">
                        {sess.last_logs.join("\n")}
                      </pre>
                    )}
                  </div>
                ))}
              </div>
            )}
          </CardContent>
        </Card>

        {/* 3. Rooted Private Sandbox Browser */}
        <Card>
          <CardHeader className="flex flex-row items-center justify-between pb-3">
            <div>
              <CardTitle className="flex items-center gap-2 text-base">
                <FolderOpenIcon className="size-4" />
                Root 应用私有目录审计 (/data/data/…)
              </CardTitle>
              <CardDescription>
                检查 SharedPreferences 明文 Token、SQLite 本地库、webview 缓存等存储风险
              </CardDescription>
            </div>
            <div className="flex flex-wrap gap-1.5">
              <Button
                size="xs"
                variant="default"
                disabled={!bound?.rooted || busy !== ""}
                onClick={() =>
                  void runAction("沙箱隐私体检", async () => {
                    const rep = await api.runTaskMobileStorageAudit(taskId);
                    setStorageAudit(rep);
                    toast.success(`沙箱体检完成：发现 ${rep.findings.length} 项存储隐患`);
                  })
                }
              >
                一键隐私体检
              </Button>
              <Button
                size="xs"
                variant="outline"
                disabled={!state?.mobile_device_id || busy !== ""}
                onClick={() =>
                  void runAction("Logcat 审计", async () => {
                    const rep = await api.taskMobileLogcat(taskId);
                    setLogcatAudit(rep);
                    toast.success(`Logcat 扫描 ${rep.scanned_lines} 行，命中 ${rep.findings.length} 项线索`);
                  })
                }
              >
                Logcat 泄露检查
              </Button>
              <Button
                size="xs"
                variant="outline"
                disabled={!bound?.rooted || busy !== ""}
                onClick={() => void openSandbox("")}
              >
                根目录
              </Button>
              <Button
                size="xs"
                variant="outline"
                disabled={!bound?.rooted || busy !== ""}
                onClick={() => void openSandbox("shared_prefs")}
              >
                shared_prefs
              </Button>
              <Button
                size="xs"
                variant="outline"
                disabled={!bound?.rooted || busy !== ""}
                onClick={() => void openSandbox("databases")}
              >
                databases
              </Button>
            </div>
          </CardHeader>
          <CardContent className="grid gap-2 text-xs">
            {sandboxPath !== "" && <div className="font-mono text-muted-foreground">路径: {sandboxPath}</div>}
            {sandboxEntries.length > 0 && (
              <div className="max-h-36 divide-y overflow-auto rounded border">
                {sandboxEntries.map((ent) => (
                  <button
                    key={ent.path}
                    type="button"
                    className="flex w-full items-center justify-between px-2.5 py-1.5 text-left hover:bg-muted/50"
                    onClick={() => void openSandbox(ent.path)}
                  >
                    <span className="font-mono">{ent.is_dir ? `📁 ${ent.name}` : `📄 ${ent.name}`}</span>
                    {!ent.is_dir && ent.size !== undefined && (
                      <span className="text-muted-foreground">{formatSampleBytes(ent.size)}</span>
                    )}
                  </button>
                ))}
              </div>
            )}
            {sandboxPreview && (
              <pre className="max-h-44 overflow-auto rounded border bg-muted/40 p-2 font-mono text-[11px] whitespace-pre-wrap">
                {sandboxPreview}
              </pre>
            )}
            {storageAudit && (
              <div className="space-y-1 rounded border bg-muted/20 p-2">
                <div className="font-medium">
                  沙箱自动化审计：明文 SQLite {storageAudit.sqlite_files?.length ?? 0} 个 · SQLCipher{" "}
                  {storageAudit.sqlcipher_files?.length ?? 0} 个 · 风险 {storageAudit.findings.length} 项
                </div>
                {storageAudit.findings.map((f) => (
                  <div
                    key={`${f.kind}:${f.location}:${f.summary}`}
                    className="rounded bg-muted/40 px-2 py-1 font-mono text-[11px]"
                  >
                    [{f.severity.toUpperCase()}] {f.summary} {f.evidence ? `· ${f.evidence}` : ""}
                  </div>
                ))}
              </div>
            )}
            {logcatAudit && (
              <div className="space-y-1 rounded border bg-muted/20 p-2">
                <div className="font-medium">Logcat 敏感信息审计（扫描 {logcatAudit.scanned_lines} 行）</div>
                <div className="max-h-28 space-y-1 overflow-auto font-mono text-[11px]">
                  {logcatAudit.findings.map((lf) => (
                    <div key={`${lf.kind}:${lf.line}`} className="truncate rounded bg-muted/40 px-2 py-0.5">
                      [{lf.severity}/{lf.kind}] {lf.line}
                    </div>
                  ))}
                </div>
              </div>
            )}
          </CardContent>
        </Card>
      </div>

      {/* Right column: Device Binding & Proxy/CA Controls + Interactive Screen & Human Session Handoff */}
      <div className="grid gap-4 lg:col-span-5">
        {/* 4. Device Binding & Root CA / Proxy */}
        <Card>
          <CardHeader className="flex flex-row items-center justify-between pb-3">
            <div>
              <CardTitle className="flex items-center gap-2 text-base">
                <WifiIcon className="size-4" />
                设备连接与 Root / CA 环境
              </CardTitle>
              <CardDescription>{adbWarn ? `ADB 提示: ${adbWarn}` : "支持 USB ADB 与局域网无线调试"}</CardDescription>
            </div>
            <Button size="xs" variant="ghost" onClick={() => void refreshState()}>
              <RefreshCwIcon className="size-3.5" />
            </Button>
          </CardHeader>
          <CardContent className="grid gap-3 text-xs">
            {/* Wi-Fi connect/pair bar */}
            <div className="grid gap-1.5 rounded-md border p-2.5">
              <Label className="text-xs">无线 ADB 连接 / Android 11+ 配对</Label>
              <div className="flex gap-1.5">
                <Input
                  className="h-7 font-mono text-xs"
                  placeholder="IP:端口（如 192.168.1.50:5555）"
                  value={wifiEndpoint}
                  onChange={(e) => setWifiEndpoint(e.target.value)}
                />
                <Button
                  size="xs"
                  variant="outline"
                  disabled={!wifiEndpoint.trim() || busy !== ""}
                  onClick={() =>
                    void runAction("无线 ADB 连接", async () => {
                      const res = await api.connectMobileDevice({ endpoint: wifiEndpoint.trim() });
                      toast.success(res.message);
                    })
                  }
                >
                  连接
                </Button>
              </div>
              <div className="flex gap-1.5">
                <Input
                  className="h-7 font-mono text-xs"
                  placeholder="配对端口 (ip:port)"
                  value={pairEndpoint}
                  onChange={(e) => setPairEndpoint(e.target.value)}
                />
                <Input
                  className="h-7 w-24 font-mono text-xs"
                  placeholder="6位配对码"
                  value={pairCode}
                  onChange={(e) => setPairCode(e.target.value)}
                />
                <Button
                  size="xs"
                  variant="ghost"
                  disabled={!pairEndpoint.trim() || !pairCode.trim() || busy !== ""}
                  onClick={() =>
                    void runAction("无线配对", async () => {
                      const res = await api.connectMobileDevice({
                        pair_endpoint: pairEndpoint.trim(),
                        pair_code: pairCode.trim(),
                      });
                      toast.success(res.message);
                    })
                  }
                >
                  配对
                </Button>
              </div>
            </div>

            {/* Bind device selector */}
            <div className="flex items-center gap-2">
              <NativeSelect
                size="sm"
                className="flex-1"
                value={selectedSerial}
                onChange={(e) => setSelectedSerial(e.target.value)}
              >
                <NativeSelectOption value="">-- 选择已发现测试设备 --</NativeSelectOption>
                {devices.map((d) => (
                  <NativeSelectOption key={d.serial} value={d.serial}>
                    {d.model || d.serial} ({d.serial}) · {d.state} {d.rooted ? "[Root]" : ""}
                  </NativeSelectOption>
                ))}
              </NativeSelect>
              {state?.mobile_device_id ? (
                <Button
                  size="sm"
                  variant="outline"
                  disabled={busy !== ""}
                  onClick={() =>
                    void runAction("解绑设备", async () => {
                      await api.unbindTaskMobileDevice(taskId);
                      toast.success("已释放设备独占锁");
                    })
                  }
                >
                  解绑
                </Button>
              ) : (
                <Button
                  size="sm"
                  disabled={!selectedSerial || busy !== ""}
                  onClick={() =>
                    void runAction("绑定设备", async () => {
                      await api.bindTaskMobileDevice(taskId, selectedSerial, "usb_reverse");
                      toast.success(`已绑定设备 ${selectedSerial}`);
                    })
                  }
                >
                  绑定到任务
                </Button>
              )}
            </div>

            {bound && (
              <div className="grid gap-2 rounded-md border bg-muted/30 p-2.5">
                <div className="flex flex-wrap gap-1.5">
                  <Badge variant={bound.state === "online" ? "default" : "secondary"}>{bound.state}</Badge>
                  <Badge variant="outline">
                    Android {bound.os_version} (API {bound.api_level})
                  </Badge>
                  <Badge variant="outline">{bound.abi}</Badge>
                  {deviceCapabilitySummary(bound).map((tag) => (
                    <Badge key={tag} variant="secondary">
                      {tag}
                    </Badge>
                  ))}
                </div>
                {bound.proxy_addr && (
                  <div className="font-mono text-muted-foreground">当前设备代理: {bound.proxy_addr}</div>
                )}
                {state?.capture_stats && (
                  <div className="flex flex-wrap items-center gap-1.5 rounded bg-background/60 px-2 py-1.5 text-[11px]">
                    <Badge variant={state.capture_stats.proxy_running ? "secondary" : "destructive"}>
                      MITM: {state.capture_stats.proxy_running ? state.capture_stats.proxy_addr || "运行中" : "未启动"}
                    </Badge>
                    <Badge variant={state.capture_stats.device_proxy_active ? "secondary" : "outline"}>
                      手机代理: {state.capture_stats.device_proxy_active ? "已接通" : "未开启"}
                    </Badge>
                    <Badge variant="outline">已录包: {state.capture_stats.captured_count}</Badge>
                    {state.capture_stats.traffic_tools_enabled && (
                      <Badge variant="secondary">Agent 查包已放行</Badge>
                    )}
                    {state.capture_stats.pinning_alert_count > 0 && (
                      <Badge variant="destructive">Pinning 告警: {state.capture_stats.pinning_alert_count}</Badge>
                    )}
                  </div>
                )}
                <div className="grid grid-cols-2 gap-1.5 pt-1">
                  <Button
                    size="xs"
                    variant="outline"
                    disabled={!state?.app_sample_paths?.length || busy !== ""}
                    onClick={() =>
                      void runAction("安装 APK", async () => {
                        const r = await api.installTaskMobileApp(taskId);
                        toast.success(r.message);
                      })
                    }
                  >
                    安装/重装 APP
                  </Button>
                  <Button
                    size="xs"
                    variant="outline"
                    disabled={busy !== ""}
                    onClick={() =>
                      void runAction(bound.rooted ? "推送系统 CA" : "推送用户 CA 证书", async () => {
                        const r = await api.pushTaskMobileCA(taskId);
                        toast.success(r.message);
                      })
                    }
                  >
                    <CheckCircle2Icon className="size-3" />
                    {bound.rooted ? "Root 装系统 CA" : "推送用户 CA 证书"}
                  </Button>
                  <Button
                    size="xs"
                    variant="outline"
                    disabled={busy !== ""}
                    onClick={() =>
                      void runAction("开启 USB 代理", async () => {
                        const r = await api.toggleTaskMobileProxy(taskId, "enable_usb");
                        toast.success(r.message);
                      })
                    }
                  >
                    开启 USB 抓包代理
                  </Button>
                  <Button
                    size="xs"
                    variant="outline"
                    disabled={!bound.rooted || busy !== ""}
                    onClick={() =>
                      void runAction("开启 Root 透明代理", async () => {
                        const r = await api.toggleTaskMobileProxy(taskId, "enable_transparent");
                        toast.success(r.message);
                      })
                    }
                  >
                    透明分流 (iptables+QUIC)
                  </Button>
                  <Button
                    size="xs"
                    variant="secondary"
                    disabled={busy !== ""}
                    onClick={() =>
                      void runAction("实测 USB 抓包连通性", async () => {
                        const r = await api.verifyTaskMobileCapture(taskId);
                        setVerifyCapture(r);
                        if (r.ok) toast.success(r.diagnosis);
                        else toast.warning(r.diagnosis);
                      })
                    }
                  >
                    <ZapIcon className="size-3" />
                    实测 USB 抓包连通性
                  </Button>
                  <Button
                    size="xs"
                    variant="ghost"
                    disabled={busy !== ""}
                    onClick={() =>
                      void runAction("还原代理", async () => {
                        await api.toggleTaskMobileProxy(taskId, "disable");
                        setVerifyCapture(null);
                        toast.success("已恢复手机直连与代理设置");
                      })
                    }
                  >
                    一键还原手机代理
                  </Button>
                </div>
                {verifyCapture && (
                  <div
                    className={`grid gap-1 rounded border p-2 text-[11px] ${
                      verifyCapture.ok
                        ? "border-emerald-500/40 bg-emerald-500/5"
                        : "border-amber-500/40 bg-amber-500/5"
                    }`}
                  >
                    <div className="flex flex-wrap items-center justify-between gap-1 font-medium">
                      <span>{verifyCapture.ok ? "✓ USB 抓包连通性自检通过" : "! USB 抓包链路待处理"}</span>
                      <span className="font-mono text-muted-foreground">
                        reverse={verifyCapture.reverse_active ? "on" : "off"} · http_proxy=
                        {verifyCapture.device_http_proxy || "未设置"}
                      </span>
                    </div>
                    <div>{verifyCapture.diagnosis}</div>
                    {verifyCapture.recent_hosts && verifyCapture.recent_hosts.length > 0 && (
                      <div className="truncate font-mono text-muted-foreground">
                        已捕获域名: {verifyCapture.recent_hosts.slice(0, 6).join(", ")}
                      </div>
                    )}
                    {verifyCapture.suggestions && verifyCapture.suggestions.length > 0 && (
                      <div className="text-amber-700 dark:text-amber-300">
                        {verifyCapture.suggestions.map((sg) => (
                          <div key={sg}>• {sg}</div>
                        ))}
                      </div>
                    )}
                  </div>
                )}

                {/* Pull already-installed APK directly from bound Android device */}
                <div className="grid gap-1.5 border-t pt-2">
                  <div className="flex items-center justify-between gap-2">
                    <span className="font-medium">从手机拉取已装 APP（免本地上传）</span>
                    <Button
                      size="xs"
                      variant="outline"
                      disabled={busy !== ""}
                      onClick={() =>
                        void runAction("读取手机应用", async () => {
                          const r = await api.mobileDevicePackages(bound.serial);
                          setDevicePackages(r.packages ?? []);
                          if (r.packages?.length && !selectedPullPkg) {
                            setSelectedPullPkg(r.packages[0].package_name);
                          }
                          toast.success(`已读取 ${r.packages?.length ?? 0} 个第三方应用`);
                        })
                      }
                    >
                      <DownloadIcon className="size-3" />
                      读取已装列表
                    </Button>
                  </div>
                  {devicePackages.length > 0 && (
                    <div className="grid gap-1.5">
                      <Input
                        className="h-7 font-mono text-xs"
                        placeholder="按包名关键字过滤…"
                        value={packageFilter}
                        onChange={(e) => setPackageFilter(e.target.value)}
                      />
                      <div className="flex gap-1.5">
                        <NativeSelect
                          size="sm"
                          aria-label="选择要拉取的已装应用"
                          className="h-7 flex-1 font-mono text-xs"
                          value={selectedPullPkg}
                          onChange={(e) => setSelectedPullPkg(e.target.value)}
                        >
                          {devicePackages
                            .filter(
                              (p) =>
                                !packageFilter.trim() ||
                                p.package_name.toLowerCase().includes(packageFilter.trim().toLowerCase()),
                            )
                            .slice(0, 80)
                            .map((p) => (
                              <NativeSelectOption key={p.package_name} value={p.package_name}>
                                {p.package_name}
                              </NativeSelectOption>
                            ))}
                        </NativeSelect>
                        <Button
                          size="xs"
                          variant="default"
                          disabled={!selectedPullPkg || busy !== ""}
                          onClick={() =>
                            void runAction("拉取手机 APK", async () => {
                              const r = await api.pullTaskMobileApp(taskId, selectedPullPkg, bound.serial);
                              setLastUpload(r.sample);
                              setSampleChoice(r.sample.sample_path);
                              setRunChoice("");
                              setReloadRuns((n) => n + 1);
                              toast.success(`已拉取并解析 ${selectedPullPkg}`);
                            })
                          }
                        >
                          拉取并解析
                        </Button>
                      </div>
                    </div>
                  )}
                </div>

                {/* Scope-aware 3rd-party SDK noise filter */}
                <div className="mt-1 flex items-center justify-between gap-2 border-t pt-2">
                  <span className="text-muted-foreground">三方 SDK 流量降噪</span>
                  <NativeSelect
                    size="sm"
                    aria-label="三方 SDK 流量降噪策略"
                    className="h-7 w-40 text-xs"
                    value={state?.scope_filter_mode ?? "tag_noise"}
                    disabled={busy !== ""}
                    onChange={(e) => {
                      const mode = e.target.value;
                      void runAction("切换 SDK 降噪策略", async () => {
                        const r = await api.toggleTaskMobileProxy(taskId, "set_scope_filter", mode);
                        toast.success(r.message);
                      });
                    }}
                  >
                    <NativeSelectOption value="tag_noise">域外标噪（推荐）</NativeSelectOption>
                    <NativeSelectOption value="bypass_mitm">三方 SDK 透传（不拆 TLS）</NativeSelectOption>
                    <NativeSelectOption value="off">关闭作用域降噪</NativeSelectOption>
                  </NativeSelect>
                </div>

                {/* Device / App Sandbox Snapshot Save & Rollback */}
                <div className="grid gap-1.5 border-t pt-2">
                  <div className="flex items-center justify-between">
                    <span className="font-medium">
                      登录基线快照 ({state?.snapshot_mode === "avd" ? "AVD 整机快照" : "Root 应用沙箱 tar"})
                    </span>
                    <span className="text-[11px] text-muted-foreground">{snapshots.length} 个快照</span>
                  </div>
                  <div className="flex gap-1.5">
                    <Input
                      className="h-7 flex-1 font-mono text-xs"
                      placeholder="快照名（如 auth_user_a）"
                      value={snapshotName}
                      onChange={(e) => setSnapshotName(e.target.value)}
                    />
                    <Button
                      size="xs"
                      variant="outline"
                      disabled={!snapshotName.trim() || busy !== ""}
                      onClick={() =>
                        void runAction("保存快照", async () => {
                          const r = await api.saveTaskMobileSnapshot(taskId, snapshotName.trim());
                          setSelectedSnapshot(r.snapshot.name);
                          toast.success(`已保存快照 ${r.snapshot.name} (${r.snapshot.mode})`);
                        })
                      }
                    >
                      保存基线
                    </Button>
                  </div>
                  {snapshots.length > 0 && (
                    <div className="flex gap-1.5">
                      <NativeSelect
                        size="sm"
                        aria-label="选择回滚快照"
                        className="h-7 flex-1 font-mono text-xs"
                        value={selectedSnapshot}
                        onChange={(e) => setSelectedSnapshot(e.target.value)}
                      >
                        {snapshots.map((sn) => (
                          <NativeSelectOption key={sn.name} value={sn.name}>
                            {sn.name} ({sn.mode})
                          </NativeSelectOption>
                        ))}
                      </NativeSelect>
                      <Button
                        size="xs"
                        variant="secondary"
                        disabled={!selectedSnapshot || busy !== ""}
                        onClick={() =>
                          void runAction("回滚快照", async () => {
                            const r = await api.resetTaskMobileSnapshot(taskId, selectedSnapshot, true);
                            toast.success(`已回滚至快照 ${r.restored}`);
                          })
                        }
                      >
                        一键回滚
                      </Button>
                    </div>
                  )}
                </div>
              </div>
            )}

            {/* Wireless LAN Proxy & Direct CA Download Portal (for Wi-Fi Android / iOS devices) */}
            <div className="grid gap-1.5 rounded-md border p-2.5">
              <div className="flex items-center justify-between gap-2">
                <span className="font-medium">局域网认证代理与 CA 证书直装（Wi-Fi / iOS）</span>
                <Button
                  size="xs"
                  variant={state?.setup_info?.enabled ? "outline" : "secondary"}
                  disabled={busy !== ""}
                  onClick={() =>
                    void runAction(state?.setup_info?.enabled ? "停止 LAN 代理" : "启动 LAN 代理", async () => {
                      await api.controlTrafficMobileProxy(state?.setup_info?.enabled ? "stop" : "start");
                      toast.success(state?.setup_info?.enabled ? "已停止 LAN 移动代理" : "已开启 LAN 认证移动代理");
                    })
                  }
                >
                  {state?.setup_info?.enabled ? "停止 LAN 代理" : "启动 LAN 代理"}
                </Button>
              </div>
              {state?.setup_info?.enabled && (
                <div className="grid gap-1 rounded bg-muted/40 p-2 font-mono text-[11px]">
                  <div>
                    代理地址: {state.setup_info.recommended_urls?.[0] || state.setup_info.listen_addr} · 账密:{" "}
                    {state.setup_info.username} / {state.setup_info.password}
                  </div>
                  {state.setup_info.ca_token && state.setup_info.recommended_urls?.[0] && (
                    <div className="break-all text-muted-foreground">
                      手机浏览器装证: http://{state.setup_info.recommended_urls[0]}/ca?fmt=mobileconfig&amp;token=
                      {state.setup_info.ca_token}
                    </div>
                  )}
                </div>
              )}
              <div className="flex flex-wrap gap-1.5">
                <Button size="xs" variant="ghost" onClick={() => void api.downloadTrafficCA("pem")}>
                  下载 PEM
                </Button>
                <Button size="xs" variant="ghost" onClick={() => void api.downloadTrafficCA("android")}>
                  下载 Android .0
                </Button>
                <Button size="xs" variant="ghost" onClick={() => void api.downloadTrafficCA("mobileconfig")}>
                  下载 iOS .mobileconfig
                </Button>
              </div>
            </div>
          </CardContent>
        </Card>

        {/* 5. Human-in-the-loop Session Extractor & Interactive Screen */}
        <Card>
          <CardHeader className="flex flex-row items-center justify-between pb-3">
            <div>
              <CardTitle className="flex items-center gap-2 text-base">
                <CameraIcon className="size-4" />
                真机交互与人机接力会话提取
              </CardTitle>
              <CardDescription>人工完成验证码/刷脸登录后，点击提取实时 Token 注入 Agent 黑板</CardDescription>
            </div>
            <div className="flex items-center gap-1.5">
              <NativeSelect
                aria-label="会话账号角色"
                value={accountLabel}
                onChange={(e) => setAccountLabel(e.target.value)}
                className="h-7 w-28 text-xs"
              >
                <NativeSelectOption value="user_a">账号 A (user_a)</NativeSelectOption>
                <NativeSelectOption value="user_b">账号 B (user_b)</NativeSelectOption>
                <NativeSelectOption value="admin">管理员 (admin)</NativeSelectOption>
                <NativeSelectOption value="">不标注角色</NativeSelectOption>
              </NativeSelect>
              <Button
                size="xs"
                variant="default"
                disabled={busy !== ""}
                onClick={() =>
                  void runAction("提取登录会话", async () => {
                    const res = await api.extractTaskMobileSession(taskId, "", accountLabel);
                    if (res.count > 0) {
                      toast.success(
                        `成功提取并写入 ${res.count} 条移动端会话凭据${res.account_label ? `（${res.account_label}）` : ""}`,
                      );
                    } else {
                      toast.info("近期抓包中暂未检测到认证请求头，请先操作 APP 登录接口");
                    }
                  })
                }
              >
                <KeyRoundIcon className="size-3" />
                提取实时会话
              </Button>
            </div>
          </CardHeader>
          <CardContent className="grid gap-3 text-xs">
            <div className="flex flex-wrap gap-1.5">
              <Button
                size="xs"
                variant="outline"
                disabled={!state?.mobile_device_id || busy !== ""}
                onClick={() => void refreshScreen()}
              >
                刷新屏幕与控件树
              </Button>
              <Button
                size="xs"
                variant="outline"
                disabled={!state?.mobile_device_id || busy !== ""}
                onClick={() =>
                  void runAction("启动 APP", async () => {
                    await api.runTaskMobileUI(taskId, { action: "launch" });
                    await refreshScreen();
                  })
                }
              >
                拉起被测 APP
              </Button>
              <Button
                size="xs"
                variant="outline"
                disabled={!state?.mobile_device_id || busy !== ""}
                onClick={() =>
                  void runAction("返回", async () => {
                    await api.runTaskMobileUI(taskId, { action: "back" });
                    await refreshScreen();
                  })
                }
              >
                返回键
              </Button>
              <Button
                size="xs"
                variant="secondary"
                disabled={!state?.mobile_device_id || busy !== ""}
                onClick={() =>
                  void runAction("自主界面遍历", async () => {
                    const rep = await api.runTaskMobileUICrawl(taskId, 12);
                    setCrawlResult(rep);
                    toast.success(
                      `遍历完成：访问 ${rep.unique_screens_visited} 个不重复页面，新增抓包 ${rep.traffic_delta ?? 0} 条`,
                    );
                    await refreshScreen();
                  })
                }
              >
                自主界面遍历 (Crawl)
              </Button>
            </div>
            {crawlResult && (
              <div className="rounded border bg-muted/20 p-2 font-mono text-[11px]">
                UI 状态机覆盖：执行 {crawlResult.steps_executed} 步 · 不重复页面 {crawlResult.unique_screens_visited} 个
                · 新增流量 {crawlResult.traffic_delta ?? 0} 条
              </div>
            )}

            {/* Saved A/B Sessions & Persistent Screen Graph / Causal ActionTraces Summary */}
            {((state?.saved_sessions?.length ?? 0) > 0 ||
              (state?.screen_graph_summary?.total_screens ?? 0) > 0 ||
              actionTraces.length > 0) && (
              <div className="grid gap-2 rounded-md border bg-muted/20 p-2.5">
                {state?.saved_sessions && state.saved_sessions.length > 0 && (
                  <div className="flex flex-wrap items-center gap-1.5">
                    <span className="text-[11px] text-muted-foreground">已桥接无头会话 (http_request session):</span>
                    {state.saved_sessions.map((sName) => (
                      <Badge key={sName} variant="secondary" className="font-mono text-[10px]">
                        {sName}
                      </Badge>
                    ))}
                  </div>
                )}
                {state?.screen_graph_summary && state.screen_graph_summary.total_screens > 0 && (
                  <div className="font-mono text-[11px] text-muted-foreground">
                    持久化状态图：{state.screen_graph_summary.total_screens} 页 ·{" "}
                    {state.screen_graph_summary.total_edges} 条跳转边 · {state.screen_graph_summary.unexplored_targets}{" "}
                    个未探交互点
                    {state.screen_graph_summary.loop_warning ? ` · ⚠ ${state.screen_graph_summary.loop_warning}` : ""}
                  </div>
                )}
                {actionTraces.length > 0 && (
                  <div className="grid max-h-36 gap-1 overflow-auto">
                    <div className="text-[11px] font-medium text-muted-foreground">
                      最近 UI ↔ HTTP 因果追踪 ({actionTraces.length})
                    </div>
                    {actionTraces.slice(0, 6).map((tr) => (
                      <div
                        key={tr.action_id}
                        className="rounded border bg-background/60 px-2 py-1 font-mono text-[10px]"
                      >
                        <div className="flex items-center justify-between gap-2">
                          <span className="truncate font-medium">
                            [{tr.action}] {tr.action_summary}
                          </span>
                          <span className="shrink-0 text-muted-foreground">
                            {tr.screen_before || "?"} → {tr.screen_after || "?"}
                          </span>
                        </div>
                        {tr.traffic_refs && tr.traffic_refs.length > 0 && (
                          <div className="mt-0.5 truncate text-muted-foreground">
                            触发流量 ({tr.traffic_refs.length}):{" "}
                            {tr.traffic_refs
                              .slice(0, 3)
                              .map((r) => `${r.method} ${r.path} [${r.status}]`)
                              .join(" · ")}
                          </div>
                        )}
                        {tr.storage_delta_summary && (
                          <div className="mt-0.5 text-amber-600 dark:text-amber-400">{tr.storage_delta_summary}</div>
                        )}
                      </div>
                    ))}
                  </div>
                )}
              </div>
            )}

            {screenPng && (
              <div className="grid gap-2 sm:grid-cols-2">
                <button
                  type="button"
                  className="block w-full overflow-hidden rounded-md border bg-black/5 p-0"
                  onClick={(e) => void handleImageTap(e)}
                >
                  <img
                    ref={screenImgRef}
                    src={`data:image/png;base64,${screenPng}`}
                    alt="设备实时画面（点击直接向手机发送 tap）"
                    className="max-h-80 w-full cursor-crosshair object-contain"
                  />
                </button>
                <div className="flex max-h-80 flex-col gap-1.5 overflow-auto rounded-md border p-2">
                  <div className="flex gap-1">
                    <Input
                      className="h-7 text-xs"
                      placeholder="选中输入框先点控件再输入…"
                      value={uiInputText}
                      onChange={(e) => setUIInputText(e.target.value)}
                    />
                    <Button
                      size="xs"
                      variant="outline"
                      disabled={!uiInputText || busy !== ""}
                      onClick={() =>
                        void runAction("输入文本", async () => {
                          await api.runTaskMobileUI(taskId, { action: "input", text: uiInputText });
                          setUIInputText("");
                        })
                      }
                    >
                      输入
                    </Button>
                  </div>
                  {uiElements.map((el) => (
                    <button
                      key={`${el.index}-${el.bounds}`}
                      type="button"
                      className="flex items-center justify-between gap-1 rounded px-1.5 py-1 text-left hover:bg-muted"
                      onClick={() =>
                        void runAction("点击控件", async () => {
                          await api.runTaskMobileUI(taskId, { action: "tap", x: el.center_x, y: el.center_y });
                          await refreshScreen();
                        })
                      }
                    >
                      <span className="truncate font-mono text-[11px]">{uiElementDisplayLabel(el)}</span>
                      <span className="shrink-0 text-[10px] text-muted-foreground">
                        {el.center_x},{el.center_y}
                      </span>
                    </button>
                  ))}
                </div>
              </div>
            )}

            {state?.screenshots && state.screenshots.length > 0 && (
              <div className="grid gap-1.5 rounded-md border p-2">
                <div className="text-[11px] font-medium text-muted-foreground">
                  已保存截图证据 ({state.screenshots.length})
                </div>
                <div className="flex gap-2 overflow-x-auto pb-1">
                  {state.screenshots.map((shot) => (
                    <a
                      key={shot}
                      href={api.taskMobileScreenshotUrl(taskId, shot)}
                      target="_blank"
                      rel="noreferrer"
                      className="group shrink-0 overflow-hidden rounded border bg-black/5 text-center"
                    >
                      <img
                        src={api.taskMobileScreenshotUrl(taskId, shot)}
                        alt={shot}
                        className="h-24 w-16 object-cover transition-transform group-hover:scale-105"
                      />
                      <div className="max-w-16 truncate px-1 py-0.5 font-mono text-[9px] text-muted-foreground">
                        {shot}
                      </div>
                    </a>
                  ))}
                </div>
              </div>
            )}
          </CardContent>
        </Card>
      </div>
    </div>
  );
}
