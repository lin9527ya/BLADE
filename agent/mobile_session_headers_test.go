package agent

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"
)

func TestMobileSessionHeadersBridgeInDoHTTP(t *testing.T) {
	var gotAuth, gotCustom, gotCookie string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotCustom = r.Header.Get("X-Auth-Token")
		gotCookie = r.Header.Get("Cookie")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	taskRoot := filepath.Join(t.TempDir(), "tasks", "42")
	runDir := filepath.Join(taskRoot, "i100")

	// Save mobile extracted headers + cookie for user_a.
	savedPath, err := SaveSessionHeaders(taskRoot, "user_a", u.Hostname(), map[string]string{
		"Authorization": "Bearer mobile-jwt-user-a",
		"X-Auth-Token":  "tok-user-a-999",
		"Cookie":        "sid=abc123; role=member",
	})
	if err != nil || savedPath == "" {
		t.Fatalf("SaveSessionHeaders failed: path=%q err=%v", savedPath, err)
	}

	names := ListSavedSessionNames(taskRoot)
	if len(names) != 1 || names[0] != "user_a" {
		t.Fatalf("ListSavedSessionNames unexpected: %v", names)
	}

	ts := &ToolSet{runDir: runDir, taskRoot: taskRoot}
	jar := newJarStore(ts.sessionJarPath("user_a"))

	// 1) Request with session="user_a" automatically injects Authorization, X-Auth-Token, and Cookie.
	res := ts.doHTTP(context.Background(), httpArgs{
		URL:     srv.URL + "/api/v1/orders",
		Session: "user_a",
	}, jar)
	if res.Err != nil || res.Status != 200 {
		t.Fatalf("doHTTP with mobile session failed: status=%d err=%v", res.Status, res.Err)
	}
	if gotAuth != "Bearer mobile-jwt-user-a" || gotCustom != "tok-user-a-999" {
		t.Fatalf("expected injected mobile auth headers, got auth=%q custom=%q", gotAuth, gotCustom)
	}
	if gotCookie == "" {
		t.Fatalf("expected synced cookie from mobile session")
	}

	// 2) Explicit headers override session headers cleanly.
	gotAuth, gotCustom = "", ""
	res2 := ts.doHTTP(context.Background(), httpArgs{
		URL:     srv.URL + "/api/v1/orders",
		Session: "user_a",
		Headers: "Authorization: Bearer explicit-override",
	}, jar)
	if res2.Err != nil || res2.Status != 200 {
		t.Fatalf("doHTTP override failed: %v", res2.Err)
	}
	if gotAuth != "Bearer explicit-override" || gotCustom != "tok-user-a-999" {
		t.Fatalf("expected explicit Authorization override + retained X-Auth-Token, got auth=%q custom=%q", gotAuth, gotCustom)
	}
}
