package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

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

	// 2) Push system CA if rooted and not yet installed.
	if doPushCA {
		if devInfo != nil && (devInfo.SystemCAStatus == "system_apex" || devInfo.SystemCAStatus == "system_legacy") {
			steps = append(steps, mobileProvisionStep{Step: "push_ca", OK: true, Skipped: true, Message: "系统 CA 已就绪 (" + devInfo.SystemCAStatus + ")"})
		} else if devInfo != nil && !devInfo.Rooted {
			steps = append(steps, mobileProvisionStep{Step: "push_ca", OK: true, Skipped: true, Message: "设备未 Root，跳过系统 CA 推送"})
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
