package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"encoding/json"

	"github.com/lin9527ya/blade/db"
)

func TestResolveEffortPrecedence(t *testing.T) {
	p := &db.LLMProfile{ID: 7, ReasoningEffort: "low"}
	cases := []struct {
		name       string
		agentKey   string
		overrides  map[int64]string
		wantEffort string
		wantSource effortSource
	}{
		{"override wins", "worker", map[int64]string{7: "high"}, "high", effortSourceOverride},
		{"invalid override ignored", "worker", map[int64]string{7: "bogus"}, "low", effortSourceProfile},
		{"empty agent ignores override", "", map[int64]string{7: "high"}, "low", effortSourceProfile},
		{"profile fallback", "planner", nil, "low", effortSourceProfile},
		{"unset", "worker", nil, "", effortSourceUnset},
	}
	for _, c := range cases {
		p.ReasoningEffort = "low"
		if c.name == "unset" {
			p.ReasoningEffort = ""
		}
		effort, source := ResolveEffort(c.agentKey, p, c.overrides)
		if effort != c.wantEffort || source != c.wantSource {
			t.Errorf("%s: effort=%q source=%q want %q/%q", c.name, effort, source, c.wantEffort, c.wantSource)
		}
	}
	if effort, source := ResolveEffort("worker", nil, nil); effort != "" || source != effortSourceUnset {
		t.Fatalf("nil profile=%q/%q", effort, source)
	}
}

func TestAgentEffortOverrideAPIAndProviderCache(t *testing.T) {
	m := openLifecycleTestManager(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	s := New(ctx, m, t.TempDir(), t.TempDir(), t.TempDir())
	pid, err := m.pg.SaveProfile(&db.LLMProfile{Name: "effort-profile", Format: "openai", BaseURL: "https://effort.invalid/v1", Model: "gpt-test", APIKey: "sk-effort-test", ReasoningEffort: "low"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = m.pg.Exec(`DELETE FROM agent_profile_effort_overrides WHERE profile_id=$1`, pid)
		_ = m.pg.DeleteProfile(pid)
	})

	req := httptest.NewRequest(http.MethodPut, fmt.Sprintf("/api/agents/worker/llm-effort-overrides/%d", pid), strings.NewReader(`{"reasoning_effort":"high"}`))
	req.SetPathValue("key", "worker")
	req.SetPathValue("profile_id", fmt.Sprint(pid))
	rec := httptest.NewRecorder()
	s.pgSaveAgentEffortOverride(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT status=%d body=%s", rec.Code, rec.Body.String())
	}
	ov, ok, err := m.pg.EffortOverride("worker", pid)
	if err != nil || !ok || ov.ReasoningEffort != "high" {
		t.Fatalf("override=%+v ok=%v err=%v", ov, ok, err)
	}

	prov, cfg, ok := s.providerForAgent(pid, "worker")
	if !ok || cfg.ReasoningEffort != "high" {
		t.Fatalf("provider ok=%v effort=%q", ok, cfg.ReasoningEffort)
	}
	prov2, cfg2, ok2 := s.providerForAgent(pid, "worker")
	if !ok2 || cfg2.ReasoningEffort != "high" || prov != prov2 {
		t.Fatalf("cache miss or wrong effort: ok=%v effort=%q same=%v", ok2, cfg2.ReasoningEffort, prov == prov2)
	}
	if cached := len(s.providers.byProfileEffort); cached != 1 {
		t.Fatalf("effort provider cache entries=%d", cached)
	}
	prof, _ := m.pg.ProfileByID(pid)
	if rp := s.routeProfileForAgent(prof, "worker"); rp == nil || rp.Effort != "high" || rp.EffortSource != "override" {
		t.Fatalf("route effort=%+v", rp)
	}
	// A different agent without an override shares the profile-level provider.
	baseProv, baseCfg, ok := s.providerForAgent(pid, "planner")
	if !ok || baseCfg.ReasoningEffort != "low" || baseProv == prov {
		t.Fatalf("base provider ok=%v effort=%q sameAsOverride=%v", ok, baseCfg.ReasoningEffort, baseProv == prov)
	}

	// GET projection shows profile value, override and effective source.
	req = httptest.NewRequest(http.MethodGet, "/api/agents/worker/llm-effort-overrides", nil)
	req.SetPathValue("key", "worker")
	rec = httptest.NewRecorder()
	s.pgAgentEffortOverrides(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out agentEffortOverridesDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, p := range out.Profiles {
		if p.ProfileID == pid {
			found = true
			if p.ProfileEffort != "low" || p.Effort != "high" || p.Source != "override" {
				t.Fatalf("profile effort=%+v", p)
			}
		}
	}
	if !found {
		t.Fatalf("profile not in projection: %+v", out.Profiles)
	}

	// DELETE clears; provider cache is invalidated by the config path, and the
	// override row is gone.
	req = httptest.NewRequest(http.MethodDelete, fmt.Sprintf("/api/agents/worker/llm-effort-overrides/%d", pid), nil)
	req.SetPathValue("key", "worker")
	req.SetPathValue("profile_id", fmt.Sprint(pid))
	rec = httptest.NewRecorder()
	s.pgDeleteAgentEffortOverride(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE status=%d body=%s", rec.Code, rec.Body.String())
	}
	if _, ok, _ := m.pg.EffortOverride("worker", pid); ok {
		t.Fatal("override row still exists")
	}
	if cached := len(s.providers.byProfileEffort); cached != 0 {
		t.Fatalf("effort provider cache not invalidated: %d", cached)
	}
}

func TestAgentEffortOverrideRejectsInvalidValue(t *testing.T) {
	m := openLifecycleTestManager(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	s := New(ctx, m, t.TempDir(), t.TempDir(), t.TempDir())
	pid, err := m.pg.SaveProfile(&db.LLMProfile{Name: "effort-invalid", Format: "openai", Model: "m", APIKey: "k"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.pg.DeleteProfile(pid) })
	req := httptest.NewRequest(http.MethodPut, fmt.Sprintf("/api/agents/worker/llm-effort-overrides/%d", pid), strings.NewReader(`{"reasoning_effort":"maximum"}`))
	req.SetPathValue("key", "worker")
	req.SetPathValue("profile_id", fmt.Sprint(pid))
	rec := httptest.NewRecorder()
	s.pgSaveAgentEffortOverride(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
}
