package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/lin9527ya/blade/db"
	"github.com/lin9527ya/blade/mobile"
)

func (s *Server) buildTaskMobilePreflight(cfg db.TaskMobileConfig, boundDev *mobile.DeviceInfo, manifest *mobile.PackageMetadata, scopeHosts []string) mobile.MobilePreflightReport {
	var proxyEnabled, caReady bool
	var proxyAddr string
	if tr := s.m.Traffic(); tr != nil {
		proxyEnabled = true
		proxyAddr = tr.ProxyAddr()
		if pem, err := tr.CACertPEM(); err == nil && len(pem) > 0 {
			caReady = true
		}
	}
	in := mobile.PreflightInput{
		ProxyEnabled:   proxyEnabled,
		ProxyAddr:      proxyAddr,
		CAReady:        caReady,
		BoundDevice:    boundDev,
		DeviceSerial:   cfg.MobileDeviceID,
		SamplePlatform: cfg.AppPlatform,
		SampleCount:    len(cfg.AppSamplePaths),
		ScopeHostCount: len(scopeHosts),
	}
	if manifest != nil {
		if in.SamplePlatform == "" {
			in.SamplePlatform = string(manifest.Platform)
		}
		in.Packers = manifest.Packers
		in.Frameworks = manifest.Frameworks
	}
	return mobile.BuildPreflightReport(in)
}

// getMobilePreflight returns global host toolchain & MITM proxy readiness (used by Create Task drawer).
func (s *Server) getMobilePreflight(w http.ResponseWriter, r *http.Request) {
	serial := strings.TrimPrefix(strings.TrimSpace(r.URL.Query().Get("serial")), "adb:")
	platform := strings.TrimSpace(r.URL.Query().Get("platform"))
	var bound *mobile.DeviceInfo
	if serial != "" {
		var pemCA []byte
		if tr := s.m.Traffic(); tr != nil {
			pemCA, _ = tr.CACertPEM()
		}
		if devs, _, _ := s.m.Mobile().DeviceInventory(r.Context(), pemCA); len(devs) > 0 {
			for i := range devs {
				if devs[i].Serial == serial {
					bound = &devs[i]
					break
				}
			}
		}
	}
	cfg := db.TaskMobileConfig{MobileDeviceID: serial, AppPlatform: platform}
	if platform != "" {
		cfg.AppSamplePaths = []string{"staged"}
	}
	writeJSON(w, 200, s.buildTaskMobilePreflight(cfg, bound, nil, nil))
}

// listDeviceInstalledPackages lists third-party (or all when ?all=1) Android packages on serial.
func (s *Server) listDeviceInstalledPackages(w http.ResponseWriter, r *http.Request) {
	serial := strings.TrimPrefix(strings.TrimSpace(r.PathValue("serial")), "adb:")
	if err := mobile.ValidateDeviceSerial(serial); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	includeSystem := r.URL.Query().Get("all") == "1"
	pkgs, err := s.m.Mobile().ListInstalledPackages(r.Context(), serial, includeSystem)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if pkgs == nil {
		pkgs = []mobile.InstalledPackage{}
	}
	writeJSON(w, 200, map[string]any{"serial": serial, "packages": pkgs})
}

// pullInstalledPackageToTask pulls an installed Android package from serial into tasks/<id>/samples/,
// inspects it via the standard upload pipeline, registers it into DB + assets + compact origin facts.
func (s *Server) pullInstalledPackageToTask(ctx context.Context, t *Task, serial, pkg string) (appUploadResult, error) {
	if t == nil {
		return appUploadResult{}, fmt.Errorf("task not found")
	}
	taskID, _ := strconv.ParseInt(t.ID, 10, 64)
	if taskID <= 0 {
		return appUploadResult{}, fmt.Errorf("invalid task id")
	}
	base, _ := filepath.Abs(s.m.dir)
	dstDir, err := ensureMobileDir(base, "tasks", t.ID, "samples")
	if err != nil {
		return appUploadResult{}, err
	}
	var pulledPath string
	var splitCount int
	err = s.m.Mobile().WithDeviceLock(ctx, serial, func() error {
		var perr error
		pulledPath, splitCount, perr = s.m.Mobile().PullPackageAPK(ctx, serial, pkg, dstDir)
		return perr
	})
	if err != nil {
		return appUploadResult{}, err
	}
	fi, err := os.Stat(pulledPath)
	if err != nil {
		return appUploadResult{}, err
	}
	rel, _ := filepath.Rel(base, pulledPath)
	item := inspectUploadedSample(pulledPath, rel, "", fi.Size())
	item.Registration = "registered"
	if err := saveMobileReceipt(pulledPath, item); err != nil {
		return item, err
	}
	if err := s.adoptUploadedToTask(taskID, []appUploadResult{item}); err != nil {
		item.Registration = "failed"
		_ = saveMobileReceipt(pulledPath, item)
		return item, err
	}
	// Reuse prepareTaskMobileSamples' asset + origin-fact seeding by registering App asset & compact fact.
	as := s.m.Assets()
	beginFact := int64(0)
	if t.Store != nil {
		beginFact, _ = t.Store.OriginFactID()
	}
	if item.Manifest != nil {
		pm := item.Manifest
		if as != nil && (pm.PackageName != "" || pm.AppName != "") {
			appName := pm.AppName
			if appName == "" {
				appName = pm.PackageName
			}
			desc := fmt.Sprintf("%s v%s (%s, 从真机 %s 拉取, %d APK)", pm.PackageName, pm.VersionName, pm.Platform, serial, splitCount)
			if aid, aerr := as.UpsertApp(db.UpsertAppReq{
				BundleID:    pm.PackageName,
				Name:        appName,
				Category:    string(pm.Platform),
				Description: desc,
				TaskID:      taskID,
			}); aerr == nil && aid > 0 {
				_ = as.SetTaskAssetSource(taskID, aid, "task", "从绑定移动测试机直接拉取解析生成", nil)
				if beginFact > 0 && t.Store != nil {
					_ = t.Store.Anchor(beginFact, aid)
				}
			}
		}
		if t.Store != nil {
			manRaw, _ := json.Marshal(pm)
			artifactPath := spillStaticManifestToDisk(filepath.Join(base, "tasks", t.ID), manRaw)
			summary := fmt.Sprintf("已从测试机 %s 直接拉取并解析 %s (v%s, %d APK)，候选域名=%v，DeepLink=%v",
				serial, pm.PackageName, pm.VersionName, splitCount, pm.CandidateDomains, pm.URLSchemes)
			_, _ = t.Store.AddLinkedNode(db.KindFact, map[string]any{
				"summary":       summary,
				"artifact_path": artifactPath,
				"category":      "mobile_manifest",
				"sample":        pm.SamplePath,
			}, 0, "confirmed", "system", nil, beginFact, db.RelYields)
		}
	}
	return item, nil
}

// pullTaskMobileApp pulls an installed APK/Split-APKs from the bound device into this task.
func (s *Server) pullTaskMobileApp(w http.ResponseWriter, r *http.Request) {
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, 404, "task not found")
		return
	}
	if !s.engine.beginTaskOperation(t.ID) {
		writeErr(w, 409, "任务正在删除")
		return
	}
	defer s.engine.decInflight(t.ID)

	var req struct {
		Package string `json:"package"`
		Serial  string `json:"serial"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "bad json")
		return
	}
	taskID, _ := strconv.ParseInt(t.ID, 10, 64)
	cfg, _ := s.m.pg.TaskMobileInfo(taskID)
	serial := strings.TrimPrefix(strings.TrimSpace(req.Serial), "adb:")
	if serial == "" {
		serial = cfg.MobileDeviceID
	}
	if serial == "" {
		writeErr(w, 400, "请先绑定移动测试机或指定设备 serial")
		return
	}
	item, err := s.pullInstalledPackageToTask(r.Context(), t, serial, strings.TrimSpace(req.Package))
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "sample": item})
}

type mobileProvisionStep struct {
	Step    string `json:"step"`
	OK      bool   `json:"ok"`
	Skipped bool   `json:"skipped,omitempty"`
	Message string `json:"message"`
}

// provisionTaskMobileEnv performs one-click mobile environment provisioning:
// install sample (optional) -> push system CA (if rooted) -> enable proxy (auto/usb/transparent/lan)
// -> sync scope-aware SDK noise filter -> start frida-server (optional) -> resume paused task (optional).
func (s *Server) provisionTaskMobileEnv(w http.ResponseWriter, r *http.Request) {
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, 404, "task not found")
		return
	}
	taskID, _ := strconv.ParseInt(t.ID, 10, 64)
	cfg, err := s.m.pg.TaskMobileInfo(taskID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if strings.TrimSpace(cfg.MobileDeviceID) == "" {
		writeErr(w, 400, "请先绑定移动测试机再执行一键环境准备")
		return
	}

	var req struct {
		InstallApp      *bool  `json:"install_app"`
		PushCA          *bool  `json:"push_ca"`
		ProxyMode       string `json:"proxy_mode"` // auto | usb_reverse | transparent | lan | skip
		ScopeFilterMode string `json:"scope_filter_mode"`
		StartFrida      bool   `json:"start_frida"`
		ResumeTask      bool   `json:"resume_task"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)

	doInstall := true
	if req.InstallApp != nil {
		doInstall = *req.InstallApp
	}
	doPushCA := true
	if req.PushCA != nil {
		doPushCA = *req.PushCA
	}

	var manifest *mobile.PackageMetadata
	if len(cfg.AppManifestJSON) > 2 {
		var pm mobile.PackageMetadata
		if json.Unmarshal(cfg.AppManifestJSON, &pm) == nil {
			manifest = &pm
		}
	}

	// Inspect live device state once so we know Root / CA / Platform capabilities.
	var pemCA []byte
	if tr := s.m.Traffic(); tr != nil {
		pemCA, _ = tr.CACertPEM()
	}
	var devInfo *mobile.DeviceInfo
	if devs, _, _ := s.m.Mobile().DeviceInventory(r.Context(), pemCA); len(devs) > 0 {
		for i := range devs {
			if devs[i].Serial == cfg.MobileDeviceID {
				devInfo = &devs[i]
				break
			}
		}
	}
	bridge := &mobileBridgeAdapter{s: s}
	var steps []mobileProvisionStep

	// 1) Install sample APK if present and Android compatible.
	if doInstall {
		if len(cfg.AppSamplePaths) == 0 {
			steps = append(steps, mobileProvisionStep{Step: "install_app", OK: true, Skipped: true, Message: "无本地样本，跳过安装（可直接操作手机已装应用）"})
		} else if manifest != nil && manifest.Platform == mobile.PlatformIOS {
			steps = append(steps, mobileProvisionStep{Step: "install_app", OK: true, Skipped: true, Message: "样本为 iOS (.ipa)，跳过 Android ADB 安装"})
		} else {
			msg, ierr := bridge.AppControl(r.Context(), taskID, "install", "", "")
			if ierr != nil {
				steps = append(steps, mobileProvisionStep{Step: "install_app", OK: false, Message: ierr.Error()})
			} else {
				steps = append(steps, mobileProvisionStep{Step: "install_app", OK: true, Message: fallbackStr(msg, "已安装样本")})
			}
		}
	}

	// 2) Push CA: rooted installs system CA; non-rooted pushes .crt via USB and launches Android cert installer.
	if doPushCA {
		if devInfo != nil && (devInfo.SystemCAStatus == "system_apex" || devInfo.SystemCAStatus == "system_legacy") {
			steps = append(steps, mobileProvisionStep{Step: "push_ca", OK: true, Skipped: true, Message: "系统 CA 已就绪 (" + devInfo.SystemCAStatus + ")"})
		} else if devInfo != nil && !devInfo.Rooted {
			tr := s.m.Traffic()
			if tr == nil {
				steps = append(steps, mobileProvisionStep{Step: "push_ca", OK: false, Message: "未启用 -proxy 流量录制代理，无法推送用户 CA"})
			} else {
				msg, cerr := s.m.Mobile().PushUserCA(r.Context(), cfg.MobileDeviceID, tr.CACertPath())
				if cerr != nil {
					steps = append(steps, mobileProvisionStep{Step: "push_ca", OK: false, Message: cerr.Error()})
				} else {
					if hint := nonRootCACompatHint(manifest); hint != "" {
						msg = msg + " · " + hint
					}
					steps = append(steps, mobileProvisionStep{Step: "push_ca", OK: true, Message: msg})
				}
			}
		} else {
			msg, cerr := bridge.AppControl(r.Context(), taskID, "push_ca", "", "")
			if cerr != nil {
				steps = append(steps, mobileProvisionStep{Step: "push_ca", OK: false, Message: cerr.Error()})
			} else {
				steps = append(steps, mobileProvisionStep{Step: "push_ca", OK: true, Message: fallbackStr(msg, "系统 CA 已安装")})
			}
		}
	}

	// 3) Configure proxy (auto picks transparent for Flutter/packed rooted devices, else usb_reverse).
	proxyMode := strings.ToLower(strings.TrimSpace(req.ProxyMode))
	if proxyMode == "" || proxyMode == "auto" {
		preferTransparent := false
		if devInfo != nil && devInfo.Rooted && manifest != nil {
			if len(manifest.Packers) > 0 {
				preferTransparent = true
			}
			for _, fw := range manifest.Frameworks {
				if strings.EqualFold(fw, "Flutter") {
					preferTransparent = true
					break
				}
			}
		}
		if preferTransparent {
			proxyMode = "transparent"
		} else {
			proxyMode = "usb_reverse"
		}
	}
	if proxyMode != "skip" {
		action := "enable_usb"
		switch proxyMode {
		case "transparent":
			action = "enable_transparent"
		case "lan":
			action = "enable_lan"
		}
		msg, perr := bridge.ProxyControl(r.Context(), taskID, action, proxyMode)
		if perr != nil {
			steps = append(steps, mobileProvisionStep{Step: "proxy", OK: false, Message: perr.Error()})
		} else {
			steps = append(steps, mobileProvisionStep{Step: "proxy", OK: true, Message: msg})
		}
	}

	// 4) Sync scope-aware SDK noise filter.
	filterMode := strings.TrimSpace(req.ScopeFilterMode)
	if filterMode == "" {
		filterMode = "tag_noise"
	}
	if effMode, effHosts, ferr := s.syncTaskMobileScopeFilter(taskID, filterMode); ferr == nil {
		steps = append(steps, mobileProvisionStep{Step: "scope_filter", OK: true, Message: fmt.Sprintf("降噪策略=%s（授权域 %d 个）", effMode, len(effHosts))})
	} else {
		steps = append(steps, mobileProvisionStep{Step: "scope_filter", OK: false, Message: ferr.Error()})
	}

	// 5) Optional frida-server startup.
	if req.StartFrida {
		if devInfo != nil && devInfo.FridaServer == "running" {
			steps = append(steps, mobileProvisionStep{Step: "frida_server", OK: true, Skipped: true, Message: "frida-server 已在运行"})
		} else if devInfo != nil && !devInfo.Rooted {
			steps = append(steps, mobileProvisionStep{Step: "frida_server", OK: true, Skipped: true, Message: "设备未 Root，跳过 frida-server 启动"})
		} else {
			msg, ferr := bridge.FridaHook(r.Context(), taskID, "start_server", "", "", "", nil, "")
			if ferr != nil {
				steps = append(steps, mobileProvisionStep{Step: "frida_server", OK: false, Message: ferr.Error()})
			} else {
				steps = append(steps, mobileProvisionStep{Step: "frida_server", OK: true, Message: fallbackStr(msg, "frida-server 已启动")})
			}
		}
	}

	// 6) Optional task resume if task was created with start_paused=true.
	if req.ResumeTask && t.lifecycleSnapshot().Paused {
		if _, rerr := s.applyTaskControl(t, "resume"); rerr != nil {
			steps = append(steps, mobileProvisionStep{Step: "resume_task", OK: false, Message: rerr.Error()})
		} else {
			steps = append(steps, mobileProvisionStep{Step: "resume_task", OK: true, Message: "已自动启动自主探索任务"})
		}
	}

	allOK := true
	for _, st := range steps {
		if !st.OK {
			allOK = false
			break
		}
	}
	writeJSON(w, 200, map[string]any{"ok": allOK, "steps": steps})
}

// nonRootCACompatHint evaluates whether an APK is likely to trust a user-installed CA on Android 7+.
func nonRootCACompatHint(manifest *mobile.PackageMetadata) string {
	if manifest == nil {
		return "提示：Android 7+ 应用默认仅信任系统 CA，若目标 APP 未在 network_security_config 中放行 user 证书，HTTPS 抓包需改用 Root 手机/模拟器 + Frida"
	}
	if manifest.TargetSDK > 0 && manifest.TargetSDK <= 23 {
		return fmt.Sprintf("APK targetSdkVersion=%d (≤23)，默认信任用户 CA，安装后可直接抓取 HTTPS", manifest.TargetSDK)
	}
	if manifest.Debuggable {
		return "APK debuggable=true，安装用户 CA 后通常可直接抓取 HTTPS"
	}
	if strings.TrimSpace(manifest.NetworkSecurityCfg) != "" {
		for _, sf := range manifest.StaticFindings {
			if strings.Contains(strings.ToLower(sf.ID+sf.Title), "user") || strings.Contains(strings.ToLower(sf.Recommendation), "user") {
				return "检测到 APK 配置了自定义 network_security_config（可能放行用户证书），安装用户 CA 后可直接尝试抓包"
			}
		}
		return "APK 配置了 network_security_config；若安装用户 CA 后仍出现 Pinning/握手失败，建议使用 Root 设备或模拟器 + Frida Unpinning"
	}
	if manifest.TargetSDK >= 24 {
		return fmt.Sprintf("注意：APK targetSdkVersion=%d (≥24) 且未配置 network_security_config，Android 7+ 默认不信任用户 CA，HTTP 可直抓，HTTPS 建议使用 Root 设备或模拟器 + Frida", manifest.TargetSDK)
	}
	return ""
}

// autoPrepareTaskMobileProxy automatically establishes the USB reverse (or Root transparent)
// proxy and scope noise filter when a task bound to an online mobile device starts/resumes.
// Best-effort and bounded: never blocks task execution if the phone is offline or -proxy is off.
func (s *Server) autoPrepareTaskMobileProxy(t *Task) {
	if s == nil || s.m == nil || s.m.pg == nil || t == nil {
		return
	}
	taskID, err := strconv.ParseInt(t.ID, 10, 64)
	if err != nil || taskID <= 0 {
		return
	}
	cfg, err := s.m.pg.TaskMobileInfo(taskID)
	if err != nil || strings.TrimSpace(cfg.MobileDeviceID) == "" {
		return
	}
	serial := strings.TrimSpace(cfg.MobileDeviceID)
	tr := s.m.Traffic()
	if tr == nil {
		log.Printf("[mobile] task %s 绑定了设备 %s 但未启用 -proxy 录制代理，跳过自动 USB 代理配置", t.ID, serial)
		return
	}
	if s.m.Mobile().ActiveProxyMode(serial) != "" {
		// Already active for this device; still make sure capture hook & scope filter are synced.
		s.m.wireMobileCaptureHook()
		_, _, _ = s.syncTaskMobileScopeFilter(taskID, "")
		return
	}

	parentCtx := s.ctx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	ctx, cancel := context.WithTimeout(parentCtx, 8*time.Second)
	defer cancel()

	var pemCA []byte
	pemCA, _ = tr.CACertPEM()
	devs, derr := s.m.Mobile().ListDevices(ctx, pemCA)
	if derr != nil {
		log.Printf("[mobile] task %s 启动探测设备 %s 失败（不阻塞任务）: %v", t.ID, serial, derr)
		return
	}
	var devInfo *mobile.DeviceInfo
	for i := range devs {
		if devs[i].Serial == serial && devs[i].State == "online" {
			devInfo = &devs[i]
			break
		}
	}
	if devInfo == nil {
		log.Printf("[mobile] task %s 绑定设备 %s 当前不在线，跳过自动 USB 代理配置", t.ID, serial)
		return
	}

	action := "enable_usb"
	mode := strings.ToLower(strings.TrimSpace(cfg.MobileProxyMode))
	if mode == "transparent" {
		action = "enable_transparent"
	} else if (mode == "" || mode == "auto") && devInfo.Rooted && len(cfg.AppManifestJSON) > 2 {
		var pm mobile.PackageMetadata
		if json.Unmarshal(cfg.AppManifestJSON, &pm) == nil {
			if len(pm.Packers) > 0 {
				action = "enable_transparent"
			}
			for _, fw := range pm.Frameworks {
				if strings.EqualFold(fw, "Flutter") {
					action = "enable_transparent"
					break
				}
			}
		}
	}

	bridge := &mobileBridgeAdapter{s: s}
	msg, perr := bridge.ProxyControl(ctx, taskID, action, mode)
	if perr != nil {
		log.Printf("[mobile] task %s 自动配置设备 %s 代理(%s)失败（不阻塞任务）: %v", t.ID, serial, action, perr)
		return
	}
	_, _, _ = s.syncTaskMobileScopeFilter(taskID, "tag_noise")
	log.Printf("[mobile] task %s 启动已自动配置设备 %s 代理: %s", t.ID, serial, msg)
}

// otherActiveTaskUsesMobileDevice reports whether any running (non-terminal) task other than
// excludeTaskID is bound to serial.
func (s *Server) otherActiveTaskUsesMobileDevice(excludeTaskID int64, serial string) bool {
	if s == nil || s.m == nil || serial == "" {
		return false
	}
	for _, other := range s.m.List() {
		oid, err := strconv.ParseInt(other.ID, 10, 64)
		if err != nil || oid <= 0 || oid == excludeTaskID {
			continue
		}
		if isTerminalStatus(s.m.TaskStatus(other.ID)) {
			continue
		}
		st := other.lifecycleSnapshot()
		if strings.TrimSpace(st.MobileDeviceID) == serial {
			return true
		}
	}
	return false
}

// cleanupTaskMobileRuntime unconditionally stops task-owned Frida sessions and restores
// the device's USB reverse / transparent proxy when a task stops, finishes, or is deleted,
// so the user's phone is never left with a dangling http_proxy pointing at 127.0.0.1.
func (s *Server) cleanupTaskMobileRuntime(taskID string) {
	if s == nil || s.m == nil || s.m.Mobile() == nil {
		return
	}
	id, err := strconv.ParseInt(strings.TrimSpace(taskID), 10, 64)
	if err != nil || id <= 0 {
		return
	}
	mob := s.m.Mobile()
	stoppedFrida := 0
	for _, sess := range mob.ListFridaSessions(id) {
		if sess.Running {
			if mob.StopFridaSession(sess.ID) == nil {
				stoppedFrida++
			}
		}
	}

	serial := mob.BoundSerialForTask(id)
	if serial == "" && s.m.pg != nil {
		if cfg, cerr := s.m.pg.TaskMobileInfo(id); cerr == nil {
			serial = strings.TrimSpace(cfg.MobileDeviceID)
		}
	}
	if serial == "" {
		return
	}
	if s.otherActiveTaskUsesMobileDevice(id, serial) {
		log.Printf("[mobile] task %s 结束（已停止 %d 个 Frida 会话），设备 %s 仍被其他运行中任务使用，保留代理", taskID, stoppedFrida, serial)
		return
	}
	hadProxy := mob.ActiveProxyMode(serial) != ""
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	if hadProxy {
		_ = mob.ClearProxy(ctx, serial)
		_ = s.m.StopTransparentProxy()
		log.Printf("[mobile] task %s 结束，已自动清理设备 %s 代理与 %d 个 Frida 会话", taskID, serial, stoppedFrida)
	} else if stoppedFrida > 0 {
		log.Printf("[mobile] task %s 结束，已自动停止 %d 个 Frida 会话", taskID, stoppedFrida)
	}
}

// buildTaskMobileCaptureVerify runs the live end-to-end USB proxy tunnel and MITM traffic
// verification for a bound device and returns a structured result map shared by both the HTTP
// endpoint and the agent's mobile_proxy_ctrl(action="verify_capture") tool.
func (s *Server) buildTaskMobileCaptureVerify(ctx context.Context, serial string) map[string]any {
	tr := s.m.Traffic()
	if tr == nil {
		return map[string]any{
			"ok":                  false,
			"serial":              serial,
			"proxy_running":       false,
			"reverse_active":      false,
			"tunnel_ok":           false,
			"captured_count":      0,
			"pinning_alert_count": 0,
			"diagnosis":           "BLADE 未启用 -proxy 流量录制代理，无法进行 USB 抓包",
			"suggestions": []string{
				"使用 -proxy 127.0.0.1:9899 重新启动 BLADE",
				"重启后点击「一键准备环境」或「开启 USB 抓包代理」",
			},
		}
	}

	port := proxyPortFromAddr(tr.ProxyAddr(), 9899)
	probe := s.m.Mobile().VerifyUSBProxyCapture(ctx, serial, port)
	capturedCount, _ := tr.Count()
	alerts := tr.PinningAlerts()
	var recentHosts []string
	if hosts, herr := tr.Hosts(); herr == nil {
		for _, h := range hosts {
			if h.Host != "" {
				recentHosts = append(recentHosts, h.Host)
				if len(recentHosts) >= 10 {
					break
				}
			}
		}
	}

	var suggestions []string
	diagnosis := probe.ProbeDetail
	okStatus := probe.TunnelOK
	if !probe.ReverseActive {
		okStatus = false
		diagnosis = fmt.Sprintf("设备 %s 尚未建立 adb reverse tcp:%d 反向隧道", serial, port)
		suggestions = append(suggestions, "调用 mobile_proxy_ctrl(action=\"enable_usb\") 或点击「一键准备环境」建立反向隧道")
	} else if probe.DeviceHTTPProxy == "" && s.m.Mobile().ActiveProxyMode(serial) != "transparent" {
		okStatus = false
		diagnosis = "adb reverse 隧道已存在，但手机全局 http_proxy 为空"
		suggestions = append(suggestions, "调用 mobile_proxy_ctrl(action=\"enable_usb\") 写入 127.0.0.1:"+strconv.Itoa(port)+" 全局代理")
	} else if !probe.TunnelOK {
		suggestions = append(suggestions, "确认手机 USB 调试授权未断开，并重试开启 USB 抓包代理")
	} else if len(alerts) > 0 {
		diagnosis = fmt.Sprintf("USB 隧道畅通（200 OK），已录包 %d 条，但检测到 %d 个域名触发 TLS Pinning 拒绝", capturedCount, len(alerts))
		suggestions = append(suggestions, "调用 mobile_app_ctrl(action=\"push_ca\") 或启用 mobile_frida_hook(modules=[\"ssl_unpinning\", \"native_tls_hook\"])")
	} else if capturedCount == 0 {
		diagnosis = "USB 隧道畅通（200 OK），当前流量库暂为 0 条；请在手机上操作目标 APP 触发请求"
		suggestions = append(suggestions, "若 HTTPS 请求仍未出现，请确认手机已安装并信任 BLADE CA 证书")
	} else {
		diagnosis = fmt.Sprintf("USB 抓包链路正常（200 OK），流量库已录制 %d 条请求，Agent 可直接调用 traffic_search 分析", capturedCount)
	}

	return map[string]any{
		"ok":                    okStatus,
		"serial":                serial,
		"proxy_running":         true,
		"proxy_addr":            tr.ProxyAddr(),
		"reverse_active":        probe.ReverseActive,
		"device_http_proxy":     probe.DeviceHTTPProxy,
		"tunnel_ok":             probe.TunnelOK,
		"probe_detail":          probe.ProbeDetail,
		"captured_count":        capturedCount,
		"recent_hosts":          recentHosts,
		"pinning_alert_count":   len(alerts),
		"traffic_tools_enabled": true,
		"diagnosis":             diagnosis,
		"suggestions":           suggestions,
	}
}

// verifyTaskMobileCapture runs a live end-to-end USB proxy tunnel and MITM traffic verification
// for a task bound to a mobile device.
func (s *Server) verifyTaskMobileCapture(w http.ResponseWriter, r *http.Request) {
	taskID, ok := parseTaskIDOr404(s, w, r)
	if !ok {
		return
	}
	cfg, err := s.m.pg.TaskMobileInfo(taskID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	serial := strings.TrimSpace(cfg.MobileDeviceID)
	if serial == "" {
		writeErr(w, 400, "任务未绑定移动测试机，请先在右侧选择并绑定 USB 设备")
		return
	}
	writeJSON(w, 200, s.buildTaskMobileCaptureVerify(r.Context(), serial))
}
