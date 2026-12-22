package mobile

import (
	"archive/zip"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// InstalledPackage describes an application package discovered on an attached Android device.
type InstalledPackage struct {
	PackageName string `json:"package_name"`
	IsSystem    bool   `json:"is_system,omitempty"`
}

// PreflightCheckItem captures a single host/device/sample readiness check for mobile onboarding.
type PreflightCheckItem struct {
	Key        string `json:"key"`
	Label      string `json:"label"`
	Status     string `json:"status"` // ok | warn | error | info
	Detail     string `json:"detail"`
	ActionHint string `json:"action_hint,omitempty"`
}

// MobilePreflightReport aggregates host toolchains, MITM proxy readiness, bound device state,
// and sample compatibility warnings so users can resolve onboarding issues before starting.
type MobilePreflightReport struct {
	Ready       bool                 `json:"ready"`
	ReadyForDyn bool                 `json:"ready_for_dynamic"`
	Checks      []PreflightCheckItem `json:"checks"`
	Warnings    []string             `json:"warnings,omitempty"`
}

// PreflightInput supplies live runtime signals to BuildPreflightReport.
type PreflightInput struct {
	ProxyEnabled   bool
	ProxyAddr      string
	CAReady        bool
	BoundDevice    *DeviceInfo
	DeviceSerial   string
	SamplePlatform string
	SampleCount    int
	ScopeHostCount int
	Packers        []string
	Frameworks     []string
	LookPathFn     func(file string) (string, error)
}

// ListInstalledPackages lists third-party (or all when includeSystem=true) Android packages on serial.
func (m *Manager) ListInstalledPackages(ctx context.Context, serial string, includeSystem bool) ([]InstalledPackage, error) {
	if err := ValidateDeviceSerial(serial); err != nil {
		return nil, err
	}
	args := []string{"shell", "pm", "list", "packages"}
	if !includeSystem {
		args = append(args, "-3")
	}
	out, stderr, code, err := m.runADBDevice(ctx, serial, args...)
	if err != nil || code != 0 {
		return nil, fmt.Errorf("pm list packages failed: %s %s (%v)", strings.TrimSpace(out), strings.TrimSpace(stderr), err)
	}
	seen := make(map[string]bool)
	var pkgs []InstalledPackage
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "package:") {
			continue
		}
		pkg := strings.TrimSpace(strings.TrimPrefix(line, "package:"))
		if ValidatePackageName(pkg) != nil || seen[pkg] {
			continue
		}
		seen[pkg] = true
		pkgs = append(pkgs, InstalledPackage{PackageName: pkg, IsSystem: includeSystem})
	}
	sort.Slice(pkgs, func(i, j int) bool { return pkgs[i].PackageName < pkgs[j].PackageName })
	return pkgs, nil
}

// PullPackageAPK pulls an installed Android package from a connected device into dstDir.
//   - Single-APK apps are pulled as `<dstDir>/<pkg>.apk`.
//   - Split-APK apps (Android App Bundles) are pulled and packaged into `<dstDir>/<pkg>.apks`
//     so BLADE's native split-APK inspector & installer can inspect them seamlessly.
func (m *Manager) PullPackageAPK(ctx context.Context, serial, pkg, dstDir string) (localPath string, splitCount int, err error) {
	if err := ValidateDeviceSerial(serial); err != nil {
		return "", 0, err
	}
	pkg = strings.TrimSpace(pkg)
	if err := ValidatePackageName(pkg); err != nil {
		return "", 0, err
	}
	if strings.TrimSpace(dstDir) == "" {
		return "", 0, fmt.Errorf("destination directory required")
	}
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return "", 0, err
	}

	out, stderr, code, runErr := m.runADBDevice(ctx, serial, "shell", "pm", "path", pkg)
	if runErr != nil || code != 0 {
		return "", 0, fmt.Errorf("pm path %s failed: %s %s (%v)", pkg, strings.TrimSpace(out), strings.TrimSpace(stderr), runErr)
	}
	var remotePaths []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "package:") {
			continue
		}
		rp := strings.TrimSpace(strings.TrimPrefix(line, "package:"))
		if rp != "" && strings.HasPrefix(rp, "/") && !strings.ContainsAny(rp, " \t\r\n;|&$`\"'") {
			remotePaths = append(remotePaths, rp)
		}
	}
	if len(remotePaths) == 0 {
		return "", 0, fmt.Errorf("no APK path found on device for package %s", pkg)
	}

	if len(remotePaths) == 1 {
		target := filepath.Join(dstDir, pkg+".apk")
		pOut, pErr, pCode, err := m.runADBDevice(ctx, serial, "pull", remotePaths[0], target)
		if err != nil || pCode != 0 {
			_ = os.Remove(target)
			return "", 0, fmt.Errorf("adb pull %s failed: %s %s (%v)", remotePaths[0], strings.TrimSpace(pOut), strings.TrimSpace(pErr), err)
		}
		return target, 1, nil
	}

	// Multiple split APKs -> pull into temporary directory and bundle as <pkg>.apks.
	tmpDir, err := os.MkdirTemp("", "blade-pull-apks-*")
	if err != nil {
		return "", 0, err
	}
	defer os.RemoveAll(tmpDir)

	var pulled []string
	for idx, rp := range remotePaths {
		name := filepath.Base(rp)
		if name == "" || name == "." || name == ".." || !strings.HasSuffix(strings.ToLower(name), ".apk") {
			name = fmt.Sprintf("split_%d.apk", idx)
		}
		dest := filepath.Join(tmpDir, name)
		if _, err := os.Stat(dest); err == nil {
			dest = filepath.Join(tmpDir, fmt.Sprintf("%d_%s", idx, name))
		}
		pOut, pErr, pCode, perr := m.runADBDevice(ctx, serial, "pull", rp, dest)
		if perr != nil || pCode != 0 {
			return "", 0, fmt.Errorf("adb pull split %s failed: %s %s (%v)", rp, strings.TrimSpace(pOut), strings.TrimSpace(pErr), perr)
		}
		pulled = append(pulled, dest)
	}

	bundlePath := filepath.Join(dstDir, pkg+".apks")
	if err := zipSplitAPKs(pulled, bundlePath); err != nil {
		_ = os.Remove(bundlePath)
		return "", 0, err
	}
	return bundlePath, len(pulled), nil
}

func zipSplitAPKs(files []string, dstZip string) error {
	f, err := os.Create(dstZip)
	if err != nil {
		return err
	}
	zw := zip.NewWriter(f)
	for _, p := range files {
		in, err := os.Open(p)
		if err != nil {
			zw.Close()
			f.Close()
			return err
		}
		w, err := zw.Create(filepath.Base(p))
		if err != nil {
			in.Close()
			zw.Close()
			f.Close()
			return err
		}
		_, copyErr := io.Copy(w, in)
		in.Close()
		if copyErr != nil {
			zw.Close()
			f.Close()
			return copyErr
		}
	}
	if err := zw.Close(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// BuildPreflightReport evaluates host toolchain, MITM proxy, device binding, and sample
// compatibility so the UI can show actionable onboarding checks before/during a mobile task.
func BuildPreflightReport(in PreflightInput) MobilePreflightReport {
	lookPath := in.LookPathFn
	if lookPath == nil {
		lookPath = exec.LookPath
	}

	var checks []PreflightCheckItem
	var warnings []string

	// 1) Host binaries
	adbOK := false
	if p, err := lookPath("adb"); err == nil && p != "" {
		adbOK = true
		checks = append(checks, PreflightCheckItem{Key: "adb", Label: "ADB 工具", Status: "ok", Detail: p})
	} else {
		checks = append(checks, PreflightCheckItem{Key: "adb", Label: "ADB 工具", Status: "warn", Detail: "未检测到 adb", ActionHint: "安装 android-tools-adb 以启用真机/模拟器控制"})
	}

	var decomp []string
	for _, bin := range []string{"jadx", "apktool"} {
		if _, err := lookPath(bin); err == nil {
			decomp = append(decomp, bin)
		}
	}
	if len(decomp) == 2 {
		checks = append(checks, PreflightCheckItem{Key: "decompile", Label: "反编译工具链", Status: "ok", Detail: strings.Join(decomp, " + ")})
	} else if len(decomp) == 1 {
		checks = append(checks, PreflightCheckItem{Key: "decompile", Label: "反编译工具链", Status: "warn", Detail: "仅检测到 " + decomp[0], ActionHint: "建议补全 jadx 与 apktool 以获得完整 Java/Smali 审计"})
	} else {
		checks = append(checks, PreflightCheckItem{Key: "decompile", Label: "反编译工具链", Status: "warn", Detail: "未检测到 jadx/apktool（将降级为纯 Go 静态解析）"})
	}

	if p, err := lookPath("frida"); err == nil && p != "" {
		checks = append(checks, PreflightCheckItem{Key: "frida", Label: "Frida CLI", Status: "ok", Detail: p})
	} else {
		checks = append(checks, PreflightCheckItem{Key: "frida", Label: "Frida CLI", Status: "info", Detail: "未检测到 frida（可选：绕过 SSL Pinning/签名 Hook 时需要）"})
	}

	// 2) MITM Traffic Proxy & CA
	if in.ProxyEnabled && in.CAReady {
		checks = append(checks, PreflightCheckItem{Key: "proxy", Label: "MITM 抓包代理", Status: "ok", Detail: in.ProxyAddr})
	} else if in.ProxyEnabled {
		checks = append(checks, PreflightCheckItem{Key: "proxy", Label: "MITM 抓包代理", Status: "warn", Detail: "代理已开启但根证书未就绪"})
	} else {
		checks = append(checks, PreflightCheckItem{Key: "proxy", Label: "MITM 抓包代理", Status: "error", Detail: "未开启 -proxy 流量录制代理", ActionHint: "启动 BLADE 时加上 -proxy 127.0.0.1:9899"})
	}

	// 3) Bound Device Readiness
	readyDyn := false
	if in.BoundDevice != nil {
		d := in.BoundDevice
		switch d.State {
		case "online":
			readyDyn = adbOK && in.ProxyEnabled
			checks = append(checks, PreflightCheckItem{
				Key:    "device",
				Label:  "绑定测试机",
				Status: "ok",
				Detail: fmt.Sprintf("%s (%s) · Android %s · %s", d.Model, d.Serial, d.OSVersion, map[bool]string{true: "Root", false: "非Root"}[d.Rooted]),
			})
		case "unauthorized":
			checks = append(checks, PreflightCheckItem{Key: "device", Label: "绑定测试机", Status: "error", Detail: d.Serial + " 未授权 USB 调试", ActionHint: "请在手机屏幕弹框中点击「始终允许 USB 调试」"})
		default:
			checks = append(checks, PreflightCheckItem{Key: "device", Label: "绑定测试机", Status: "error", Detail: fmt.Sprintf("%s 状态异常 (%s)", d.Serial, d.State), ActionHint: "检查数据线或无线 ADB 连接"})
		}

		// Platform mismatch check (e.g. IPA uploaded with Android device bound)
		if in.SamplePlatform == string(PlatformIOS) && d.Platform == PlatformAndroid {
			msg := "样本平台为 iOS (.ipa)，但当前绑定了 Android 设备：动态装包与 UI 操作将不可用（仍可做静态解析与 LAN 代理抓包）"
			warnings = append(warnings, msg)
			checks = append(checks, PreflightCheckItem{Key: "platform_match", Label: "样本与设备平台匹配", Status: "warn", Detail: msg})
		}

		// System CA & Proxy status on device
		if d.SystemCAStatus == "system_apex" || d.SystemCAStatus == "system_legacy" {
			checks = append(checks, PreflightCheckItem{Key: "device_ca", Label: "设备系统 CA", Status: "ok", Detail: d.SystemCAStatus})
		} else if d.Rooted {
			checks = append(checks, PreflightCheckItem{Key: "device_ca", Label: "设备系统 CA", Status: "warn", Detail: "尚未安装系统级 CA（Android 7+ 默认不信任用户证书）", ActionHint: "点击「一键准备环境」或「Root 装系统 CA」"})
		} else {
			checks = append(checks, PreflightCheckItem{Key: "device_ca", Label: "设备系统 CA", Status: "info", Detail: "设备非 Root，无法写入系统 CA 信任区（仅目标允许用户证书或使用 Frida 重打包时可解包 HTTPS）"})
		}

		if d.ProxyAddr != "" || (d.ProxyMode != "" && d.ProxyMode != "none") {
			checks = append(checks, PreflightCheckItem{Key: "device_proxy", Label: "设备代理链路", Status: "ok", Detail: fmt.Sprintf("%s %s", d.ProxyMode, d.ProxyAddr)})
		} else {
			checks = append(checks, PreflightCheckItem{Key: "device_proxy", Label: "设备代理链路", Status: "warn", Detail: "设备尚未配置代理", ActionHint: "点击「一键准备环境」自动配置 USB/透明代理"})
		}
	} else if strings.TrimSpace(in.DeviceSerial) != "" {
		checks = append(checks, PreflightCheckItem{Key: "device", Label: "绑定测试机", Status: "error", Detail: in.DeviceSerial + " 当前离线", ActionHint: "重新连接设备并刷新状态"})
	} else {
		checks = append(checks, PreflightCheckItem{Key: "device", Label: "绑定测试机", Status: "info", Detail: "未绑定测试机（当前为纯静态逆向 + 无头后端 API 模式）"})
	}

	// 4) Sample, Scope & Packer guidance
	if in.SampleCount == 0 {
		checks = append(checks, PreflightCheckItem{Key: "sample", Label: "应用安装包", Status: "warn", Detail: "尚未上传或从手机拉取样本", ActionHint: "上传 APK/IPA/WXAPKG，或在已绑定手机中直接「从手机拉取已装 APP」"})
	} else {
		checks = append(checks, PreflightCheckItem{Key: "sample", Label: "应用安装包", Status: "ok", Detail: fmt.Sprintf("已登记 %d 个样本 (%s)", in.SampleCount, in.SamplePlatform)})
	}

	if in.ScopeHostCount == 0 {
		msg := "尚未配置任务授权后端域名：静态提不出域名（或未确认）时，动态抓包发现业务域后请点击「加入授权范围」，否则无头 API 探测可能被作用域拦截"
		warnings = append(warnings, msg)
		checks = append(checks, PreflightCheckItem{Key: "scope", Label: "后端授权作用域", Status: "warn", Detail: "当前 0 个授权域名", ActionHint: "在静态候选域名中勾选业务域加入授权范围"})
	} else {
		checks = append(checks, PreflightCheckItem{Key: "scope", Label: "后端授权作用域", Status: "ok", Detail: fmt.Sprintf("已授权 %d 个业务域名/IP", in.ScopeHostCount)})
	}

	if len(in.Packers) > 0 {
		msg := fmt.Sprintf("检测到加固壳（%s）：静态反编译将受限，建议绑定 Root 测试机并走「透明分流 + Frida 动态抓包」路线", strings.Join(in.Packers, ", "))
		warnings = append(warnings, msg)
		checks = append(checks, PreflightCheckItem{Key: "packer", Label: "加固壳提示", Status: "warn", Detail: msg})
	}
	for _, fw := range in.Frameworks {
		if strings.EqualFold(fw, "Flutter") {
			msg := "检测到 Flutter 框架：Dart 网络栈默认无视系统代理，建议优先使用「透明分流 (iptables+QUIC)」+ `flutter_ssl_bypass` Frida 模块"
			warnings = append(warnings, msg)
			checks = append(checks, PreflightCheckItem{Key: "framework", Label: "跨端框架提示", Status: "info", Detail: msg})
			break
		}
	}

	ready := in.SampleCount > 0 || readyDyn
	return MobilePreflightReport{
		Ready:       ready,
		ReadyForDyn: readyDyn,
		Checks:      checks,
		Warnings:    warnings,
	}
}
