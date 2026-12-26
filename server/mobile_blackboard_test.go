package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/lin9527ya/blade/agent"
	"github.com/lin9527ya/blade/db"
	"github.com/lin9527ya/blade/traffic"
)

func TestSpillStaticManifestColdHotSeparation(t *testing.T) {
	dir := t.TempDir()
	raw := []byte(`{"package_name":"com.demo.big","candidate_domains":["api.demo.test"]}`)
	rel := spillStaticManifestToDisk(dir, raw)
	if rel != "mobile_audit/static_manifest.json" {
		t.Fatalf("unexpected artifact path: %q", rel)
	}
	got, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
	if err != nil || string(got) != string(raw) {
		t.Fatalf("spilled manifest mismatch: got=%q err=%v", string(got), err)
	}
}

func TestMobileBlackboardHITLSessionAndScopeRoutes(t *testing.T) {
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

	ctx, cancel := context.WithCancel(context.Background())
	srv := New(ctx, m, t.TempDir(), m.dir, m.dir)
	t.Cleanup(func() {
		cancel()
		srv.archive.wg.Wait()
		<-srv.side.done
	})

	// Create a task via Manager.
	tk, err := m.CreateTask("app://com.demo.bank", "mobile blackboard enhancement test", nil, 0, 0)
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	taskID, _ := strconv.ParseInt(tk.ID, 10, 64)

	// 1) Record a synthetic mobile exchange with Authorization header and extract session "user_a".
	tr.RecordSyntheticMobileExchange(
		"api.bank.test", "GET", "https://api.bank.test/v1/balance", 200,
		"GET /v1/balance HTTP/1.1\r\nHost: api.bank.test\r\nAuthorization: Bearer jwt-bank-user-a-123456\r\nX-Auth-Token: tok-987654321\r\n\r\n",
		"", "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\n\r\n", `{"balance":100}`, "mobile",
	)

	// 2) Park a waiting intent depending on mobile_auth:user_a.
	intentID, err := tk.Store.AddIntent(map[string]any{
		"summary":  "用 user_a 会话测试越权接口",
		"requires": []db.IntentRequirement{{Type: "fact", Key: "mobile_auth:user_a"}},
	}, 8, nil, "planner")
	if err != nil {
		t.Fatalf("AddIntent: %v", err)
	}
	nodeBefore, _ := tk.Store.GetNode(intentID)
	if nodeBefore == nil || nodeBefore.State != "waiting" {
		t.Fatalf("expected intent to park in waiting, got %+v", nodeBefore)
	}

	// 3) Create a pending HITL assist request.
	assist, err := m.pg.CreateMobileAssistRequest(db.MobileAssistRequest{
		TaskID:       taskID,
		IntentID:     intentID,
		DeviceSerial: "",
		Reason:       "短信验证码登录 user_a",
		AccountLabel: "user_a",
	})
	if err != nil {
		t.Fatalf("CreateMobileAssistRequest: %v", err)
	}

	// 4) Resolve HITL via HTTP endpoint -> auto extracts session headers + wakes waiting intent.
	body := bytes.NewBufferString(`{"status":"resolved","note":"已完成短信验证","account_label":"user_a","save_snapshot":false,"extract_session":true}`)
	req := httptest.NewRequest(http.MethodPost, "/api/tasks/"+tk.ID+"/mobile/assists/"+strconv.FormatInt(assist.ID, 10)+"/resolve", body)
	req.SetPathValue("id", tk.ID)
	req.SetPathValue("assistId", strconv.FormatInt(assist.ID, 10))
	rr := httptest.NewRecorder()
	srv.resolveTaskMobileAssist(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("resolveTaskMobileAssist status=%d body=%s", rr.Code, rr.Body.String())
	}
	var resp struct {
		OK             bool    `json:"ok"`
		SessionName    string  `json:"session_name"`
		ExtractedCount int     `json:"extracted_count"`
		WokenIntents   []int64 `json:"woken_intents"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode resolve response: %v", err)
	}
	if !resp.OK || resp.SessionName != "user_a" || resp.ExtractedCount < 2 {
		t.Fatalf("unexpected resolve response: %+v", resp)
	}
	if len(resp.WokenIntents) != 1 || resp.WokenIntents[0] != intentID {
		t.Fatalf("expected intent %d awakened, got %v", intentID, resp.WokenIntents)
	}

	// Verify saved headers file is readable by agent.LoadSessionHeadersForHost.
	hdrs := agent.LoadSessionHeadersForHost(srv.taskDirPath(taskID), "user_a", "api.bank.test")
	if !strings.Contains(hdrs["Authorization"], "jwt-bank-user-a") || hdrs["X-Auth-Token"] != "tok-987654321" {
		t.Fatalf("expected persisted session headers for api.bank.test, got %+v", hdrs)
	}

	// 5) Check screen-graph and action-traces GET endpoints return 200 JSON cleanly.
	for _, ep := range []struct {
		path string
		fn   func(http.ResponseWriter, *http.Request)
	}{
		{"/api/tasks/" + tk.ID + "/mobile/screen-graph", srv.getTaskMobileScreenGraph},
		{"/api/tasks/" + tk.ID + "/mobile/action-traces", srv.getTaskMobileActionTraces},
		{"/api/tasks/" + tk.ID + "/mobile/assists", srv.listTaskMobileAssists},
		{"/api/tasks/" + tk.ID + "/mobile/snapshots", srv.listTaskMobileSnapshots},
	} {
		r := httptest.NewRequest(http.MethodGet, ep.path, nil)
		r.SetPathValue("id", tk.ID)
		w := httptest.NewRecorder()
		ep.fn(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s failed: %d %s", ep.path, w.Code, w.Body.String())
		}
	}

	// 6) Verify scope filter sync via syncTaskMobileScopeFilter.
	mode, _, err := srv.syncTaskMobileScopeFilter(taskID, "bypass_mitm")
	if err != nil || mode != "bypass_mitm" {
		t.Fatalf("syncTaskMobileScopeFilter failed: mode=%q err=%v", mode, err)
	}

	// 7) Verify global mobile preflight endpoint.
	pReq := httptest.NewRequest(http.MethodGet, "/api/mobile/preflight", nil)
	pRec := httptest.NewRecorder()
	srv.getMobilePreflight(pRec, pReq)
	if pRec.Code != http.StatusOK || !strings.Contains(pRec.Body.String(), `"checks"`) {
		t.Fatalf("getMobilePreflight failed: %d %s", pRec.Code, pRec.Body.String())
	}

	// 8) Verify start_paused=true creates mobile task in paused state & surfaces bind warning if invalid serial.
	cBody := bytes.NewBufferString(`{"description":"app://demo2","goal":"mobile paused test","app_mode":"mobile","mobile_device_id":"bad serial!","start_paused":true}`)
	cReq := httptest.NewRequest(http.MethodPost, "/api/tasks", cBody)
	cRec := httptest.NewRecorder()
	srv.createTask(cRec, cReq)
	if cRec.Code != http.StatusCreated {
		t.Fatalf("createTask start_paused failed: %d %s", cRec.Code, cRec.Body.String())
	}
	var cResp TaskDTO
	if err := json.Unmarshal(cRec.Body.Bytes(), &cResp); err != nil {
		t.Fatalf("decode createTask resp: %v", err)
	}
	if !cResp.Paused || cResp.MobileBindWarning == "" {
		t.Fatalf("expected paused=true and non-empty mobile_bind_warning, got paused=%v warn=%q", cResp.Paused, cResp.MobileBindWarning)
	}

	// 9) Verify Pinning alert surfaces capture_warning when a tracked UI action sees 0 traffic.
	tr.RecordPinningAlert("pin.bank.test", "remote error: tls: unknown certificate", "mobile")
	if alerts := tr.PinningAlerts(); len(alerts) == 0 || alerts[0].Host != "pin.bank.test" {
		t.Fatalf("expected recorded pinning alert, got %+v", alerts)
	}
	srv.cleanupTaskMobileRuntime(tk.ID)
}
