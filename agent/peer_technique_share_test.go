package agent

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lin9527ya/blade/db"
)

func TestRecordTechniqueSharesSessionAndNotifiesPeers(t *testing.T) {
	tools, ts, seed := newToolWorker(t)
	taskRoot := filepath.Join(t.TempDir(), "tasks", "42")
	tools.SetTaskRoot(taskRoot)
	tools.SetRunDir(filepath.Join(taskRoot, "i1"))
	tools.SetOwnerIntent(seed)

	var gotEvs []PeerTechniqueEvent
	tools.SetNotifyPeerTechnique(func(ev PeerTechniqueEvent) {
		gotEvs = append(gotEvs, ev)
	})

	out := callTool(t, tools.WorkerTools(), "record_technique", `{
		"title": "Cloudflare 挑战绕过并共享 cf_bypass 会话",
		"barriers": ["waf", "captcha"],
		"technique_key": "cf-turnstile-bypass",
		"steps": "通过浏览器过 Turnstile 拿到 cf_clearance，写入共享 session=cf_bypass",
		"evidence": "原始请求 403 Just a moment -> 带 cf_clearance 后 200 OK",
		"session": "cf_bypass",
		"host": "target.example",
		"headers": {
			"User-Agent": "Mozilla/5.0 CF-Matched",
			"Cookie": "cf_clearance=super_secret_token_value; __cf_bm=bm_secret"
		}
	}`)
	var resp map[string]any
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		t.Fatalf("unmarshal record_technique output: %v\n%s", err, out)
	}
	if resp["peer_broadcasted"] != true || resp["session"] != "cf_bypass" || resp["session_saved"] != true {
		t.Fatalf("unexpected record_technique response: %+v", resp)
	}
	if len(gotEvs) != 1 {
		t.Fatalf("expected 1 PeerTechniqueEvent, got %d", len(gotEvs))
	}
	ev := gotEvs[0]
	if ev.SourceIntentID != seed || ev.FactID <= 0 || ev.Session != "cf_bypass" || ev.Host != "target.example" {
		t.Fatalf("unexpected PeerTechniqueEvent: %+v", ev)
	}

	// Shared sessions listing exposes names only (never secret cookie values).
	sessions := ListSharedSessions(taskRoot)
	if len(sessions) != 1 || sessions[0].Name != "cf_bypass" {
		t.Fatalf("expected cf_bypass in ListSharedSessions, got %+v", sessions)
	}
	sessRendered := renderWorkerSharedSessions(taskRoot)
	for _, want := range []string{"cf_bypass", "cf_clearance", "User-Agent", "target.example"} {
		if !strings.Contains(sessRendered, want) {
			t.Fatalf("renderWorkerSharedSessions missing %q:\n%s", want, sessRendered)
		}
	}
	if strings.Contains(sessRendered, "super_secret_token_value") {
		t.Fatalf("renderWorkerSharedSessions must never leak secret cookie values:\n%s", sessRendered)
	}

	// An independent sibling intent receives the technique via ScopedWorkerContext.
	peerIntent, err := ts.AddIntent(map[string]any{"summary": "同伴独立扫描 API"}, 6, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	scoped, err := ts.ScopedWorkerContext(peerIntent, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	rendered := renderWorkerScopedContext(scoped)
	for _, want := range []string{
		"本任务同伴已验证绕过/实操技巧",
		"Cloudflare 挑战绕过并共享 cf_bypass 会话",
		`session="cf_bypass"`,
	} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("renderWorkerScopedContext missing %q:\n%s", want, rendered)
		}
	}
}

func TestHTTPRequestBroadcastsClearanceCookieSessionToPeers(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cf":
			http.SetCookie(w, &http.Cookie{Name: "cf_clearance", Value: "tok123", Path: "/"})
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("passed"))
		default:
			http.SetCookie(w, &http.Cookie{Name: "_ga", Value: "GA1.2.3", Path: "/"})
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("analytics"))
		}
	}))
	defer srv.Close()

	tools, _, seed := newToolWorker(t)
	taskRoot := filepath.Join(t.TempDir(), "tasks", "99")
	tools.SetTaskRoot(taskRoot)
	tools.SetRunDir(filepath.Join(taskRoot, "i1"))
	tools.SetOwnerIntent(seed)

	var evs []PeerTechniqueEvent
	tools.SetNotifyPeerTechnique(func(ev PeerTechniqueEvent) {
		evs = append(evs, ev)
	})

	// Non-auth analytics cookie should NOT spam peers.
	_ = callTool(t, tools.WorkerTools(), "http_request", `{"url":"`+srv.URL+`/ga","session":"ga_sess"}`)
	if len(evs) != 0 {
		t.Fatalf("analytics cookie must not trigger peer broadcast, got %+v", evs)
	}

	// Clearance cookie MUST notify running peers.
	_ = callTool(t, tools.WorkerTools(), "http_request", `{"url":"`+srv.URL+`/cf","session":"cf_live"}`)
	if len(evs) != 1 || evs[0].Session != "cf_live" || evs[0].SourceIntentID != seed {
		t.Fatalf("expected clearance cookie broadcast, got %+v", evs)
	}
	if !strings.Contains(strings.Join(evs[0].CookieNames, ","), "cf_clearance") {
		t.Fatalf("expected cf_clearance in event cookies: %+v", evs[0])
	}
	_ = db.KindFact
}
