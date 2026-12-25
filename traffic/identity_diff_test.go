package traffic

import (
	"path/filepath"
	"testing"
)

func TestCrossIdentityDiffLeadsDetectsEscalationAndJSONParityWithoutRegex(t *testing.T) {
	tr, err := Open(filepath.Join(t.TempDir(), "traffic"), "127.0.0.1:0")
	if err != nil {
		t.Fatalf("new traffic: %v", err)
	}
	defer tr.Close()

	insert := func(id string, ts int64, host, method, tmpl string, status int, ct, reqHead, respBody string) {
		t.Helper()
		_, err := tr.db.Exec(`INSERT INTO exchanges(id, ts, host, method, url_template, url, status, content_type, req_len, resp_len, source, is_noise, path)
VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'web', 0, ?)`,
			id, ts, host, method, tmpl, "https://"+host+tmpl, status, ct, len(reqHead), len(respBody), tmpl)
		if err != nil {
			t.Fatalf("insert exchange %s: %v", id, err)
		}
		_, err = tr.db.Exec(`INSERT INTO exchange_bodies(id, req_head, resp_head, resp_body) VALUES(?, ?, '', ?)`,
			id, reqHead, []byte(respBody))
		if err != nil {
			t.Fatalf("insert body %s: %v", id, err)
		}
	}

	// 1. Status escalation: 403 anon vs 200 auth on /api/admin/users
	insert("ex-1", 100, "app.target.local", "GET", "/api/admin/users", 403, "application/json",
		"GET /api/admin/users HTTP/1.1\r\nHost: app.target.local\r\n", `{"error":"forbidden","code":403}`)
	insert("ex-2", 101, "app.target.local", "GET", "/api/admin/users", 200, "application/json",
		"GET /api/admin/users HTTP/1.1\r\nHost: app.target.local\r\nAuthorization: Bearer admin-tok\r\n", `{"users":[{"id":1}],"total":1}`)

	// 2. Unauth JSON parity: anon & auth both 200 with same non-error JSON top-level keys
	insert("ex-3", 102, "app.target.local", "GET", "/api/profile", 200, "application/json",
		"GET /api/profile HTTP/1.1\r\nHost: app.target.local\r\n", `{"id":1,"email":"a@b.com","role":"user"}`)
	insert("ex-4", 103, "app.target.local", "GET", "/api/profile", 200, "application/json",
		"GET /api/profile HTTP/1.1\r\nHost: app.target.local\r\nCookie: sid=xyz123\r\n", `{"id":2,"email":"b@b.com","role":"admin"}`)

	// 3. Static JS asset must be ignored even across identities.
	insert("ex-5", 104, "app.target.local", "GET", "/static/app.js", 200, "application/javascript",
		"GET /static/app.js HTTP/1.1\r\n", "console.log('static asset body content');")
	insert("ex-6", 105, "app.target.local", "GET", "/static/app.js", 200, "application/javascript",
		"GET /static/app.js HTTP/1.1\r\nCookie: sid=xyz123\r\n", "console.log('static asset body content');")

	// 4. Error-only JSON envelopes returning 200 must be ignored.
	insert("ex-7", 106, "app.target.local", "GET", "/api/err-only", 200, "application/json",
		"GET /api/err-only HTTP/1.1\r\n", `{"error":"denied","code":403,"message":"no"}`)
	insert("ex-8", 107, "app.target.local", "GET", "/api/err-only", 200, "application/json",
		"GET /api/err-only HTTP/1.1\r\nCookie: sid=other\r\n", `{"error":"denied","code":403,"message":"no"}`)

	// 5. Out-of-scope host must be strictly excluded.
	insert("ex-9", 108, "other.external.local", "GET", "/api/secret", 403, "application/json",
		"GET /api/secret HTTP/1.1\r\n", `{"error":"nope","code":403}`)
	insert("ex-10", 109, "other.external.local", "GET", "/api/secret", 200, "application/json",
		"GET /api/secret HTTP/1.1\r\nAuthorization: Bearer x\r\n", `{"secret":"123","owner":"root"}`)

	leads, err := tr.CrossIdentityDiffLeads([]string{"app.target.local"}, 8)
	if err != nil {
		t.Fatalf("CrossIdentityDiffLeads: %v", err)
	}
	if len(leads) != 2 {
		t.Fatalf("expected exactly 2 structural leads, got %d: %+v", len(leads), leads)
	}

	byKind := map[string]IdentityDiffLead{}
	for _, l := range leads {
		byKind[l.Kind] = l
	}
	esc, ok := byKind["status_escalation"]
	if !ok || esc.Endpoint != "/api/admin/users" || esc.RefExchangeID != "ex-1" || esc.AltExchangeID != "ex-2" {
		t.Fatalf("unexpected status_escalation lead: %+v", esc)
	}
	par, ok := byKind["unauth_json_parity"]
	if !ok || par.Endpoint != "/api/profile" || len(par.SharedJSONKeys) != 3 {
		t.Fatalf("unexpected unauth_json_parity lead: %+v", par)
	}
}
