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
