package db

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

const DispatchBatchSize = 20

type ScheduleComponents struct {
	Priority float64 `json:"priority"`
	Focus    float64 `json:"focus"`
	Goal     float64 `json:"goal"`
	GoalGap  float64 `json:"goal_gap"`
	// GoalTier is the goal-relevance tier shift in 100-point units: +2 for
	// intents linked to an open goal (beats up to two self-assigned priority
	// points), -1 for drifted unlinked intents while at least one goal has no
	// productive live branch. It enters the tier formula, unlike Goal which is
	// score-only — otherwise one priority point still trumps goal relevance.
	GoalTier      int     `json:"goal_tier"`
	YieldMomentum float64 `json:"yield_momentum"`
	Dependency    float64 `json:"dependency"`
	Restart       float64 `json:"restart"`
	Congestion    float64 `json:"congestion"`
	Route         float64 `json:"route"`
	Aging         float64 `json:"aging"`
	Retries       float64 `json:"retries"`
}

type IntentScheduleExplanation struct {
	WaitReasons       []string           `json:"wait_reasons,omitempty"`
	IntentID          int64              `json:"intent_id"`
	Summary           string             `json:"summary"`
	State             string             `json:"state"`
	EvaluatedAt       time.Time          `json:"evaluated_at"`
	Evaluated         bool               `json:"evaluated"`
	Claimable         bool               `json:"claimable"`
	Rank              int                `json:"rank,omitempty"`
	Score             float64            `json:"score"`
	Components        ScheduleComponents `json:"components"`
	Route             string             `json:"route"`
	RouteCount        int                `json:"route_count"`
	LargestRouteCount int                `json:"largest_route_count"`
	WaitingSeconds    int64              `json:"waiting_seconds"`
	FairWait          bool               `json:"fair_wait"`
	SelectionReason   string             `json:"selection_reason"`
	WaitReason        string             `json:"wait_reason,omitempty"`
	BlockedReason     string             `json:"blocked_reason,omitempty"`
	RequiresMissing   []map[string]any   `json:"requires_missing,omitempty"`
}

type SchedulingReport struct {
	EvaluatedAt    time.Time                   `json:"evaluated_at"`
	OpenTotal      int                         `json:"open_total"`
	ClaimableTotal int                         `json:"claimable_total"`
	CandidateCount int                         `json:"candidate_count"`
	Rows           []IntentScheduleExplanation `json:"rows"`
	LastDispatch   *IntentScheduleExplanation  `json:"last_dispatch,omitempty"`
	Status         ReadStatus                  `json:"read_status"`
}

// goalGapCandidateExtension returns claimable open intents linked to a finished
// goal gap that did not make it into the priority-ordered candidate window.
// Without this, GoalGap +100 can only ever land on candidates that already
// outranked everything else — i.e. never on the branch that a starving goal
// actually needs.
func (s *ExplorationStore) goalGapCandidateExtension(existing []*Node) ([]*Node, error) {
	have := make(map[int64]bool, len(existing))
	for _, n := range existing {
		if n != nil {
			have[n.ID] = true
		}
	}
	gapIDs, err := s.OpenGoalGapIDs(16)
	if err != nil || len(gapIDs) == 0 {
		return nil, err
	}
	// nodeCols 无表别名：JOIN 时必须显式前缀，否则 created_at 等列歧义。
	const aliasedCols = `n.id, n.kind, n.payload, n.priority, n.state, COALESCE(n.origin,''), COALESCE(n.owner,''), COALESCE(n.blocked_reason,''), COALESCE(n.delete_reason,''), COALESCE(n.semantic_outcome,''), COALESCE(n.semantic_note,''), n.created_at, n.logical_session_id, n.execution_generation, n.content_version`
	rows, err := s.db.Query(`SELECT `+aliasedCols+` FROM exploration_nodes n
JOIN exploration_edges e ON e.exploration_id=n.exploration_id AND e.dst_id=n.id AND e.rel='spawns' AND e.src_id=ANY($2::bigint[])
WHERE n.exploration_id=$1 AND n.kind='intent' AND n.state='open' AND `+intentClaimableSQL+`
ORDER BY n.priority DESC, n.id ASC LIMIT 64`, s.expID, gapIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	nodes, err := scanNodes(rows)
	if err != nil {
		return nil, err
	}
	out := nodes[:0]
	for _, n := range nodes {
		if n != nil && !have[n.ID] {
			out = append(out, n)
		}
	}
	return out, nil
}

func (s *ExplorationStore) rankedFrontier(limit int, now time.Time) ([]*Node, error) {
	candidates, _, _, err := s.rankedFrontierWithSignals(limit, now)
	return candidates, err
}

func (s *ExplorationStore) rankedFrontierWithSignals(limit int, now time.Time) ([]*Node, map[int64]string, IntentDispatchSignals, error) {
	candidateLimit := limit * 6
	if candidateLimit < 120 {
		candidateLimit = 120
	}
	if candidateLimit > 500 {
		candidateLimit = 500
	}
	candidates, err := s.Frontier(candidateLimit)
	if err != nil {
		return nil, nil, IntentDispatchSignals{}, err
	}
	// A goal whose branches all sit below the priority window is still starving.
	// Pull its linked intents into the candidate set explicitly instead of
	// letting the +100 gap bonus land on nobody.
	if extras, gerr := s.goalGapCandidateExtension(candidates); gerr == nil && len(extras) > 0 {
		candidates = append(candidates, extras...)
	}
	if len(candidates) >= candidateLimit {
		extra, err := s.frontierDivergentTail(candidates, limit)
		if err != nil {
			return nil, nil, IntentDispatchSignals{}, err
		}
		candidates = append(candidates, extra...)
	}
	ids := make([]int64, 0, len(candidates))
	for _, n := range candidates {
		ids = append(ids, n.ID)
	}
	routes, err := s.IntentRoutes(ids)
	if err != nil {
		return nil, nil, IntentDispatchSignals{}, err
	}
	active, err := s.DependencyActiveSources(ids)
	if err != nil {
		return nil, nil, IntentDispatchSignals{}, err
	}
	focus, _ := s.GetExplorationFocus()
	signals, _ := s.IntentDispatchSignals(ids, routes)
	counts := map[string]int{}
	largest := 0
	for _, route := range routes {
		counts[route]++
		if counts[route] > largest {
			largest = counts[route]
		}
	}
	tiers := make(map[int64]int, len(candidates))
	for _, n := range candidates {
		r := routes[n.ID]
		sc, tier := scoreIntentWithSignals(n, now, r, counts[r], largest, active[n.ID], focus, signals)
		n.Schedule = sc
		tiers[n.ID] = tier
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		ta, tb := tiers[a.ID], tiers[b.ID]
		if ta != tb {
			return ta > tb
		}
		if a.Schedule.Components.GoalTier != b.Schedule.Components.GoalTier {
			return a.Schedule.Components.GoalTier > b.Schedule.Components.GoalTier
		}
		if (a.Schedule.Components.GoalGap > 0) != (b.Schedule.Components.GoalGap > 0) {
			return a.Schedule.Components.GoalGap > 0
		}
		if a.Schedule.FairWait != b.Schedule.FairWait {
			return a.Schedule.FairWait
		}
		if a.Schedule.FairWait && !intentActiveSince(a).Equal(intentActiveSince(b)) {
			return intentActiveSince(a).Before(intentActiveSince(b))
		}
		if a.Schedule.Score != b.Schedule.Score {
			return a.Schedule.Score > b.Schedule.Score
		}
		return a.ID < b.ID
	})
	for i, n := range candidates {
		n.Schedule.Rank = i + 1
		if i > 0 {
			n.Schedule.WaitReasons = append(n.Schedule.WaitReasons, "earlier_candidates")
		}
		if n.Schedule.Components.Dependency < 0 {
			n.Schedule.WaitReasons = append(n.Schedule.WaitReasons, "advisory_dependency")
		}
	}
	return candidates, routes, signals, nil
}

// BreadthReserveSlots returns the number of concurrent worker slots forcibly
// reserved for independent non-dominant routes when multi-worker capacity exists.
func BreadthReserveSlots(workers int) int {
	if workers < 3 {
		return 0
	}
	reserve := workers / 4
	if reserve < 1 {
		reserve = 1
	}
	if reserve > 2 {
		reserve = 2
	}
	return reserve
}

// applyBreadthSlotReservation prevents one dominant route from occupying every
// concurrent worker when qualifying alternative routes (Priority >= 4, not
// cooled by 5 consecutive empty runs, no active dependency wait) are queued.
// Falls back cleanly to the unmodified ranked slice if no alternative qualifies.
func applyBreadthSlotReservation(ranked []*Node, routes map[int64]string, signals IntentDispatchSignals, workers int) []*Node {
	reserve := BreadthReserveSlots(workers)
	if reserve <= 0 || len(ranked) <= 1 || ranked[0] == nil {
		return ranked
	}
	maxPerRoute := workers - reserve
	if maxPerRoute < 1 {
		maxPerRoute = 1
	}
	headRoute := routes[ranked[0].ID]
	if signals.RunningByRoute[headRoute] < maxPerRoute {
		return ranked
	}
	bestIdleIdx := -1
	bestActiveIdx := -1
	for i := 1; i < len(ranked); i++ {
		cand := ranked[i]
		if cand == nil || cand.Priority < 4 {
			continue
		}
		if cand.Schedule != nil && cand.Schedule.Components.Dependency < 0 {
			continue
		}
		r := routes[cand.ID]
		if r == headRoute || signals.RouteMomentum[r] <= -40 {
			continue
		}
		// When a goal has no live work, breadth must not steal the slot from the
		// goal gap. Only a candidate linked to a gap goal may be promoted.
		if signals.GoalGapCount > 0 && !signals.GoalDemand[cand.ID] {
			continue
		}
		rc := signals.RunningByRoute[r]
		if rc >= maxPerRoute {
			continue
		}
		if rc == 0 {
			bestIdleIdx = i
			break
		}
		if bestActiveIdx < 0 || rc < signals.RunningByRoute[routes[ranked[bestActiveIdx].ID]] {
			bestActiveIdx = i
		}
	}
	pick := bestIdleIdx
	if pick < 0 {
		pick = bestActiveIdx
	}
	if pick < 0 {
		return ranked
	}
	out := make([]*Node, 0, len(ranked))
	picked := ranked[pick]
	if picked.Schedule != nil {
		picked.Schedule.SelectionReason = "breadth_slot_reserve"
	}
	out = append(out, picked)
	for i, n := range ranked {
		if i != pick {
			out = append(out, n)
		}
	}
	return out
}

func payloadAssetIDs(p map[string]any) []int64 {
	raw, ok := p["asset_ids"].([]any)
	if !ok || len(raw) == 0 {
		return nil
	}
	out := make([]int64, 0, len(raw))
	for _, item := range raw {
		switch v := item.(type) {
		case float64:
			if int64(v) > 0 {
				out = append(out, int64(v))
			}
		case int64:
			if v > 0 {
				out = append(out, v)
			}
		}
	}
	return out
}

// intentActiveSince is the timestamp used for fairness/aging. A parked branch
// that was just resumed must not inherit its original age (and the fair-wait
// promotion that comes with it); resumed_at restarts the clock.
func intentActiveSince(n *Node) time.Time {
	if n == nil {
		return time.Time{}
	}
	at := n.CreatedAt
	var p struct {
		ResumedAt string `json:"resumed_at"`
	}
	if len(n.Payload) > 0 && json.Unmarshal(n.Payload, &p) == nil && strings.TrimSpace(p.ResumedAt) != "" {
		if t, err := time.Parse(time.RFC3339, p.ResumedAt); err == nil && t.After(at) {
			at = t
		}
	}
	return at
}

func scoreIntentWithSignals(n *Node, now time.Time, route string, count, largest int, activeDependency bool, focus ExplorationFocus, signals IntentDispatchSignals) (*IntentScheduleExplanation, int) {
	var p map[string]any
	_ = json.Unmarshal(n.Payload, &p)
	activeSince := intentActiveSince(n)
	age := now.Sub(activeSince).Minutes()
	if activeSince.IsZero() || age < 0 {
		age = 0
	}
	// Bounded aging caps at +80 so old low-priority breadth intents never outrank
	// higher priority / focused deep chains, while still breaking same-tier ties.
	aging := age * 2.5
	if aging > 80 {
		aging = 80
	}
	c := ScheduleComponents{
		Priority: float64(n.Priority) * 100,
		Aging:    aging,
	}
	assetIDs := payloadAssetIDs(p)
	if signals.GoalOpen[n.ID] {
		// Soft goal-relevance signal: enough to break same-tier ties, deliberately
		// smaller than focus/momentum so it cannot override a real deep chain.
		c.Goal = 40
	}
	if signals.GoalStale[n.ID] {
		c.Goal += 40
	}
	if signals.GoalDemand[n.ID] {
		// A goal with no live branch (or only branches that produced nothing) is
		// an actual gap, not a tie-breaker. This bonus enters the tier so
		// FairWait/breadth promotion of an unrelated old branch cannot push it
		// down.
		c.GoalGap = 100
	}
	// Goal relevance must be able to move tiers, not just break same-tier ties.
	// priority is self-assigned by the planner (which routinely writes 8-10 on
	// whatever it just invented), so a +1 shift would merely tie a one-point
	// priority gap. Serving an open goal is worth two priority points: a P5
	// goal branch beats a P7 side branch, while a genuinely high-priority
	// breakthrough (P8+) still wins. Drift only loses one tier — real side
	// discoveries keep most of their upside.
	// Only a host-verified goal link earns the +2 tier. An unverified label
	// (payload.goal_link_verified=false) keeps the soft Goal +40 but cannot
	// outbid real work — that is the whole point of the check.
	if signals.GoalOpen[n.ID] && !signals.GoalLinkUnverified[n.ID] {
		c.GoalTier = 2
	}
	if signals.GoalGapCount > 0 && signals.DriftedUnlinked[n.ID] {
		c.GoalTier = -1
	}
	if focus.HasTargets() {
		if focus.Matches(route, assetIDs) {
			if focus.Mode == ExploreModeDeepen {
				c.Focus = 200
			} else {
				c.Focus = 100
			}
		} else if focus.Mode == ExploreModeDeepen {
			c.Focus = -80
		}
	}
	c.YieldMomentum = signals.AncestryBonus[n.ID] + signals.RouteMomentum[route]
	// While a goal is starving, halve (not zero) the lineage/momentum pull of
	// drifted unlinked branches: genuine side discoveries keep their upside but
	// stop outbidding work that serves an open goal.
	if signals.GoalGapCount > 0 && signals.DriftedUnlinked[n.ID] && c.YieldMomentum > 0 {
		c.YieldMomentum *= 0.5
	}
	running := signals.RunningByRoute[route]
	if running > 0 {
		c.Congestion = -float64(running) * 25
	}
	// Only spread unexplored equal routes in pure explore mode; never penalize
	// depth on a focused or high-momentum chain.
	if focus.Mode != ExploreModeDeepen && c.Focus == 0 && c.YieldMomentum <= 0 {
		c.Route = float64(largest-count) * 4
	}
	if activeDependency {
		c.Dependency = -100
	}
	if resume, _ := p["resume_after_restart"].(bool); resume {
		c.Restart = 100000
	}
	if attempts, ok := p["attempts"].(float64); ok {
		c.Retries = -attempts * 12
	}
	totalScore := c.Priority + c.Focus + c.Goal + c.GoalGap + c.YieldMomentum + c.Dependency + c.Restart + c.Congestion + c.Route + c.Aging + c.Retries
	// Quantize structural value into 100-pt tiers so same-tier FairWait imposes a
	// strict weak order without ever allowing stale low-priority items to preempt
	// focused or high-priority deep-exploitation steps. Excess per-route running
	// (>=2) applies tier damping, and long-waited healthy explore branches (>=30m,
	// P>=4) earn +1 tier promotion so they do not starve indefinitely across tiers.
	excessCongestion := 0.0
	if running >= 2 {
		excessCongestion = -float64(running-1) * 100
	}
	fairPromotion := 0.0
	// A 30-minute-old side branch used to earn the same +100 as a starving goal.
	// While any goal has no productive live branch, age may not outbid it.
	if focus.Mode != ExploreModeDeepen && c.Focus == 0 && n.Priority >= 4 && signals.RouteMomentum[route] >= 0 && age >= 30 && signals.GoalGapCount == 0 {
		fairPromotion = 100
	}
	tier := int(math.Floor((c.Priority + c.Focus + c.GoalGap + c.YieldMomentum + c.Dependency + c.Restart + excessCongestion + fairPromotion + float64(c.GoalTier)*100) / 100.0))

	fair := frontierOverdue(n, now)
	reason := "score_then_id"
	switch {
	case fair:
		reason = "same_tier_fair_wait"
	case c.GoalGap > 0:
		reason = "goal_gap"
	case c.Focus > 0:
		reason = "focus_deepen"
	case c.Goal > 0:
		reason = "goal_linked"
	case c.YieldMomentum > 0:
		reason = "yield_momentum"
	}
	return &IntentScheduleExplanation{
		IntentID: n.ID, Summary: payloadSummary(n.Payload), State: n.State, EvaluatedAt: now, Evaluated: true,
		Claimable: true, Score: totalScore, Components: c, Route: route,
		RouteCount: count, LargestRouteCount: largest, WaitingSeconds: int64(age * 60), FairWait: fair, SelectionReason: reason,
	}, tier
}

func payloadSummary(raw json.RawMessage) string {
	var p struct {
		Summary string `json:"summary"`
	}
	_ = json.Unmarshal(raw, &p)
	return p.Summary
}

// A report uses a read snapshot; counts and score components never mix revisions.
// Preview always uses the production batch size even if the UI asks for more rows.
func (s *ExplorationStore) ScheduleReport(limit int, focusID int64) (*SchedulingReport, error) {
	if !s.InReadSnapshot() {
		var out *SchedulingReport
		err := s.ReadSnapshot(context.Background(), func(_ *DB, view *ExplorationStore) error {
			var err error
			out, err = view.ScheduleReport(limit, focusID)
			return err
		})
		return out, err
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	now := time.Now()
	ranked, err := s.rankedFrontier(DispatchBatchSize, now)
	if err != nil {
		return nil, err
	}
	snap, err := s.IntentDispatchSnapshot()
	if err != nil {
		return nil, err
	}
	out := &SchedulingReport{EvaluatedAt: now, OpenTotal: snap.Open, ClaimableTotal: snap.Claimable, CandidateCount: len(ranked), Rows: []IntentScheduleExplanation{}}
	if focusID > 0 {
		n, err := s.GetNode(focusID)
		if err != nil {
			return nil, err
		}
		if n == nil || n.Kind != KindIntent {
			return nil, fmt.Errorf("intent not found")
		}
		var saved struct {
			Snapshot *IntentScheduleExplanation `json:"dispatch_snapshot"`
		}
		_ = json.Unmarshal(n.Payload, &saved)
		if saved.Snapshot != nil && saved.Snapshot.IntentID == n.ID && !saved.Snapshot.EvaluatedAt.IsZero() && saved.Snapshot.Evaluated {
			out.LastDispatch = saved.Snapshot
		}
		for _, r := range ranked {
			if r.ID == focusID {
				out.Rows = append(out.Rows, *r.Schedule)
				break
			}
		}
		if len(out.Rows) == 0 {
			_ = s.PopulateEvidenceReadState([]*Node{n})
			out.Rows = append(out.Rows, s.unevaluatedSchedule(n, now))
		}
		out.Status = ReadSetStatus(1, 1, "")
		return out, nil
	}
	for _, n := range ranked {
		if len(out.Rows) >= limit {
			break
		}
		out.Rows = append(out.Rows, *n.Schedule)
	}
	if len(out.Rows) < limit {
		blocked, err := s.ListBlockedOpenIntents(limit - len(out.Rows))
		if err != nil {
			return nil, err
		}
		if len(blocked) > 0 {
			blockedIDs := make([]int64, 0, len(blocked))
			for _, b := range blocked {
				blockedIDs = append(blockedIDs, b.IntentID)
			}
			nodes, err := s.NodesByIDs(blockedIDs)
			if err != nil {
				return nil, err
			}
			_ = s.PopulateEvidenceReadState(nodes)
			byID := make(map[int64]*Node, len(nodes))
			for _, n := range nodes {
				if n != nil {
					byID[n.ID] = n
				}
			}
			for _, b := range blocked {
				if n := byID[b.IntentID]; n != nil {
					out.Rows = append(out.Rows, s.unevaluatedSchedule(n, now))
				}
			}
		}
	}
	out.Status = ReadSetStatus(int64(snap.Open), len(out.Rows), "scheduling?intent_id=<id>")
	return out, nil
}

func (s *ExplorationStore) unevaluatedSchedule(n *Node, now time.Time) IntentScheduleExplanation {
	age := now.Sub(n.CreatedAt).Seconds()
	if age < 0 {
		age = 0
	}
	reason := "not_open"
	claimable := false
	if n.State == "open" {
		// Classification only; no invented score outside the actual candidate window.
		var ready bool
		err := s.db.QueryRow(`SELECT `+intentClaimableSQL+` FROM exploration_nodes n WHERE n.id=$1 AND n.exploration_id=$2`, n.ID, s.expID).Scan(&ready)
		if err != nil {
			reason = "read_unknown"
		} else if ready {
			claimable = true
			reason = "outside_candidate_window"
		} else {
			reason = "strict_dependency"
		}
	}
	return IntentScheduleExplanation{IntentID: n.ID, Summary: payloadSummary(n.Payload), State: n.State, EvaluatedAt: now,
		Claimable: claimable, WaitingSeconds: int64(age), SelectionReason: reason, WaitReason: reason, WaitReasons: []string{reason},
		BlockedReason: n.BlockedReason, RequiresMissing: n.RequiresMissing}
}
