package db

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// GoalBoardIntent is one testable hypothesis attached to a goal. Intents are
// already the planner's hypothesis carrier (payload.hypothesis/stop_condition);
// this read model groups them by goal instead of asking the planner to scan the
// whole graph.
type GoalBoardIntent struct {
	ID            int64      `json:"id"`
	State         string     `json:"state"`
	Priority      int        `json:"priority"`
	Summary       string     `json:"summary"`
	Hypothesis    string     `json:"hypothesis,omitempty"`
	StopCondition string     `json:"stop_condition,omitempty"`
	Route         string     `json:"route,omitempty"`
	AssetIDs      []int64    `json:"asset_ids,omitempty"`
	Yields        int        `json:"yields"`
	LastActivity  *time.Time `json:"last_activity,omitempty"`
}

type GoalBoardHypothesis struct {
	Hypothesis string   `json:"hypothesis"`
	IntentIDs  []int64  `json:"intent_ids"`
	States     []string `json:"states"`
}

type GoalBoardEvidence struct {
	ID       int64      `json:"id"`
	Kind     string     `json:"kind"`
	State    string     `json:"state"`
	Summary  string     `json:"summary"`
	Reason   string     `json:"reason,omitempty"`
	ProvedAt *time.Time `json:"proved_at,omitempty"`
}

type GoalBoardProofGap struct {
	ID       int64  `json:"id"`
	Summary  string `json:"summary"`
	IntentID int64  `json:"intent_id,omitempty"`
	Severity string `json:"severity,omitempty"`
	// SuggestedIntent is a ready-to-adapt add_intent direction that would close
	// this gap. The planner used to see only "here is a gap"; now it also sees
	// what to dispatch, which turns the proof loop from a display into an action.
	SuggestedIntent string `json:"suggested_intent,omitempty"`
}

type GoalBoardProgress struct {
	Total    int `json:"total"`
	Open     int `json:"open"`
	Running  int `json:"running"`
	Waiting  int `json:"waiting"`
	Done     int `json:"done"`
	Evidence int `json:"evidence"`
}

type GoalBoardDrift struct {
	NoLive                 bool `json:"no_live"`
	Waiting                int  `json:"waiting"`
	DirectNoYield          int  `json:"direct_no_yield"`
	LastEvidenceAgeMinutes int  `json:"last_evidence_age_min"`
}

type GoalBoardDigest struct {
	Starving bool              `json:"starving"`
	Progress GoalBoardProgress `json:"progress"`
	Drift    GoalBoardDrift    `json:"drift"`
	Proof    GoalProofSummary  `json:"proof"`
}

// GoalBoard is the single-goal blackboard workspace. It is a read model only;
// it does not change graph state or replace goal acceptance.
type GoalBoard struct {
	GoalID     int64                 `json:"goal_id"`
	Text       string                `json:"text"`
	State      string                `json:"state"`
	Acceptance string                `json:"acceptance,omitempty"`
	TargetPct  *float64              `json:"target_pct,omitempty"`
	Intents    []GoalBoardIntent     `json:"intents"`
	Hypotheses []GoalBoardHypothesis `json:"hypotheses"`
	Evidence   []GoalBoardEvidence   `json:"evidence"`
	ProofGaps  []GoalBoardProofGap   `json:"proof_gaps"`
	Digest     GoalBoardDigest       `json:"digest"`
}

// ActiveGoalID picks the goal the planner should look at first. Starving goals
// win; otherwise the oldest open goal is a stable, cheap fallback. The scheduler
// still owns dispatch order; this is only a read-side default.
func (s *ExplorationStore) ActiveGoalID() int64 {
	if s == nil || s.db == nil {
		return 0
	}
	// Prefer a goal with live work and recent activity; do not let the lowest-id
	// starving goal monopolize the planner's default view. If every goal is
	// dormant, the newest open goal is still a better default than the oldest.
	var id int64
	_ = s.db.QueryRow(`SELECT g.id
FROM exploration_nodes g
LEFT JOIN exploration_edges e ON e.exploration_id=g.exploration_id AND e.src_id=g.id AND e.rel='spawns'
LEFT JOIN exploration_nodes i ON i.id=e.dst_id AND i.exploration_id=e.exploration_id AND i.kind='intent' AND i.state <> 'deleted'
WHERE g.exploration_id=$1 AND g.kind='goal' AND g.state='open'
GROUP BY g.id
ORDER BY (COUNT(*) FILTER (WHERE i.state IN ('open','running')) > 0) DESC,
         MAX(COALESCE(i.updated_at, g.updated_at)) DESC,
         g.id DESC
LIMIT 1`, s.expID).Scan(&id)
	return id
}

// GoalBoardFor builds the goal workspace in one Repeatable-Read snapshot.
func (s *ExplorationStore) GoalBoardFor(ctx context.Context, goalID int64, limit int) (*GoalBoard, error) {
	if s == nil || s.db == nil || goalID <= 0 {
		return nil, nil
	}
	if limit <= 0 || limit > 20 {
		limit = 20
	}
	var out *GoalBoard
	err := s.ReadSnapshot(ctx, func(_ *DB, view *ExplorationStore) error {
		n, err := view.GetNode(goalID)
		if err != nil {
			return err
		}
		if n == nil || n.Kind != KindGoal || n.State == "deleted" {
			return nil
		}
		var p struct {
			Text       string   `json:"text"`
			Acceptance string   `json:"acceptance"`
			TargetPct  *float64 `json:"target_pct"`
		}
		_ = json.Unmarshal(n.Payload, &p)
		b := &GoalBoard{
			GoalID: n.ID, Text: clipBoardText(p.Text, goalBoardMaxTextRunes), State: n.State,
			Acceptance: clipBoardText(p.Acceptance, goalBoardMaxTextRunes), TargetPct: p.TargetPct,
		}
		progress, err := view.GoalProgressFor([]int64{goalID})
		if err != nil {
			return err
		}
		drift, err := view.GoalDriftFor([]int64{goalID})
		if err != nil {
			return err
		}
		proof, err := view.GoalProofSummaries(ctx, []int64{goalID})
		if err != nil {
			return err
		}
		gaps, err := view.OpenGoalGapIDs(256)
		if err != nil {
			return err
		}
		pr := progress[goalID]
		dr := drift[goalID]
		b.Digest = GoalBoardDigest{
			Starving: containsID(gaps, goalID),
			Progress: GoalBoardProgress{Total: pr.IntentTotal, Open: pr.Open, Running: pr.Running,
				Waiting: pr.Waiting, Done: pr.Done, Evidence: pr.Evidence},
			Drift: GoalBoardDrift{NoLive: dr.NoLive, Waiting: dr.Waiting,
				DirectNoYield: dr.DirectNoYield, LastEvidenceAgeMinutes: dr.LastEvidenceAgeMinutes},
			Proof: proof[goalID],
		}
		if b.Intents, err = view.goalBoardIntents(goalID, limit); err != nil {
			return err
		}
		if b.Evidence, err = view.goalBoardEvidence(goalID, 10); err != nil {
			return err
		}
		if b.ProofGaps, err = view.goalBoardProofGaps(goalID, limit); err != nil {
			return err
		}
		b.Intents = trimGoalBoardIntents(b.Intents, 0)
		b.Hypotheses = groupHypotheses(b.Intents)
		out = b
		return nil
	})
	return out, err
}

func (s *ExplorationStore) goalBoardIntents(goalID int64, limit int) ([]GoalBoardIntent, error) {
	rows, err := s.db.Query(`SELECT i.id, i.state, i.priority, i.payload, i.created_at, i.updated_at,
  (SELECT COUNT(*) FROM exploration_edges y WHERE y.exploration_id=i.exploration_id AND y.src_id=i.id AND y.rel='yields')
FROM exploration_edges e
JOIN exploration_nodes i ON i.id=e.dst_id AND i.exploration_id=e.exploration_id
WHERE e.exploration_id=$1 AND e.rel='spawns' AND e.src_id=$2 AND i.kind='intent' AND i.state <> 'deleted'
ORDER BY CASE i.state WHEN 'running' THEN 0 WHEN 'open' THEN 1 WHEN 'waiting' THEN 2 WHEN 'paused' THEN 3 ELSE 4 END,
         i.priority DESC, i.updated_at DESC
LIMIT $3`, s.expID, goalID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []GoalBoardIntent{}
	for rows.Next() {
		var (
			id       int64
			state    string
			priority int
			payload  []byte
			created  time.Time
			updated  time.Time
			yields   int
		)
		if err := rows.Scan(&id, &state, &priority, &payload, &created, &updated, &yields); err != nil {
			return nil, err
		}
		var p struct {
			Summary       string  `json:"summary"`
			Hypothesis    string  `json:"hypothesis"`
			StopCondition string  `json:"stop_condition"`
			Route         string  `json:"route"`
			AssetIDs      []int64 `json:"asset_ids"`
		}
		_ = json.Unmarshal(payload, &p)
		last := updated
		if created.After(last) {
			last = created
		}
		out = append(out, GoalBoardIntent{ID: id, State: state, Priority: priority,
			Summary: clipBoardText(p.Summary, 200), Hypothesis: clipBoardText(p.Hypothesis, 200),
			StopCondition: clipBoardText(p.StopCondition, 160), Route: clipBoardText(p.Route, 120),
			AssetIDs: p.AssetIDs, Yields: yields, LastActivity: &last})
	}
	return out, rows.Err()
}

func (s *ExplorationStore) goalBoardEvidence(goalID int64, limit int) ([]GoalBoardEvidence, error) {
	rows, err := s.db.Query(`SELECT n.id, n.kind, n.state, n.payload, COALESCE(e.attrs->>'reason',''), e.created_at
FROM exploration_edges e
JOIN exploration_nodes n ON n.id=e.src_id AND n.exploration_id=e.exploration_id
WHERE e.exploration_id=$1 AND e.rel='proves' AND e.dst_id=$2 AND n.state <> 'deleted'
ORDER BY e.created_at DESC LIMIT $3`, s.expID, goalID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []GoalBoardEvidence{}
	for rows.Next() {
		var (
			id      int64
			kind    string
			state   string
			payload []byte
			reason  string
			at      time.Time
		)
		if err := rows.Scan(&id, &kind, &state, &payload, &reason, &at); err != nil {
			return nil, err
		}
		var p struct {
			Summary string `json:"summary"`
			Name    string `json:"name"`
		}
		_ = json.Unmarshal(payload, &p)
		summary := p.Summary
		if summary == "" {
			summary = p.Name
		}
		out = append(out, GoalBoardEvidence{ID: id, Kind: kind, State: state,
			Summary: clipBoardText(summary, 200), Reason: clipBoardText(reason, 200), ProvedAt: &at})
	}
	return out, rows.Err()
}

func (s *ExplorationStore) goalBoardProofGaps(goalID int64, limit int) ([]GoalBoardProofGap, error) {
	rows, err := s.db.Query(`SELECT n.id, n.payload, i.id
FROM exploration_edges g
JOIN exploration_nodes i ON i.id=g.dst_id AND i.exploration_id=g.exploration_id AND i.kind='intent'
JOIN exploration_edges y ON y.exploration_id=g.exploration_id AND y.src_id=i.id AND y.rel='yields'
JOIN exploration_nodes n ON n.id=y.dst_id AND n.exploration_id=g.exploration_id AND n.kind='finding'
WHERE g.exploration_id=$1 AND g.rel='spawns' AND g.src_id=$2 AND n.state='open_proof_gap'
ORDER BY n.updated_at DESC LIMIT $3`, s.expID, goalID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	seen := map[int64]bool{}
	out := []GoalBoardProofGap{}
	for rows.Next() {
		var (
			id      int64
			payload []byte
			intent  int64
		)
		if err := rows.Scan(&id, &payload, &intent); err != nil {
			return nil, err
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		var p struct {
			Summary  string `json:"summary"`
			Severity string `json:"severity"`
			Closure  struct {
				ProofGap string `json:"proof_gap"`
			} `json:"closure"`
		}
		_ = json.Unmarshal(payload, &p)
		summary := strings.TrimSpace(p.Closure.ProofGap)
		if summary == "" {
			summary = p.Summary
		}
		out = append(out, GoalBoardProofGap{
			ID: id, Summary: clipBoardText(summary, 200), IntentID: intent,
			Severity:        strings.TrimSpace(p.Severity),
			SuggestedIntent: suggestProofIntent(id, p.Severity, summary),
		})
	}
	return out, rows.Err()
}

// suggestProofIntent derives one dispatchable direction from a proof gap. It is
// deliberately mechanical: the planner still owns the final wording and stop
// condition, but it no longer has to invent the next step from a bare gap.
// goalBoardMaxTextRunes bounds the free-text fields that used to be copied
// verbatim (goal text, acceptance, route). The board has no total byte cap, so
// an unbounded goal text could dominate the tool result.
const goalBoardMaxTextRunes = 400

func suggestProofIntent(findingID int64, severity, gap string) string {
	gap = strings.TrimSpace(gap)
	if gap == "" {
		gap = "当前证据不足以确认"
	}
	sev := strings.ToLower(strings.TrimSpace(severity))
	base := fmt.Sprintf("补证 finding #%d（%s）：按 gap「%s」取回缺失证据", findingID, severityLabel(sev), clipBoardText(gap, 120))
	switch {
	case strings.Contains(gap, "对照") || strings.Contains(gap, "baseline"):
		return base + "；同接口补一条正常基线请求做对照，记录请求/响应与关键差异"
	case strings.Contains(gap, "版本") || strings.Contains(gap, "指纹"):
		return base + "；直接触发验证（不要只比版本号），拿到可重复的命令/请求与回显"
	case strings.Contains(gap, "权限") || strings.Contains(gap, "越权"):
		return base + "；用第二个身份重放同一请求，记录两侧响应差异"
	case strings.Contains(gap, "回显") || strings.Contains(gap, "OOB"):
		return base + "；换带外信道（DNS/HTTP callback）复测，保存回调日志"
	}
	return base + "；在目标上实际触发一次并保存可重复的命令输出"
}

func severityLabel(sev string) string {
	switch sev {
	case "critical":
		return "严重"
	case "high":
		return "高危"
	case "medium":
		return "中危"
	case "low":
		return "低危"
	}
	if sev == "" {
		return "未标定"
	}
	return sev
}

// trimGoalBoardIntents keeps the most actionable intents (running, then open,
// then the rest) so the whole board stays under a rough byte budget even when a
// goal accumulates hundreds of intents. The board is a window, not the graph.
func trimGoalBoardIntents(intents []GoalBoardIntent, budgetBytes int) []GoalBoardIntent {
	if budgetBytes <= 0 {
		budgetBytes = 48 << 10
	}
	var used int
	for i, it := range intents {
		used += len(it.Summary) + len(it.Hypothesis) + len(it.StopCondition) + len(it.Route) + 64
		if used > budgetBytes {
			return intents[:i]
		}
	}
	return intents
}

func groupHypotheses(intents []GoalBoardIntent) []GoalBoardHypothesis {
	type agg struct {
		ids    []int64
		states []string
	}
	m := map[string]*agg{}
	var order []string
	for _, in := range intents {
		h := strings.TrimSpace(in.Hypothesis)
		if h == "" {
			continue
		}
		key := strings.ToLower(strings.Join(strings.Fields(h), " "))
		a := m[key]
		if a == nil {
			a = &agg{}
			m[key] = a
			order = append(order, key)
		}
		a.ids = append(a.ids, in.ID)
		a.states = append(a.states, in.State)
	}
	out := make([]GoalBoardHypothesis, 0, len(order))
	for _, k := range order {
		a := m[k]
		out = append(out, GoalBoardHypothesis{Hypothesis: k, IntentIDs: a.ids, States: a.states})
	}
	return out
}

func containsID(ids []int64, want int64) bool {
	for _, id := range ids {
		if id == want {
			return true
		}
	}
	return false
}

func clipBoardText(s string, n int) string {
	s = strings.TrimSpace(s)
	if n <= 0 || len([]rune(s)) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n]) + "…"
}
