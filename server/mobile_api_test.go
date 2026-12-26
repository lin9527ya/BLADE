package server

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"

	actool "github.com/lin9527ya/Norma/tool"
	"github.com/lin9527ya/blade/agent"
	"github.com/lin9527ya/blade/db"
	"github.com/lin9527ya/blade/traffic"
)

func buildMinimalTestAPK(t *testing.T) []byte {
	t.Helper()
	// Plain XML AndroidManifest.xml inside a valid ZIP is accepted by ParseAndroidManifest and hasZIPMagic.
	manifest := `<?xml version="1.0" encoding="utf-8"?>
<manifest package="com.test.mobileapp" versionCode="7" versionName="1.0.7">
  <uses-sdk minSdkVersion="24" targetSdkVersion="34"/>
  <uses-permission name="android.permission.CAMERA"/>
  <application label="MobileTest" debuggable="true" usesCleartextTraffic="true">
    <activity name="com.test.mobileapp.DeepActivity" exported="true">
      <intent-filter>
        <data scheme="mtest" host="api.mobile-target.cn"/>
      </intent-filter>
    </activity>
  </application>
</manifest>`
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(name string, data []byte) {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	add("AndroidManifest.xml", []byte(manifest))
	add("lib/arm64-v8a/libflutter.so", []byte("ELF"))
	add("classes.dex", []byte("https://api.mobile-target.cn/v1/profile"))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	// Avoid unused imports warnings even if utf16/binary unused in plain manifest helper.
	_ = binary.LittleEndian
	_ = utf16.Encode
	return buf.Bytes()
}

func TestAppUploadCreateTaskAndDynamicToolGating(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		if m == nil {
			t.Skipf("PG unavailable (%v)", err)
		}
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	// Open traffic store/CA without starting go-mitmproxy's attackerListener loop
	// (upstream go-mitmproxy@v1.9.2 attackerListener.Close is a no-op under goleak).
	tr, err := traffic.Open(filepath.Join(m.dir, "traffic"), "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.traffic = tr
	m.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	srv := New(ctx, m, t.TempDir(), m.dir, m.dir)
	t.Cleanup(func() {
		cancel()
		srv.archive.wg.Wait()
		<-srv.side.done
	})

	// 1. Upload APK to staging via streaming /api/apps/upload
	apkBytes := buildMinimalTestAPK(t)
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", "demo-app.apk")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(fw, bytes.NewReader(apkBytes)); err != nil {
		t.Fatal(err)
	}
	_ = mw.Close()

	req := httptest.NewRequest(http.MethodPost, "/api/apps/upload?scope=staging&id=draft-test-1", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rr := httptest.NewRecorder()
	srv.appUpload(rr, req)
	if rr.Code != 200 {
		t.Fatalf("appUpload status=%d body=%s", rr.Code, rr.Body.String())
	}
	var upResp struct {
		Primary struct {
			SamplePath string `json:"sample_path"`
			Manifest   struct {
				PackageName    string   `json:"package_name"`
				Frameworks     []string `json:"frameworks"`
				StaticFindings []struct {
					ID       string `json:"id"`
					Severity string `json:"severity"`
				} `json:"static_findings"`
			} `json:"manifest"`
		} `json:"primary"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &upResp); err != nil {
		t.Fatal(err)
	}
	if upResp.Primary.Manifest.PackageName != "com.test.mobileapp" || !slices.Contains(upResp.Primary.Manifest.Frameworks, "Flutter") || len(upResp.Primary.Manifest.StaticFindings) == 0 {
		t.Fatalf("unexpected upload inspect result (expected static_findings): %+v", upResp)
	}

	// 2. Create mobile task without binding a device -> mobile_* tools must be dynamically hidden!
	createPayload, _ := json.Marshal(map[string]any{
		"name":             "Mobile Integration Test",
		"description":      "Mobile APP test",
		"goal":             "Verify mobile flow",
		"app_mode":         "mobile",
		"app_sample_paths": []string{upResp.Primary.SamplePath},
		"app_extra_hosts":  []string{"api.mobile-target.cn"},
	})
	creq := httptest.NewRequest(http.MethodPost, "/api/tasks", bytes.NewReader(createPayload))
	crr := httptest.NewRecorder()
	srv.createTask(crr, creq)
	if crr.Code != 201 {
		t.Fatalf("createTask status=%d body=%s", crr.Code, crr.Body.String())
	}
	var created TaskDTO
	if err := json.Unmarshal(crr.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.DeleteTask(created.ID, DeleteTaskOptions{DeleteAssets: true, DeleteFiles: true}) })

	if created.AppMode != "mobile" || created.AppPackageName != "com.test.mobileapp" {
		t.Fatalf("unexpected created task DTO: app_mode=%s pkg=%s", created.AppMode, created.AppPackageName)
	}

	// Verify TaskMobileInfo reports hasApp=true, hasDevice=false and WorkerTools excludes mobile_* when no device bound.
	tid, _ := parsePositiveInt64(created.ID)
	summary, hasApp, hasDev := agent.TaskMobileInfo(tid)
	if !hasApp || hasDev || summary == "" {
		t.Fatalf("TaskMobileInfo mismatch: hasApp=%v hasDev=%v summary=%q", hasApp, hasDev, summary)
	}

	ts := agent.NewToolSet(nil, "")
	workerBase := append(ts.WorkerTools(), actool.DefaultTools()...)
	workerCtx := agent.WithRunInfo(ctx, agent.RunInfo{TaskID: tid, ExplorationID: created.ExplorationID})
	unboundResolved := agent.ToolResolve(workerCtx, "worker", workerBase)
	for _, tl := range unboundResolved {
		if tl.Name() == "mobile_device_status" || tl.Name() == "mobile_frida_hook" {
			t.Fatalf("tool %s leaked when no mobile device is bound", tl.Name())
		}
	}

	// 3. Bind a mock mobile device -> mobile_* tools dynamically activate!
	bindBody, _ := json.Marshal(map[string]any{"serial": "192.168.10.55:5555", "proxy_mode": "usb_reverse"})
	breq := httptest.NewRequest(http.MethodPost, "/api/tasks/"+created.ID+"/mobile/bind", bytes.NewReader(bindBody))
	breq.SetPathValue("id", created.ID)
	brr := httptest.NewRecorder()
	srv.bindTaskMobileDevice(brr, breq)
	if brr.Code != 200 {
		t.Fatalf("bindTaskMobileDevice status=%d body=%s", brr.Code, brr.Body.String())
	}

	boundResolved := agent.ToolResolve(workerCtx, "worker", workerBase)
	foundMobile := false
	for _, tl := range boundResolved {
		if tl.Name() == "mobile_frida_hook" {
			foundMobile = true
			break
		}
	}
	if !foundMobile {
		t.Fatal("expected mobile_frida_hook dynamically exposed when device is bound")
	}

	// 4. Verify CA endpoint & LAN MobileProxy dynamic toggle
	caReq := httptest.NewRequest(http.MethodGet, "/api/traffic/ca?fmt=mobileconfig", nil)
	caRR := httptest.NewRecorder()
	srv.getTrafficCA(caRR, caReq)
	if caRR.Code != 200 || !bytes.Contains(caRR.Body.Bytes(), []byte("com.apple.security.root")) {
		t.Fatalf("CA mobileconfig endpoint failed: code=%d body=%s", caRR.Code, caRR.Body.String())
	}

	mpStartBody := []byte(`{"action":"start","listen_addr":"127.0.0.1:0"}`)
	mpStartReq := httptest.NewRequest(http.MethodPost, "/api/traffic/mobile-proxy", bytes.NewReader(mpStartBody))
	mpStartRR := httptest.NewRecorder()
	srv.controlTrafficMobileProxy(mpStartRR, mpStartReq)
	if mpStartRR.Code != 200 {
		t.Fatalf("controlTrafficMobileProxy start status=%d body=%s", mpStartRR.Code, mpStartRR.Body.String())
	}
	var mpInfo struct {
		Enabled bool   `json:"enabled"`
		CAToken string `json:"ca_token"`
	}
	if err := json.Unmarshal(mpStartRR.Body.Bytes(), &mpInfo); err != nil {
		t.Fatal(err)
	}
	if !mpInfo.Enabled || mpInfo.CAToken == "" {
		t.Fatalf("expected enabled LAN proxy + ca_token, got %+v", mpInfo)
	}

	mpStopReq := httptest.NewRequest(http.MethodPost, "/api/traffic/mobile-proxy", bytes.NewReader([]byte(`{"action":"stop"}`)))
	mpStopRR := httptest.NewRecorder()
	srv.controlTrafficMobileProxy(mpStopRR, mpStopReq)
	if mpStopRR.Code != 200 {
		t.Fatalf("controlTrafficMobileProxy stop status=%d body=%s", mpStopRR.Code, mpStopRR.Body.String())
	}

	// 5. Verify static-audit refresh endpoint & transparent bridge start/stop (clean under goleak)
	saReq := httptest.NewRequest(http.MethodPost, "/api/tasks/"+created.ID+"/mobile/static-audit", bytes.NewReader([]byte(`{}`)))
	saReq.SetPathValue("id", created.ID)
	saRR := httptest.NewRecorder()
	srv.handleTaskMobileStaticAudit(saRR, saReq)
	if saRR.Code != 200 || !bytes.Contains(saRR.Body.Bytes(), []byte("manifest-debuggable")) {
		t.Fatalf("handleTaskMobileStaticAudit failed: code=%d body=%s", saRR.Code, saRR.Body.String())
	}
	tpPort, err := m.StartTransparentProxy()
	if err != nil || tpPort <= 0 {
		t.Fatalf("StartTransparentProxy failed: port=%d err=%v", tpPort, err)
	}
	if err := m.StopTransparentProxy(); err != nil {
		t.Fatalf("StopTransparentProxy failed: %v", err)
	}

	// Also ensure db.TaskHasMobileDevice returns false for bogus/web task.
	webTask, werr := m.CreateTaskWithOptions("Web target", "scan web", db.TaskCreateOptions{})
	if werr != nil {
		t.Fatal(werr)
	}
	t.Cleanup(func() { _, _ = m.DeleteTask(webTask.ID, DeleteTaskOptions{}) })
	wtid, _ := parsePositiveInt64(webTask.ID)
	if m.pg.TaskHasMobileDevice(wtid) {
		t.Fatal("web task unexpectedly reported mobile device")
	}
}

func parsePositiveInt64(s string) (int64, error) {
	var n int64
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, nil
		}
		n = n*10 + int64(r-'0')
	}
	return n, nil
}

func TestMobileUSBDynamicCaptureFlow(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		if m == nil {
			t.Skipf("PG unavailable (%v)", err)
		}
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	tr, err := traffic.Open(filepath.Join(m.dir, "traffic"), "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.traffic = tr
	m.mu.Unlock()
	if m.TrafficEnabled() {
		t.Fatal("expected global traffic_capture to remain off by default")
	}
	ctx, cancel := context.WithCancel(context.Background())
	srv := New(ctx, m, t.TempDir(), m.dir, m.dir)
	t.Cleanup(func() {
		cancel()
		srv.archive.wg.Wait()
		<-srv.side.done
	})

	// Create one mobile task (bound to a USB device) and one normal Web task.
	mobTask, err := m.CreateTaskWithOptions("app://usb.demo", "USB dynamic test", db.TaskCreateOptions{AppMode: "mobile"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.DeleteTask(mobTask.ID, DeleteTaskOptions{}) })
	webTask, err := m.CreateTaskWithOptions("https://web.demo", "Web test", db.TaskCreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.DeleteTask(webTask.ID, DeleteTaskOptions{}) })

	mobTID, _ := parsePositiveInt64(mobTask.ID)
	webTID, _ := parsePositiveInt64(webTask.ID)
	if err := m.pg.BindTaskMobileDevice(mobTID, "usb-phone-1", "usb_reverse"); err != nil {
		t.Fatal(err)
	}
	_ = m.Mobile().BindTask(mobTID, "usb-phone-1")

	// 1) P0-1: Mobile-bound task gets traffic_search/traffic_get/traffic_blob even when
	// global traffic_capture=false, while normal Web task does NOT.
	mobCtx := agent.WithRunInfo(context.Background(), agent.RunInfo{TaskID: mobTID})
	mobAug, _, mobCleanup := agent.ToolAugment(mobCtx, "worker")
	if mobCleanup != nil {
		defer mobCleanup()
	}
	mobResolved := agent.ToolResolve(mobCtx, "worker", mobAug)
	hasTrafficSearch := false
	for _, tl := range mobResolved {
		if tl.Name() == "traffic_search" {
			hasTrafficSearch = true
			break
		}
	}
	if !hasTrafficSearch {
		t.Fatal("expected mobile-bound task worker to receive traffic_search when -proxy is running and global capture is off")
	}

	webCtx := agent.WithRunInfo(context.Background(), agent.RunInfo{TaskID: webTID})
	webAug, _, webCleanup := agent.ToolAugment(webCtx, "worker")
	if webCleanup != nil {
		defer webCleanup()
	}
	webResolved := agent.ToolResolve(webCtx, "worker", webAug)
	for _, tl := range webResolved {
		if tl.Name() == "traffic_search" {
			t.Fatal("normal web task must NOT receive traffic_search when global capture is off")
		}
	}

	// 2) P1-1: getTaskMobileState includes capture_stats, and verify-capture returns JSON report.
	stReq := httptest.NewRequest(http.MethodGet, "/api/tasks/"+mobTask.ID+"/mobile/state?omit_report=1", nil)
	stReq.SetPathValue("id", mobTask.ID)
	stRR := httptest.NewRecorder()
	srv.getTaskMobileState(stRR, stReq)
	if stRR.Code != http.StatusOK {
		t.Fatalf("getTaskMobileState failed: %d %s", stRR.Code, stRR.Body.String())
	}
	var stResp struct {
		CaptureStats struct {
			ProxyRunning        bool `json:"proxy_running"`
			TrafficToolsEnabled bool `json:"traffic_tools_enabled"`
		} `json:"capture_stats"`
	}
	if err := json.Unmarshal(stRR.Body.Bytes(), &stResp); err != nil {
		t.Fatal(err)
	}
	if !stResp.CaptureStats.ProxyRunning || !stResp.CaptureStats.TrafficToolsEnabled {
		t.Fatalf("unexpected capture_stats: %+v", stResp.CaptureStats)
	}

	vcReq := httptest.NewRequest(http.MethodPost, "/api/tasks/"+mobTask.ID+"/mobile/verify-capture", nil)
	vcReq.SetPathValue("id", mobTask.ID)
	vcRR := httptest.NewRecorder()
	srv.verifyTaskMobileCapture(vcRR, vcReq)
	if vcRR.Code != http.StatusOK || !strings.Contains(vcRR.Body.String(), `"diagnosis"`) {
		t.Fatalf("verifyTaskMobileCapture failed: %d %s", vcRR.Code, vcRR.Body.String())
	}

	// 2b) Agent tool actions: mobile_proxy_ctrl(verify_capture) and mobile_app_ctrl(pull_app validation).
	bridge := &mobileBridgeAdapter{s: srv}
	vcToolOut, vcToolErr := bridge.ProxyControl(context.Background(), mobTID, "verify_capture", "")
	if vcToolErr != nil || !strings.Contains(vcToolOut, `"diagnosis"`) || !strings.Contains(vcToolOut, `"proxy_running":true`) {
		t.Fatalf("ProxyControl(verify_capture) failed: out=%q err=%v", vcToolOut, vcToolErr)
	}
	if _, err := bridge.AppControl(context.Background(), mobTID, "pull_app", "", ""); err == nil || !strings.Contains(err.Error(), "list_packages") {
		t.Fatalf("expected pull_app without package to return actionable error, got %v", err)
	}

	// 3) P0-1 nil-traffic guard: enable_usb MUST fail cleanly when -proxy is not running.
	m.mu.Lock()
	m.traffic = nil
	m.mu.Unlock()
	t.Cleanup(func() { _ = tr.Close() })
	if _, err := (&mobileBridgeAdapter{s: srv}).ProxyControl(context.Background(), mobTID, "enable_usb", ""); err == nil || !strings.Contains(err.Error(), "-proxy") {
		t.Fatalf("expected enable_usb to reject missing -proxy, got err=%v", err)
	}
}
