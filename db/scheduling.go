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
	// GoalTier is the only tier-level goal shift: -1 for silent-drift intents
	// while an actionable goal gap exists. Ordinary goal relevance is the
	// score-only Goal component (soft +40); it must not outrank a P8 explicitly
	// declared exploration branch.
	GoalTier       int     `json:"goal_tier"`
	YieldMomentum  float64 `json:"yield_momentum"`
	CostEfficiency float64 `json:"cost_efficiency,omitempty"`
	Dependency     float64 `json:"dependency"`
	Restart        float64 `json:"restart"`
	Congestion     float64 `json:"congestion"`
	Route          float64 `json:"route"`
	Aging          float64 `json:"aging"`
	Retries        float64 `json:"retries"`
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
	return s.rankedFrontierWithSignalsFiltered(limit, now, false)
}

func (s *ExplorationStore) rankedFrontierWithSignalsFiltered(limit int, now time.Time, excludeValidation bool) ([]*Node, map[int64]string, IntentDispatchSignals, error) {
	if !s.InReadSnapshot() {
		var (
			candidates []*Node
			routes     map[int64]string
			signals    IntentDispatchSignals
		)
		err := s.ReadSnapshot(context.Background(), func(_ *DB, view *ExplorationStore) error {
			var rerr error
			candidates, routes, signals, rerr = view.rankedFrontierWithSignalsFiltered(limit, now, excludeValidation)
			return rerr
		})
		return candidates, routes, signals, err
	}
	candidateLimit := limit * 6
	if candidateLimit < 120 {
		candidateLimit = 120
	}
	if candidateLimit > 500 {
		candidateLimit = 500
	}
	candidates, err := s.frontierFiltered(candidateLimit, excludeValidation)
	if err != nil {
		return nil, nil, IntentDispatchSignals{}, err
	}
	// A goal whose branches all sit below the priority window is still starving.
	// Pull its linked intents into the candidate set explicitly instead of
	// letting the +100 gap bonus land on nobody.
	if extras, gerr := s.goalGapCandidateExtension(candidates); gerr == nil && len(extras) > 0 {
		if excludeValidation {
			filtered := extras[:0]
			for _, n := range extras {
				if n != nil && !IntentIsPlaybookValidation(n) {
					filtered = append(filtered, n)
				}
			}
			extras = filtered
		}
		candidates = append(candidates, extras...)
	}
	if len(candidates) >= candidateLimit {
		extra, err := s.frontierDivergentTail(candidates, limit, excludeValidation)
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
		// Goal-gap, deepen-focused, and high-yield breakthrough intents are
		// protected from being preempted by stale same-tier FairWait branches,
		// without overriding higher-scoring non-FairWait intents in the same tier.
		if a.Schedule.FairWait != b.Schedule.FairWait {
			aProtected := a.Schedule.Components.GoalGap > 0 || a.Schedule.Components.Focus >= 100 || a.Schedule.Components.YieldMomentum >= 60
			bProtected := b.Schedule.Components.GoalGap > 0 || b.Schedule.Components.Focus >= 100 || b.Schedule.Components.YieldMomentum >= 60
			if aProtected != bProtected {
				return aProtected
			}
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

// KnownCVEConcurrencyCap returns the soft concurrency cap for simultaneous
// known-CVE / historical component-advisory checks when non-CVE target-native
// intents are claimable. Keeps >=2/3 of workers on target-own attack surfaces
// (custom code, APIs, authz/IDOR, business logic, other ports/services,
// misconfigurations) even after an exact CMS version is identified.
func KnownCVEConcurrencyCap(workers int) int {
	if workers <= 1 {
		return 1
	}
	c := workers / 3
	if c < 1 {
		c = 1
	}
	return c
}

const knownCVEBreadthBucket = "__known_cve__"

func breadthBucketFor(n *Node, routes map[int64]string) string {
	if IntentIsKnownCVE(n) {
		return knownCVEBreadthBucket
	}
	return routes[n.ID]
}

func breadthRunningFor(bucket string, signals IntentDispatchSignals) int {
	rc := signals.RunningByRoute[bucket]
	if bucket == knownCVEBreadthBucket && signals.KnownCVERunning > rc {
		return signals.KnownCVERunning
	}
	return rc
}

// applyBreadthSlotReservation prevents one dominant route (or a cluster of
// known-CVE intents disguised under distinct CVE IDs) from occupying every
// concurrent worker when qualifying alternative routes (Priority >= 4, not
// cooled by 5 consecutive empty runs, no active dependency wait) are queued.
// Falls back cleanly to the unmodified ranked slice if no alternative qualifies.
func applyBreadthSlotReservation(ranked []*Node, routes map[int64]string, signals IntentDispatchSignals, workers int) []*Node {
	reserve := BreadthReserveSlots(workers)
	if reserve <= 0 || len(ranked) <= 1 || ranked[0] == nil {
		return ranked
	}
	// Under active deepen focus with multi-worker concurrency, still preserve
	// up to 2 independent breadth slots (when workers >= 4) so divergent attack
	// angles keep moving alongside the focused chain.
	if ranked[0].Schedule != nil && ranked[0].Schedule.Components.Focus >= 100 && reserve > 2 {
		reserve = 2
	}
	maxPerRoute := workers - reserve
	if maxPerRoute < 1 {
		maxPerRoute = 1
	}
	headBucket := breadthBucketFor(ranked[0], routes)
	headLimit := maxPerRoute
	if headBucket == knownCVEBreadthBucket {
		if cveCap := KnownCVEConcurrencyCap(workers); cveCap < headLimit {
			headLimit = cveCap
		}
	}
	if breadthRunningFor(headBucket, signals) < headLimit {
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
		if signals.ActionableGoalGap && signals.DriftedUnlinked[cand.ID] {
			continue
		}
		r := routes[cand.ID]
		b := breadthBucketFor(cand, routes)
		if b == headBucket || signals.RouteMomentum[r] <= -40 {
			continue
		}
		rc := breadthRunningFor(b, signals)
		if rc >= maxPerRoute {
			continue
		}
		if rc == 0 {
			bestIdleIdx = i
			break
		}
		if bestActiveIdx < 0 || rc < breadthRunningFor(breadthBucketFor(ranked[bestActiveIdx], routes), signals) {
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

// TopicAffinityHint describes the route and target assets of the intent most
// recently finished in a task, used for soft topic-affine routing (KV cache &
// run-dir warmth) without ever overriding BreadthReserveSlots, GoalGap, or FairWait.
type TopicAffinityHint struct {
	Route    string
	AssetIDs []int64
}

func topicAffinityMatches(cand *Node, hint TopicAffinityHint) bool {
	if cand == nil {
		return false
	}
	if hint.Route != "" && cand.Schedule != nil && strings.EqualFold(cand.Schedule.Route, hint.Route) {
		return true
	}
	if len(hint.AssetIDs) == 0 {
		return false
	}
	var p map[string]any
	if json.Unmarshal(cand.Payload, &p) != nil {
		return false
	}
	candAssets := payloadAssetIDs(p)
	if len(candAssets) == 0 {
		return false
	}
	want := make(map[int64]bool, len(hint.AssetIDs))
	for _, id := range hint.AssetIDs {
		if id > 0 {
			want[id] = true
		}
	}
	for _, id := range candAssets {
		if want[id] {
			return true
		}
	}
	return false
}

// ApplyTopicAffinity softly promotes the highest-ranked candidate matching hint
// (same route or overlapping asset_ids) when its score is within maxScoreGap of
// ranked[0]. It strictly yields to breadth_slot_reserve, GoalGap, and FairWait.
func ApplyTopicAffinity(ranked []*Node, hint TopicAffinityHint, maxScoreGap float64) []*Node {
	if len(ranked) <= 1 || ranked[0] == nil || ranked[0].Schedule == nil {
		return ranked
	}
	if hint.Route == "" && len(hint.AssetIDs) == 0 {
		return ranked
	}
	if maxScoreGap <= 0 {
		maxScoreGap = 25
	}
	head := ranked[0]
	// Never override explicit breadth slot reservation, starving goal gaps, or fair wait.
	if head.Schedule.SelectionReason == "breadth_slot_reserve" ||
		head.Schedule.FairWait ||
		head.Schedule.Components.GoalGap > 0 {
		return ranked
	}
	// Head already matches the warm topic — keep it.
	if topicAffinityMatches(head, hint) {
		return ranked
	}
	pick := -1
	for i := 1; i < len(ranked); i++ {
		cand := ranked[i]
		if cand == nil || cand.Schedule == nil {
			continue
		}
		if cand.Schedule.Components.Dependency < 0 {
			continue
		}
		if head.Schedule.Score-cand.Schedule.Score > maxScoreGap {
			continue
		}
		if topicAffinityMatches(cand, hint) {
			pick = i
			break
		}
	}
	if pick < 0 {
		return ranked
	}
	out := make([]*Node, 0, len(ranked))
	picked := ranked[pick]
	picked.Schedule.SelectionReason = "topic_affine_routing"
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
	// Bounded aging caps at +40 so old peripheral intents never outscore
	// Goal/GoalGap/Focus/Breakthrough branches in the same tier, while still
	// breaking equal-value ties gracefully.
	aging := age * 1.5
	if aging > 40 {
		aging = 40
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
		// A starving goal with an actionable candidate earns +1 tier (+100) so
		// stale side branches cannot starve active objectives.
		c.GoalGap = 100
	}
	if signals.ActionableGoalGap && signals.DriftedUnlinked[n.ID] {
		// Silent drift without goal_id or goal_unlinked_reason loses one tier
		// while a starving goal has actionable work waiting.
		c.GoalTier = -1
	}
	if focus.HasTargets() {
		if focus.Matches(route, assetIDs) {
			if focus.Mode == ExploreModeDeepen {
				c.Focus = 120
			} else {
				c.Focus = 40
			}
		} else if focus.Mode == ExploreModeDeepen {
			c.Focus = -40
		}
	}
	c.YieldMomentum = signals.AncestryBonus[n.ID] + signals.RouteMomentum[route]
	if signals.RouteCostPenalty != nil {
		c.CostEfficiency = signals.RouteCostPenalty[route]
	}
	// While a goal is starving, halve (not zero) the lineage/momentum pull of
	// drifted unlinked branches: genuine side discoveries keep their upside but
	// stop outbidding work that serves an open goal.
	if signals.ActionableGoalGap && signals.DriftedUnlinked[n.ID] && c.YieldMomentum > 0 {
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
	totalScore := c.Priority + c.Focus + c.Goal + c.GoalGap + c.YieldMomentum + c.CostEfficiency + c.Dependency + c.Restart + c.Congestion + c.Route + c.Aging + c.Retries
	// Keep congestion strictly as a gentle same-tier score signal (c.Congestion = -25*running)
	// without dropping an entire priority tier when the model intentionally parallels work.
	fairPromotion := 0.0
	if focus.Mode != ExploreModeDeepen && c.Focus == 0 && n.Priority >= 4 && signals.RouteMomentum[route] >= 0 && age >= 30 && !signals.ActionableGoalGap {
		fairPromotion = 100
	}
	// Quantize structural value into 100-pt tiers: explicit Priority stays the
	// anchor, while matching deepen Focus (+100 tier), starving GoalGap (+100),
	// and silent-drift GoalTier (-100) provide balanced +1/-1 tier gravity.
	// Non-matching deepen Focus (-40) stays strictly within-tier so math.Floor
	// never drops a non-focused intent an extra tier (ensuring an explicit +2
	// priority jump from Planner, e.g. P7 non-focused vs P5 focused, always wins
	// on tier: 7 > 6).
	focusTier := 0.0
	if focus.Mode == ExploreModeDeepen && c.Focus > 0 {
		focusTier = 100
	}
	tier := int(math.Floor((c.Priority + focusTier + c.GoalGap + c.Dependency + c.Restart + fairPromotion + float64(c.GoalTier)*100) / 100.0))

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
