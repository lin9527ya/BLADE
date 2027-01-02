package server

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lin9527ya/Norma/llm"
	"github.com/lin9527ya/blade/db"
	"github.com/lin9527ya/blade/verifier"
)

type blindVerifierMockProvider struct {
	calls atomic.Int32
	step  func(call int, req llm.CompletionRequest) llm.Message
}

func (p *blindVerifierMockProvider) Complete(_ context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	n := int(p.calls.Add(1))
	msg := p.step(n, req)
	sr := "end_turn"
	for _, b := range msg.Content {
		if b.Type == llm.BlockToolUse {
			sr = "tool_use"
			break
		}
	}
	return msg, sr, llm.Usage{InputTokens: 50, OutputTokens: 20}, nil
}

func (p *blindVerifierMockProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		msg, sr, u, err := p.Complete(ctx, req)
		if err != nil {
			yield(llm.StreamEvent{}, err)
			return
		}
		yield(llm.StreamEvent{Type: llm.SEMessageStart}, nil)
		for _, b := range msg.Content {
			switch b.Type {
			case llm.BlockText:
				yield(llm.StreamEvent{Type: llm.SETextDelta, Text: b.Text}, nil)
			case llm.BlockToolUse:
				yield(llm.StreamEvent{Type: llm.SEToolUseStart, ToolID: b.ID, ToolName: b.Name}, nil)
				yield(llm.StreamEvent{Type: llm.SEToolInputJSON, Text: string(b.Input)}, nil)
			}
		}
		yield(llm.StreamEvent{Type: llm.SEMessageDelta, StopReason: sr, Usage: u}, nil)
		yield(llm.StreamEvent{Type: llm.SEMessageStop}, nil)
	}
}

func TestRouteA_ThreeStageVerifierEndToEnd(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("BLADE_PG_DSN"))
	if dsn == "" {
		t.Skip("requires BLADE_PG_DSN")
	}
	pg, err := db.Open(dsn)
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer pg.Close()

	workDir := t.TempDir()
	// Local target server for Tier-0 & Tier-1 replay tests.
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/flag":
			w.WriteHeader(200)
			_, _ = w.Write([]byte("FLAG{TIER0_VERIFIED}"))
		case "/safe":
			w.WriteHeader(403)
			_, _ = w.Write([]byte("access denied"))
		default:
			w.WriteHeader(404)
		}
	}))
	defer target.Close()

	task, err := pg.CreateTaskWithOptions("verifier e2e", "obtain flag", db.TaskCreateOptions{
		TaskMode:    db.TaskModeReachability,
		GoalOracles: json.RawMessage(`{"g1":{"status_codes":[200],"contains_all":["FLAG{TIER0_VERIFIED}"]}}`),
	})
	if err != nil {
		t.Fatalf("CreateTaskWithOptions: %v", err)
	}
	t.Cleanup(func() { _ = pg.DeleteTask(task.ID) })

	es := pg.Exploration(task.ExplorationID)
	goalID, err := es.AddGoal(map[string]any{"text": "obtain flag"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	intentID, err := es.AddIntentGraph(map[string]any{"summary": "check /flag"}, 8, nil, "planner", nil)
	if err != nil {
		t.Fatal(err)
	}

	// Stage 1: Non-replayable finding with valid CAS SHA-256 -> needs_human_confirm.
	taskRoot := filepath.Join(workDir, "tasks", fmt.Sprint(task.ID))
	sha, artPath, _, err := es.StoreOutputArtifact(taskRoot, "Bash", intentID, []byte("race condition balance=-100"))
	if err != nil {
		t.Fatalf("StoreOutputArtifact: %v", err)
	}
	rec1, err := es.RecordFinding(context.Background(), db.RecordFindingInput{
		TaskID: task.ID, ExplorationID: task.ExplorationID, IntentID: intentID,
		VulnClass: "race", Name: "One-shot race", Severity: db.SeverityHigh,
		Summary: "Single-use coupon race", Evidence: "artifact_sha256: " + sha, Worker: "worker", Confidence: db.ConfidenceHigh,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := pg.SetFindingVerifyPending(rec1.FindingID, true); err != nil {
		t.Fatal(err)
	}

	var results []verifier.VerifyResult
	tier1Mock := &blindVerifierMockProvider{
		step: func(call int, _ llm.CompletionRequest) llm.Message {
			if call == 1 {
				in, _ := json.Marshal(map[string]any{"method": "GET", "url": target.URL + "/safe"})
				return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{{Type: llm.BlockToolUse, ID: "t1", Name: "verify_http", Input: in}}}
			}
			in, _ := json.Marshal(map[string]any{
				"proven":      false,
				"reason":      "GET /safe returned 403 access denied",
				"unlock_hint": "requires admin session token",
			})
			return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{{Type: llm.BlockToolUse, ID: "t2", Name: "commit_verdict", Input: in}}}
		},
	}
	eng := verifier.New(verifier.Options{
		PG:      pg,
		WorkDir: workDir,
		ResolveTier1Prov: func(int64) llm.Provider {
			return tier1Mock
		},
		OnResult: func(r verifier.VerifyResult) {
			results = append(results, r)
		},
	})

	res1, err := eng.VerifyFinding(context.Background(), rec1.FindingID)
	if err != nil {
		t.Fatalf("Stage 1 verify failed: %v", err)
	}
	if res1.VerifyStatus != db.VerifyStatusNeedsHumanConfirm || tier1Mock.calls.Load() != 0 {
		t.Fatalf("Stage 1 expected needs_human_confirm with 0 LLM calls, got status=%q llmCalls=%d", res1.VerifyStatus, tier1Mock.calls.Load())
	}

	// Stage 1b: Tampered CAS artifact -> refuted.
	if err := os.WriteFile(artPath, []byte("tampered bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec1b, err := es.RecordFinding(context.Background(), db.RecordFindingInput{
		TaskID: task.ID, ExplorationID: task.ExplorationID, IntentID: intentID,
		VulnClass: "race", Name: "Tampered race", Severity: db.SeverityHigh,
		Summary: "Tampered artifact test", Evidence: "artifact_sha256: " + sha, Worker: "worker", Confidence: db.ConfidenceHigh,
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = pg.SetFindingVerifyPending(rec1b.FindingID, true)
	res1b, err := eng.VerifyFinding(context.Background(), rec1b.FindingID)
	if err != nil || res1b.VerifyStatus != db.VerifyStatusRefuted {
		t.Fatalf("Stage 1 tampered artifact must refute: res=%+v err=%v", res1b, err)
	}

	// Stage 3: Tier-1 blind LLM verifier refutes -> findings.status=ruled_out + is_refuted fact created.
	rec3, err := es.RecordFinding(context.Background(), db.RecordFindingInput{
		TaskID: task.ID, ExplorationID: task.ExplorationID, IntentID: intentID,
		VulnClass: "auth_bypass", Name: "False auth bypass", Severity: db.SeverityHigh,
		Summary: "Claimed /safe is open", Evidence: "curl " + target.URL + "/safe", Worker: "worker", Confidence: db.ConfidenceHigh,
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = pg.SetFindingVerifyPending(rec3.FindingID, false)
	res3, err := eng.VerifyFinding(context.Background(), rec3.FindingID)
	if err != nil {
		t.Fatalf("Stage 3 verify failed: %v", err)
	}
	if res3.VerifyStatus != db.VerifyStatusRefuted || res3.VerifiedBy != db.VerifiedByTier1 {
		t.Fatalf("Stage 3 expected refuted by tier1, got %+v", res3)
	}
	f3, err := pg.GetFinding(rec3.FindingID)
	if err != nil || f3.Status != db.FindingRuledOut || f3.VerifyStatus != db.VerifyStatusRefuted {
		t.Fatalf("refuted finding must sync status=ruled_out, got %+v err=%v", f3, err)
	}
	refutedFacts, err := es.ListRefutedForAssets(nil, 10)
	if err != nil || len(refutedFacts) == 0 {
		t.Fatalf("refuted finding must record is_refuted negative-knowledge fact, got %+v err=%v", refutedFacts, err)
	}

	// Human confirmation on rec1 flips verify_status=proven and unlocks prove_goal.
	if _, _, _, err := pg.SetFindingStatusWithNotify(context.Background(), rec1.FindingID, db.FindingConfirmed); err != nil {
		t.Fatalf("SetFindingStatusWithNotify: %v", err)
	}
	f1After, err := pg.GetFinding(rec1.FindingID)
	if err != nil || f1After.VerifyStatus != db.VerifyStatusProven || f1After.VerifiedBy != db.VerifiedByHuman {
		t.Fatalf("human confirmation must sync verify_status=proven verified_by=human, got %+v err=%v", f1After, err)
	}
	if _, err := es.ProveGoal(goalID, rec1.NodeID, "human confirmed"); err != nil {
		t.Fatalf("prove_goal must succeed after human confirmation: %v", err)
	}

	// Stage 3b: Proxy 502 Bad Gateway guard — even if Tier-1 tries proven=false,
	// Verifier must convert to needs_human_confirm and NOT refute or write is_refuted fact.
	badProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Proxy-Connection", "keep-alive")
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer badProxy.Close()

	tier1Proxy502 := &blindVerifierMockProvider{
		step: func(call int, _ llm.CompletionRequest) llm.Message {
			if call == 1 {
				in, _ := json.Marshal(map[string]any{"method": "GET", "url": "http://example.com/login"})
				return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{{Type: llm.BlockToolUse, ID: "p1", Name: "verify_http", Input: in}}}
			}
			in, _ := json.Marshal(map[string]any{
				"proven": false,
				"reason": "all requests returned 502 Bad Gateway",
			})
			return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{{Type: llm.BlockToolUse, ID: "p2", Name: "commit_verdict", Input: in}}}
		},
	}
	engProxy := verifier.New(verifier.Options{
		PG:      pg,
		WorkDir: workDir,
		ResolveTier1Prov: func(int64) llm.Provider {
			return tier1Proxy502
		},
		ProxySnapshot: func(int64) (string, string) {
			return badProxy.URL, ""
		},
	})
	recProxy, err := es.RecordFinding(context.Background(), db.RecordFindingInput{
		TaskID: task.ID, ExplorationID: task.ExplorationID, IntentID: intentID,
		VulnClass: "ssti", Name: "Real SSTI during proxy 502", Severity: db.SeverityCritical,
		Summary: "SSTI on /card/1", Evidence: "curl http://example.com/card/1", Worker: "worker", Confidence: db.ConfidenceHigh,
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = pg.SetFindingVerifyPending(recProxy.FindingID, false)
	beforeRefuted, _ := es.ListRefutedForAssets(nil, 50)
	resProxy, err := engProxy.VerifyFinding(context.Background(), recProxy.FindingID)
	if err != nil {
		t.Fatalf("Stage 3b verify failed: %v", err)
	}
	if resProxy.VerifyStatus != db.VerifyStatusNeedsHumanConfirm {
		t.Fatalf("proxy 502 must downgrade to needs_human_confirm instead of refuting, got %+v", resProxy)
	}
	fProxy, err := pg.GetFinding(recProxy.FindingID)
	if err != nil || fProxy.Status == db.FindingRuledOut {
		t.Fatalf("proxy 502 finding must NOT be marked ruled_out, got %+v err=%v", fProxy, err)
	}
	afterRefuted, _ := es.ListRefutedForAssets(nil, 50)
	if len(afterRefuted) != len(beforeRefuted) {
		t.Fatalf("proxy 502 must NOT add is_refuted negative fact: before=%d after=%d", len(beforeRefuted), len(afterRefuted))
	}

	// Stage 3c: WAF 403 / 429 block triggers OnWAFBlock and MUST NOT refute.
	wafSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cf-Mitigated", "challenge")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte("<html><title>Just a moment...</title>Cloudflare</html>"))
	}))
	defer wafSrv.Close()

	var wafCallbackHits atomic.Int32
	tier1WAF := &blindVerifierMockProvider{
		step: func(call int, _ llm.CompletionRequest) llm.Message {
			if call == 1 {
				in, _ := json.Marshal(map[string]any{"method": "GET", "url": wafSrv.URL + "/admin"})
				return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{{Type: llm.BlockToolUse, ID: "w1", Name: "verify_http", Input: in}}}
			}
			in, _ := json.Marshal(map[string]any{
				"proven": false,
				"reason": "blocked by cloudflare 403",
			})
			return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{{Type: llm.BlockToolUse, ID: "w2", Name: "commit_verdict", Input: in}}}
		},
	}
	engWAF := verifier.New(verifier.Options{
		PG:              pg,
		WorkDir:         workDir,
		MinHostInterval: -1,
		ResolveTier1Prov: func(int64) llm.Provider {
			return tier1WAF
		},
		OnWAFBlock: func(int64, string, int, string) {
			wafCallbackHits.Add(1)
		},
	})
	recWAF, err := es.RecordFinding(context.Background(), db.RecordFindingInput{
		TaskID: task.ID, ExplorationID: task.ExplorationID, IntentID: intentID,
		VulnClass: "sqli", Name: "Real SQLi during WAF block", Severity: db.SeverityHigh,
		Summary: "SQLi on /admin", Evidence: "curl " + wafSrv.URL + "/admin", Worker: "worker", Confidence: db.ConfidenceHigh,
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = pg.SetFindingVerifyPending(recWAF.FindingID, false)
	resWAF, err := engWAF.VerifyFinding(context.Background(), recWAF.FindingID)
	if err != nil {
		t.Fatalf("Stage 3c verify failed: %v", err)
	}
	if wafCallbackHits.Load() < 1 {
		t.Fatalf("expected OnWAFBlock callback to fire at least once")
	}
	if resWAF.VerifyStatus != db.VerifyStatusNeedsHumanConfirm {
		t.Fatalf("WAF block must downgrade to needs_human_confirm instead of refuting, got %+v", resWAF)
	}

	// Verify parseActivitySession("verify") maps cleanly to worker="verifier".
	vf, ok := parseActivitySession("verify")
	if !ok || vf.Worker != "verifier" {
		t.Fatalf("parseActivitySession(\"verify\") = (%+v, %v), want Worker=\"verifier\"", vf, ok)
	}
}
