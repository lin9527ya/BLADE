package server

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/lin9527ya/blade/agent"
)

func TestBroadcastPeerTechniqueDeliversNonBlockingToRunningSiblings(t *testing.T) {
	e := &Engine{
		work:                  map[int64]*workExecution{},
		advisorySteerCooldown: 5 * time.Minute,
	}
	const (
		senderID   int64 = 101
		siblingID  int64 = 102
		otherTaskW int64 = 201
	)
	e.work[senderID] = &workExecution{taskID: 7}
	e.work[siblingID] = &workExecution{taskID: 7}
	e.work[otherTaskW] = &workExecution{taskID: 8}

	// Simulate siblingID having just received an observer stagnation advisory so
	// its shared advisorySteerCooldown is active.
	if sent, err := e.SteerWorkAdvisory(siblingID, "observer_stagnation", "stale check"); err != nil || !sent {
		t.Fatalf("seed stagnation advisory: sent=%v err=%v", sent, err)
	}
	_ = e.drainAdvisorySteers(siblingID)

	ev := agent.PeerTechniqueEvent{
		SourceIntentID: senderID,
		FactID:         555,
		Title:          "Cloudflare Turnstile 绕过",
		Barriers:       []string{"waf", "captcha"},
		Steps:          "浏览器过挑战后将 cf_clearance 与 UA 写入共享会话",
		Session:        "cf_bypass",
		Host:           "target.example",
		TechniqueKey:   "cf-turnstile-test-unique",
	}

	// Must bypass stagnation cooldown and deliver ONLY to siblingID (not sender, not task 8).
	if n := e.BroadcastPeerTechnique("7", ev); n != 1 {
		t.Fatalf("BroadcastPeerTechnique delivered=%d want 1", n)
	}
	// Duplicate broadcast of the same technique must be deduped for siblingID.
	if n := e.BroadcastPeerTechnique("7", ev); n != 0 {
		t.Fatalf("duplicate BroadcastPeerTechnique delivered=%d want 0", n)
	}

	// Sender and other task receive nothing.
	if got := e.drainAdvisorySteers(senderID); len(got) != 0 {
		t.Fatalf("sender must not receive own broadcast: %+v", got)
	}
	if got := e.drainAdvisorySteers(otherTaskW); len(got) != 0 {
		t.Fatalf("other task must not receive broadcast: %+v", got)
	}

	// PreToolUse (blocking drain) MUST NOT interrupt siblingID's tool call.
	hooks := steerHooks{
		drain: func() (steerMsg, bool) { return e.drainBlockingSteer(siblingID) },
	}
	if blocked, msg, _ := hooks.PreToolUse(context.Background(), "http_request", []byte(`{"url":"https://target.example"}`)); blocked || msg != "" {
		t.Fatalf("peer technique share must not block PreToolUse, got blocked=%v msg=%q", blocked, msg)
	}

	// Tail advisory drainer receives the formatted peer share.
	advisories := e.drainAdvisorySteers(siblingID)
	if len(advisories) != 1 {
		t.Fatalf("expected 1 peer advisory for siblingID, got %+v", advisories)
	}
	for _, want := range []string{
		"【同伴实时技巧共享】",
		"Cloudflare Turnstile 绕过",
		`session="cf_bypass"`,
		"node_detail(id=555)",
	} {
		if !strings.Contains(advisories[0], want) {
			t.Fatalf("peer advisory missing %q:\n%s", want, advisories[0])
		}
	}
}
