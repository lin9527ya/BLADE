package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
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
	Blocked                bool `json:"blocked"`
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
	GoalID             int64                 `json:"goal_id"`
	Text               string                `json:"text"`
	State              string                `json:"state"`
	Acceptance         string                `json:"acceptance,omitempty"`
	TargetPct          *float64              `json:"target_pct,omitempty"`
	BlockedBy          []int64               `json:"blocked_by,omitempty"`
	Ready              bool                  `json:"ready"`
	RequiresCapability bool                  `json:"requires_capability"`
	Capabilities       map[string]int        `json:"capabilities,omitempty"`
	CapabilityInfo     int                   `json:"capability_info_facts,omitempty"` // non-progress facts (info/surface + clue tags)
	CapabilityGap      bool                  `json:"capability_gap"`
	Intents            []GoalBoardIntent     `json:"intents"`
	Hypotheses         []GoalBoardHypothesis `json:"hypotheses"`
	Evidence           []GoalBoardEvidence   `json:"evidence"`
	ProofGaps          []GoalBoardProofGap   `json:"proof_gaps"`
	Digest             GoalBoardDigest       `json:"digest"`
}

// SetGoalPrerequisite records that goalID is a post-step of prerequisiteID.
// Kept in its own table rather than exploration_edges.depends_on: graph audit
// treats any non-intent depends_on destination as a health error.
func (s *ExplorationStore) SetGoalPrerequisite(goalID, prerequisiteID int64) error {
	if s == nil || s.db == nil || goalID <= 0 || prerequisiteID <= 0 {
		return fmt.Errorf("goal_id 和 prerequisite_goal_id 必须为正")
	}
	if goalID == prerequisiteID {
		return fmt.Errorf("目标不能依赖自身")
	}
	for _, id := range []int64{goalID, prerequisiteID} {
		var kind, state string
		if err := s.db.QueryRow(`SELECT kind,state FROM exploration_nodes WHERE id=$1 AND exploration_id=$2`, id, s.expID).Scan(&kind, &state); err != nil {
			return fmt.Errorf("目标 %d 不存在于本任务: %w", id, err)
		}
		if kind != KindGoal || state == "deleted" {
			return fmt.Errorf("节点 %d 必须是本任务的目标", id)
		}
	}
	var cycle bool
	if err := s.db.QueryRow(`WITH RECURSIVE reach(id) AS (
  SELECT $1::bigint
  UNION
  SELECT gp.prerequisite_goal_id FROM goal_prerequisites gp JOIN reach r ON r.id=gp.goal_id
  WHERE gp.exploration_id=$2
)
SELECT EXISTS(SELECT 1 FROM reach WHERE id=$3)`, prerequisiteID, s.expID, goalID).Scan(&cycle); err != nil {
		return err
	}
	if cycle {
		return fmt.Errorf("会形成目标依赖环，拒绝链接")
	}
	_, err := s.db.Exec(`INSERT INTO goal_prerequisites(exploration_id,goal_id,prerequisite_goal_id)
VALUES($1,$2,$3) ON CONFLICT DO NOTHING`, s.expID, goalID, prerequisiteID)
	return err
}

func (s *ExplorationStore) DropGoalPrerequisite(goalID, prerequisiteID int64) error {
	if s == nil || goalID <= 0 || prerequisiteID <= 0 {
		return fmt.Errorf("goal_id 和 prerequisite_goal_id 必须为正")
	}
	_, err := s.db.Exec(`DELETE FROM goal_prerequisites WHERE exploration_id=$1 AND goal_id=$2 AND prerequisite_goal_id=$3`, s.expID, goalID, prerequisiteID)
	return err
}

// GoalOpenPrerequisites returns open prerequisite goals for each goal. A goal
// with any entry is blocked, not starving.
func (s *ExplorationStore) GoalOpenPrerequisites(goalIDs []int64) (map[int64][]int64, error) {
	out := make(map[int64][]int64, len(goalIDs))
	if s == nil || s.db == nil || len(goalIDs) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(`SELECT gp.goal_id,gp.prerequisite_goal_id
FROM goal_prerequisites gp
JOIN exploration_nodes pg ON pg.id=gp.prerequisite_goal_id AND pg.exploration_id=gp.exploration_id
WHERE gp.exploration_id=$1 AND gp.goal_id=ANY($2::bigint[])
  AND pg.kind='goal' AND pg.state='open'
ORDER BY gp.goal_id,gp.prerequisite_goal_id`, s.expID, goalIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var goal, prereq int64
		if err := rows.Scan(&goal, &prereq); err != nil {
			return nil, err
		}
		out[goal] = append(out[goal], prereq)
	}
	return out, rows.Err()
}

func (s *ExplorationStore) GoalOpenPrerequisite(goalID int64) (int64, error) {
	m, err := s.GoalOpenPrerequisites([]int64{goalID})
	if err != nil {
		return 0, err
	}
	if ids := m[goalID]; len(ids) > 0 {
		return ids[0], nil
	}
	return 0, nil
}

func (s *ExplorationStore) OpenBlockedGoalIDs(limit int) ([]int64, error) {
	if limit <= 0 {
		limit = 16
	}
	rows, err := s.db.Query(`SELECT g.id FROM exploration_nodes g
WHERE g.exploration_id=$1 AND g.kind='goal' AND g.state='open'
  AND `+goalBlockedSQL+`
ORDER BY g.id LIMIT $2`, s.expID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func (s *ExplorationStore) CountBlockedGoals() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM exploration_nodes g
WHERE g.exploration_id=$1 AND g.kind='goal' AND g.state='open'
  AND `+goalBlockedSQL+``, s.expID).Scan(&n)
	return n, err
}

// ActiveGoalID picks the goal the planner should look at first: unblocked
// goals that still lack real capability evidence come first, then the goal with
// the most live work and freshest activity, then the newest id. The scheduler
// still owns dispatch order; this is only a read-side default.
func (s *ExplorationStore) ActiveGoalID() int64 {
	if s == nil || s.db == nil {
		return 0
	}
	type cand struct {
		id      int64
		blocked bool
		live    int
		updated time.Time
	}
	rows, err := s.db.Query(`SELECT g.id, `+goalBlockedSQL+`,
  COUNT(*) FILTER (WHERE i.state IN ('open','running')),
  MAX(COALESCE(i.updated_at, g.updated_at))
FROM exploration_nodes g
LEFT JOIN exploration_edges e ON e.exploration_id=g.exploration_id AND e.src_id=g.id AND e.rel='spawns'
LEFT JOIN exploration_nodes i ON i.id=e.dst_id AND i.exploration_id=e.exploration_id AND i.kind='intent' AND i.state <> 'deleted'
WHERE g.exploration_id=$1 AND g.kind='goal' AND g.state='open'
GROUP BY g.id`, s.expID)
	if err != nil {
		return 0
	}
	cands := []cand{}
	ids := make([]int64, 0, 4)
	for rows.Next() {
		var c cand
		var updated sql.NullTime
		if err := rows.Scan(&c.id, &c.blocked, &c.live, &updated); err != nil {
			continue
		}
		if updated.Valid {
			c.updated = updated.Time
		}
		cands = append(cands, c)
		ids = append(ids, c.id)
	}
	_ = rows.Close()
	if len(cands) == 0 {
		return 0
	}
	caps, _ := s.GoalCapabilityProgress(ids)
	needsCapability := func(id int64) bool {
		c, ok := caps[id]
		return ok && c.RequiresCapability && c.Gap
	}
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].blocked != cands[j].blocked {
			return !cands[i].blocked
		}
		ni, nj := needsCapability(cands[i].id), needsCapability(cands[j].id)
		if ni != nj {
			return ni
		}
		if cands[i].live != cands[j].live {
			return cands[i].live > cands[j].live
		}
		if !cands[i].updated.Equal(cands[j].updated) {
			return cands[i].updated.After(cands[j].updated)
		}
		return cands[i].id > cands[j].id
	})
	return cands[0].id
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
			Ready: true,
		}
		if blocked, berr := view.GoalOpenPrerequisites([]int64{goalID}); berr != nil {
			return berr
		} else if ids := blocked[goalID]; len(ids) > 0 {
			b.BlockedBy = ids
			b.Ready = false
		}
		if cp, cerr := view.GoalCapabilityProgress([]int64{goalID}); cerr != nil {
			return cerr
		} else if c, ok := cp[goalID]; ok {
			b.RequiresCapability = c.RequiresCapability
			caps := map[string]int{}
			if c.HighFindings > 0 {
				caps["high_finding"] = c.HighFindings
			}
			if c.Footholds > 0 {
				caps["foothold"] = c.Footholds
			}
			if c.Credentials > 0 {
				caps["credential"] = c.Credentials
			}
			if len(caps) > 0 {
				b.Capabilities = caps
			}
			b.CapabilityInfo = c.InfoFacts + c.ClueFacts
			b.CapabilityGap = c.Gap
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
			Drift: GoalBoardDrift{NoLive: dr.NoLive, Blocked: dr.Blocked, Waiting: dr.Waiting,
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
