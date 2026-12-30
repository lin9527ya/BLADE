package server

import (
	"context"
	"testing"
	"time"

	"github.com/lin9527ya/blade/db"
)

type stubKnowledgeSource struct {
	name     string
	kind     KnowledgeEventKind
	cooldown time.Duration
	runs     int
	written  int
}

func (s *stubKnowledgeSource) Name() string                         { return s.name }
func (s *stubKnowledgeSource) Handles(kind KnowledgeEventKind) bool { return kind == s.kind }
func (s *stubKnowledgeSource) Cooldown() time.Duration              { return s.cooldown }
func (s *stubKnowledgeSource) Run(_ context.Context, _ KnowledgeSourceEnv) (KnowledgeSourceResult, error) {
	s.runs++
	return KnowledgeSourceResult{LeadsWritten: s.written}, nil
}

func TestKnowledgeSourceRunnerEnforcesEventRoutingAndCooldown(t *testing.T) {
	src := &stubKnowledgeSource{
		name:     "stub_cve",
		kind:     KSEventAssetsChanged,
		cooldown: time.Minute,
		written:  2,
	}
	runner := &KnowledgeSourceRunner{
		sources:  []KnowledgeSource{src},
		lastRuns: map[string]time.Time{},
	}
	env := KnowledgeSourceEnv{
		Task:   &Task{ID: "42"},
		TaskID: 42,
		Store:  &db.ExplorationStore{},
	}

	// Unhandled event kind must not invoke source.
	if got := runner.Dispatch(context.Background(), KSEventTrafficWindow, env); got != 0 || src.runs != 0 {
		t.Fatalf("unhandled event should not run source: got=%d runs=%d", got, src.runs)
	}

	// First matching dispatch runs once.
	if got := runner.Dispatch(context.Background(), KSEventAssetsChanged, env); got != 2 || src.runs != 1 {
		t.Fatalf("first matching dispatch: got=%d runs=%d", got, src.runs)
	}

	// Immediate second dispatch inside cooldown must be skipped.
	if got := runner.Dispatch(context.Background(), KSEventAssetsChanged, env); got != 0 || src.runs != 1 {
		t.Fatalf("cooldown should gate immediate re-run: got=%d runs=%d", got, src.runs)
	}
}

func TestIsHighConfidenceCVEMatch(t *testing.T) {
	if !isHighConfidenceCVEMatch(db.CVEMatch{VersionMatch: "compatible", Score: 80}) {
		t.Fatal("compatible version match should pass high-confidence gate")
	}
	if !isHighConfidenceCVEMatch(db.CVEMatch{VersionMatch: "unconstrained", Score: 100}) {
		t.Fatal("exact strong fingerprint (score>=100) without mismatch should pass")
	}
	if isHighConfidenceCVEMatch(db.CVEMatch{VersionMatch: "version_unknown", Score: 40}) {
		t.Fatal("version_unknown low-score match must be filtered out")
	}
	if isHighConfidenceCVEMatch(db.CVEMatch{VersionMatch: "mismatch", Score: 120}) {
		t.Fatal("version mismatch must never pass even with high score")
	}
}

func TestCVEMatcherKnowledgeSourcePrecisionAndNoHint(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	t.Cleanup(func() { m.Close() })

	taskRow, err := m.pg.CreateTask("ks-cve-precision", "test target real vulns", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = m.pg.Exec(`DELETE FROM cve_library WHERE cve_id LIKE 'CVE-2097-%'`)
		_, _ = m.pg.Exec(`DELETE FROM assets WHERE domain LIKE '%ks-cve-prec.example%' OR url LIKE '%ks-cve-prec.example%'`)
		_ = m.pg.DeleteTask(taskRow.ID)
	})

	as := m.pg.Assets()
	if _, err := as.AddAgentScope(taskRow.ID, "root_domain", "ks-cve-prec.example", "scope", "agent"); err != nil {
		t.Fatal(err)
	}
	if _, err := as.UpsertHTTPService(db.UpsertHTTPServiceReq{
		URL: "https://a.ks-cve-prec.example/", Technologies: []string{"WidgetExact 1.2.3", "WidgetUnknown"}, TaskID: taskRow.ID,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := as.CreateCVE(db.CVE{
		CVEID: "CVE-2097-0001", Title: "exact version hit", Severity: db.SeverityHigh,
		AffectedProducts: []string{"widgetexact"}, VersionConstraint: "< 2.0.0",
		Fingerprint: db.PlaybookFingerprint{Technologies: []string{"widgetexact"}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := as.CreateCVE(db.CVE{
		CVEID: "CVE-2097-0002", Title: "unknown version guess", Severity: db.SeverityHigh,
		AffectedProducts: []string{"widgetunknown"}, VersionConstraint: "< 2.0.0",
		Fingerprint: db.PlaybookFingerprint{Technologies: []string{"widgetunknown"}},
	}); err != nil {
		t.Fatal(err)
	}

	ts := m.pg.Exploration(taskRow.ExplorationID)
	src := &cveMatcherKnowledgeSource{}
	res, err := src.Run(context.Background(), KnowledgeSourceEnv{
		Task:   &Task{ID: "1"},
		TaskID: taskRow.ID,
		Store:  ts,
		Assets: as,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.LeadsWritten != 1 {
		t.Fatalf("expected exactly 1 high-confidence CVE lead written (skipping version_unknown), got %d", res.LeadsWritten)
	}
	// Must NOT emit SystemHint into hints lane.
	hints, err := ts.ListByKind(db.KindHint, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(hints) != 0 {
		t.Fatalf("ks_cve_matcher must not emit SystemHints, got %d", len(hints))
	}
}

func TestTrafficDiffKnowledgeSourcePassiveCapAndNoHint(t *testing.T) {
	if ksTrafficDiffCap != 4 {
		t.Fatalf("expected passive ksTrafficDiffCap=4, got %d", ksTrafficDiffCap)
	}
	// Verify traffic_diff_lead facts are treated as low-salience passive clues
	// (salience=1) in ListSalientUnconsumedFacts, matching ks:cve_match.
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	t.Cleanup(func() { m.Close() })

	taskRow, err := m.pg.CreateTask("ks-tdiff-passive", "获取目标服务器权限", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.pg.DeleteTask(taskRow.ID) })

	ts := m.pg.Exploration(taskRow.ExplorationID)
	tdID, err := ts.AddFactGraph(map[string]any{
		"summary":    "跨身份状态差分 /api/orders",
		"fact_type":  "traffic_diff_lead",
		"confidence": db.ConfidenceInferred,
	}, ksTrafficDiffOrigin, nil, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	obsID, err := ts.AddFactGraph(map[string]any{
		"summary":    "实测发现后台文件上传接口 /admin/upload",
		"evidence":   "GET /admin/upload -> HTTP 200",
		"confidence": db.ConfidenceObserved,
		"polarity":   "positive",
	}, "worker#1", nil, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	salient, err := ts.ListSalientUnconsumedFacts(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(salient) < 2 || salient[0].ID != obsID {
		t.Fatalf("observed worker fact (#%d) must rank ahead of passive traffic_diff_lead (#%d): %+v", obsID, tdID, salient)
	}
	for _, f := range salient {
		if f.ID == tdID && f.Salience != 1 {
			t.Fatalf("traffic_diff_lead salience=%d want 1", f.Salience)
		}
	}
}
