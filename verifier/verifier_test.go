package verifier

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestParseAndEvaluateGoalOracle(t *testing.T) {
	raw := json.RawMessage(`{
		"g1": {
			"description": "Retrieve admin flag",
			"status_codes": [200],
			"contains_all": ["FLAG{"],
			"regex": "FLAG\\{[A-Z0-9_]+\\}",
			"header_contains": {"Content-Type": "application/json"},
			"min_bytes": 10
		}
	}`)
	oracles, err := ParseGoalOracles(raw)
	if err != nil {
		t.Fatalf("ParseGoalOracles: %v", err)
	}
	o := oracles["g1"]
	if !o.HasMachineRules() {
		t.Fatalf("expected machine rules")
	}

	hdrs := http.Header{"Content-Type": []string{"application/json; charset=utf-8"}}
	if ok, reason := EvaluateOracle(o, 200, hdrs, []byte(`{"flag":"FLAG{ROUTE_A_OK}"}`)); !ok {
		t.Fatalf("expected oracle match, got reason=%q", reason)
	}
	if ok, _ := EvaluateOracle(o, 403, hdrs, []byte(`{"flag":"FLAG{ROUTE_A_OK}"}`)); ok {
		t.Fatalf("wrong status code must fail oracle")
	}
	if ok, _ := EvaluateOracle(o, 200, hdrs, []byte(`{"flag":"nope"}`)); ok {
		t.Fatalf("missing flag must fail oracle")
	}
}

func TestDoReplayHTTPAndHeaders(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Verify-Token") != "secret123" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("FLAG{TIER0_PASS}"))
	}))
	defer srv.Close()

	eng := New(Options{})
	rep, err := eng.doReplayHTTP(context.Background(), 0, 0, nil, "GET", srv.URL+"/secret", map[string]string{
		"X-Verify-Token": "secret123",
	}, "", false)
	if err != nil {
		t.Fatalf("doReplayHTTP: %v", err)
	}
	if rep.Status != 200 || string(rep.Body) != "FLAG{TIER0_PASS}" {
		t.Fatalf("unexpected replay response: status=%d body=%q", rep.Status, string(rep.Body))
	}
	o := GoalOracle{StatusCodes: []int{200}, ContainsAll: []string{"FLAG{TIER0_PASS}"}}
	if ok, reason := EvaluateOracle(o, rep.Status, rep.Headers, rep.Body); !ok {
		t.Fatalf("tier-0 oracle evaluation failed: %s", reason)
	}
}

func TestBuildHTTPClientBypassesExternalProxyForLoopback(t *testing.T) {
	proxyHits := 0
	badProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits++
		w.Header().Set("Proxy-Connection", "keep-alive")
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer badProxy.Close()

	localTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("LOCAL_OK"))
	}))
	defer localTarget.Close()

	eng := New(Options{
		ProxySnapshot: func(int64) (string, string) {
			return badProxy.URL, ""
		},
	})

	// Loopback target must bypass external egress proxy and succeed directly.
	rep, err := eng.doReplayHTTP(context.Background(), 1, 0, nil, "GET", localTarget.URL+"/login", nil, "", false)
	if err != nil {
		t.Fatalf("doReplayHTTP loopback failed: %v", err)
	}
	if rep.Status != 200 || string(rep.Body) != "LOCAL_OK" {
		t.Fatalf("expected 200 LOCAL_OK directly, got status=%d body=%q", rep.Status, string(rep.Body))
	}
	if proxyHits != 0 {
		t.Fatalf("expected 0 hits to external proxy for loopback target, got %d", proxyHits)
	}

	// Non-loopback target must still route through the external egress proxy.
	repExt, err := eng.doReplayHTTP(context.Background(), 1, 0, nil, "GET", "http://example.com/", nil, "", false)
	if err != nil {
		t.Fatalf("doReplayHTTP external failed: %v", err)
	}
	if proxyHits != 1 || repExt.Status != http.StatusBadGateway {
		t.Fatalf("expected external host to hit proxy (hits=%d status=%d)", proxyHits, repExt.Status)
	}
	if !isProxyOrGatewayFailure(repExt) {
		t.Fatalf("expected empty 502 with Proxy-Connection to be classified as proxy/gateway failure")
	}
}

func TestVerifierAppliesBrowserFingerprintAndWAFClassification(t *testing.T) {
	var seenUA string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenUA = r.Header.Get("User-Agent")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("OK"))
	}))
	defer srv.Close()

	eng := New(Options{MinHostInterval: -1})
	rep, err := eng.doReplayHTTP(context.Background(), 42, 0, nil, "GET", srv.URL+"/page", nil, "", false)
	if err != nil {
		t.Fatalf("doReplayHTTP: %v", err)
	}
	if rep.Status != 200 {
		t.Fatalf("unexpected status=%d", rep.Status)
	}
	if seenUA == "" || seenUA == "Go-http-client/1.1" {
		t.Fatalf("expected coherent browser User-Agent, got %q", seenUA)
	}

	// Verify WAF/429 classification vs normal app 403.
	if blocked, kind := classifyEnvBlock(&freshReplay{Status: 429, Body: []byte("slow down")}); !blocked || kind != "waf_rate_limit" {
		t.Fatalf("429 must classify as waf_rate_limit, got (%v,%q)", blocked, kind)
	}
	if blocked, kind := classifyEnvBlock(&freshReplay{Status: 403, Headers: http.Header{"Cf-Mitigated": []string{"challenge"}}, Body: []byte("Just a moment...")}); !blocked || kind != "waf_rate_limit" {
		t.Fatalf("Cloudflare 403 challenge must classify as waf_rate_limit, got (%v,%q)", blocked, kind)
	}
	if blocked, kind := classifyEnvBlock(&freshReplay{Status: 522, Body: []byte("Connection timed out")}); !blocked || kind != "proxy_gateway" {
		t.Fatalf("Cloudflare 522 must classify as proxy_gateway, got (%v,%q)", blocked, kind)
	}
	if blocked, kind := classifyEnvBlock(&freshReplay{Status: 403, Body: []byte(`{"error":"forbidden: cannot view other user's message"}`)}); blocked {
		t.Fatalf("normal app 403 must NOT be classified as WAF block, got (%v,%q)", blocked, kind)
	}
}
