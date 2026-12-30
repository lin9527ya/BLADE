package db

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

const (
	ExploreModeExplore = "explore"
	ExploreModeDeepen  = "deepen"
	ParkReasonFocus    = "deferred_for_focus"
	ParkReasonRetired  = "retired"
	// goalStaleAfter marks an open goal with no proof evidence as stale after
	// this long. It is a scheduling hint, not a terminal rule.
	goalStaleAfter = 30 * time.Minute
)

// ExplorationFocus 持久化当前探索任务的焦点策略（广度探索 vs 收敛深挖）。
// 存放在 explorations.exploration_focus 列，跨 Planner 热会话与进程重启保留。
type ExplorationFocus struct {
	Mode            string   `json:"mode"`                      // explore | deepen
	FocusRoutes     []string `json:"focus_routes,omitempty"`    // contract.route / risk_area / asset:<id>
	FocusAssetIDs   []int64  `json:"focus_asset_ids,omitempty"` // 焦点资产 id
	FocusNote       string   `json:"focus_note,omitempty"`
	Reason          string   `json:"reason,omitempty"`
	UpdatedAt       string   `json:"updated_at,omitempty"`
	DeepenStartedAt string   `json:"deepen_started_at,omitempty"`
}

// NormalizeExplorationFocus 规整 mode、去重路由和资产 ID。
func NormalizeExplorationFocus(f ExplorationFocus) ExplorationFocus {
	mode := strings.ToLower(strings.TrimSpace(f.Mode))
	if mode != ExploreModeDeepen {
		mode = ExploreModeExplore
	}
	f.Mode = mode
	if len(f.FocusRoutes) > 0 {
		seen := map[string]bool{}
		clean := make([]string, 0, len(f.FocusRoutes))
		for _, r := range f.FocusRoutes {
			r = NormalizeRouteKey(r)
			if r == "" || seen[r] {
				continue
			}
			seen[r] = true
			clean = append(clean, r)
		}
		f.FocusRoutes = clean
	}
	if len(f.FocusAssetIDs) > 0 {
		seen := map[int64]bool{}
		clean := make([]int64, 0, len(f.FocusAssetIDs))
		for _, id := range f.FocusAssetIDs {
			if id <= 0 || seen[id] {
				continue
			}
			seen[id] = true
			clean = append(clean, id)
		}
		f.FocusAssetIDs = clean
	}
	f.FocusNote = strings.TrimSpace(f.FocusNote)
	f.Reason = strings.TrimSpace(f.Reason)
	f.UpdatedAt = strings.TrimSpace(f.UpdatedAt)
	f.DeepenStartedAt = strings.TrimSpace(f.DeepenStartedAt)
	return f
}

func elapsedSinceRFC3339(ts string, now time.Time) (time.Duration, bool) {
	if strings.TrimSpace(ts) == "" {
		return 0, false
	}
	at, err := time.Parse(time.RFC3339, ts)
	if err != nil {
		return 0, false
	}
	age := now.Sub(at)
	if age < 0 {
		age = 0
	}
	return age, true
}

// Age reports how long ago the focus was last set. ok=false means the focus has
// no valid timestamp (legacy persisted focus written before UpdatedAt existed).
func (f ExplorationFocus) Age(now time.Time) (time.Duration, bool) {
	return elapsedSinceRFC3339(f.UpdatedAt, now)
}

// DeepenAge reports how long ago the current continuous deepen phase began.
func (f ExplorationFocus) DeepenAge(now time.Time) (time.Duration, bool) {
	return elapsedSinceRFC3339(f.DeepenStartedAt, now)
}

func sameFocusTargets(a, b ExplorationFocus) bool {
	if len(a.FocusRoutes) != len(b.FocusRoutes) || len(a.FocusAssetIDs) != len(b.FocusAssetIDs) {
		return false
	}
	ar := make([]string, len(a.FocusRoutes))
	br := make([]string, len(b.FocusRoutes))
	for i := range a.FocusRoutes {
		ar[i] = strings.ToLower(a.FocusRoutes[i])
		br[i] = strings.ToLower(b.FocusRoutes[i])
	}
	sort.Strings(ar)
	sort.Strings(br)
	for i := range ar {
		if ar[i] != br[i] {
			return false
		}
	}
	aa := append([]int64(nil), a.FocusAssetIDs...)
	ba := append([]int64(nil), b.FocusAssetIDs...)
	sort.Slice(aa, func(i, j int) bool { return aa[i] < aa[j] })
	sort.Slice(ba, func(i, j int) bool { return ba[i] < ba[j] })
	for i := range aa {
		if aa[i] != ba[i] {
			return false
		}
	}
	return true
}

// HasTargets reports whether at least one focus route or asset anchor is configured.
func (f ExplorationFocus) HasTargets() bool {
	return len(f.FocusRoutes) > 0 || len(f.FocusAssetIDs) > 0
}

// Matches reports whether an intent's route or target assets belong to the active focus.
func (f ExplorationFocus) Matches(route string, assetIDs []int64) bool {
	if !f.HasTargets() {
		return false
	}
	route = NormalizeRouteKey(route)
	if route != "" {
		for _, fr := range f.FocusRoutes {
			if NormalizeRouteKey(fr) == route {
				return true
			}
		}
	}
	if len(assetIDs) > 0 && len(f.FocusAssetIDs) > 0 {
		want := make(map[int64]bool, len(f.FocusAssetIDs))
		for _, id := range f.FocusAssetIDs {
			want[id] = true
		}
		for _, id := range assetIDs {
			if want[id] {
				return true
			}
		}
	}
	return false
}

// GetExplorationFocus reads the exploration's active explore/deepen focus configuration.
func (s *ExplorationStore) GetExplorationFocus() (ExplorationFocus, error) {
	if s == nil || s.db == nil {
		return ExplorationFocus{Mode: ExploreModeExplore}, nil
	}
	var raw []byte
	err := s.db.QueryRow(`SELECT COALESCE(exploration_focus, '{}'::jsonb) FROM explorations WHERE id=$1`, s.expID).Scan(&raw)
	if err == sql.ErrNoRows {
		return ExplorationFocus{Mode: ExploreModeExplore}, nil
	}
	if err != nil {
		return ExplorationFocus{Mode: ExploreModeExplore}, err
	}
	var f ExplorationFocus
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &f)
	}
	return NormalizeExplorationFocus(f), nil
}

// SetExplorationFocus atomically updates explorations.exploration_focus inside a blackboard operation.
func (s *ExplorationStore) SetExplorationFocus(f ExplorationFocus) error {
	nowStr := time.Now().UTC().Format(time.RFC3339)
	f = NormalizeExplorationFocus(f)
	if f.UpdatedAt == "" {
		f.UpdatedAt = nowStr
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if f.Mode == ExploreModeDeepen {
		if f.DeepenStartedAt == "" {
			var prevRaw []byte
			if qerr := tx.QueryRow(`SELECT COALESCE(exploration_focus, '{}'::jsonb) FROM explorations WHERE id=$1 FOR UPDATE`, s.expID).Scan(&prevRaw); qerr == nil && len(prevRaw) > 0 {
				var prev ExplorationFocus
				_ = json.Unmarshal(prevRaw, &prev)
				prev = NormalizeExplorationFocus(prev)
				if prev.Mode == ExploreModeDeepen && sameFocusTargets(prev, f) && prev.DeepenStartedAt != "" {
					f.DeepenStartedAt = prev.DeepenStartedAt
				}
			}
			if f.DeepenStartedAt == "" {
				f.DeepenStartedAt = f.UpdatedAt
			}
		}
	} else {
		f.DeepenStartedAt = ""
	}
	raw, err := json.Marshal(f)
	if err != nil {
		return err
	}
	if _, err := GraphOperationTx(tx, s.expID, "set_exploration_focus", f.Reason); err != nil {
		return err
	}
	res, err := tx.Exec(`UPDATE explorations SET exploration_focus=$2 WHERE id=$1`, s.expID, string(raw))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("exploration %d not found", s.expID)
	}
	return tx.Commit()
}

// RenewExplorationFocusLease refreshes updated_at on an active deepen focus without
// emitting a noisy focus-change operation row or resetting deepen_started_at.
func (s *ExplorationStore) RenewExplorationFocusLease() error {
	if s == nil || s.db == nil {
		return nil
	}
	nowStr := time.Now().UTC().Format(time.RFC3339)
	_, err := s.db.Exec(`UPDATE explorations
SET exploration_focus = jsonb_set(COALESCE(exploration_focus,'{}'::jsonb), '{updated_at}', to_jsonb($2::text), true)
WHERE id=$1 AND LOWER(COALESCE(exploration_focus->>'mode',''))=$3`, s.expID, nowStr, ExploreModeDeepen)
	return err
}

// ReprioritizeIntentUpdate describes one priority / park state adjustment for reprioritize_intents.
type ReprioritizeIntentUpdate struct {
	IntentID int64  `json:"intent_id"`
	Priority *int   `json:"priority,omitempty"` // 0..10
	Action   string `json:"action,omitempty"`   // keep | park | retire | resume
}

// ReprioritizeIntentResult describes the transactional outcome of updating one intent.
type ReprioritizeIntentResult struct {
	IntentID    int64  `json:"intent_id"`
	OldState    string `json:"old_state"`
	NewState    string `json:"new_state"`
	OldPriority int    `json:"old_priority"`
	NewPriority int    `json:"new_priority"`
	Changed     bool   `json:"changed"`
	Skipped     string `json:"skipped,omitempty"`
}

func clampIntentPriority(p int) int {
	if p < 0 {
		return 0
	}
	if p > 10 {
		return 10
	}
	return p
}

// BatchUpdateIntents atomically adjusts priorities and park/resume states on open/paused intents.
// Updates are sorted by IntentID before FOR UPDATE locking to avoid deadlocks.
func (s *ExplorationStore) BatchUpdateIntents(reason string, updates []ReprioritizeIntentUpdate) ([]ReprioritizeIntentResult, error) {
	return s.BatchUpdateIntentsAtRevision(reason, 0, updates)
}

// BatchUpdateIntentsAtRevision is BatchUpdateIntents with an optional optimistic
// concurrency check: expectedRevision > 0 rejects the batch when the blackboard
// moved since the planner read its snapshot, so stale plans are not applied.
func (s *ExplorationStore) BatchUpdateIntentsAtRevision(reason string, expectedRevision int64, updates []ReprioritizeIntentUpdate) ([]ReprioritizeIntentResult, error) {
	if len(updates) == 0 {
		return nil, fmt.Errorf("updates cannot be empty")
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return nil, fmt.Errorf("reason is required")
	}
	// Preserve caller order in output, while locking rows in ascending ID order.
	type indexed struct {
		idx int
		upd ReprioritizeIntentUpdate
	}
	ordered := make([]indexed, len(updates))
	for i, u := range updates {
		ordered[i] = indexed{idx: i, upd: u}
	}
	sort.Slice(ordered, func(i, j int) bool {
		return ordered[i].upd.IntentID < ordered[j].upd.IntentID
	})

	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if expectedRevision > 0 {
		var current int64
		if err := tx.QueryRow(`SELECT revision FROM blackboard_versions WHERE exploration_id=$1 FOR SHARE`, s.expID).Scan(&current); err != nil {
			return nil, err
		}
		if current != expectedRevision {
			return nil, fmt.Errorf("revision conflict: 快照 revision=%d，当前=%d，请重新读取黑板态势后再提交", expectedRevision, current)
		}
	}
	if _, err := GraphOperationTx(tx, s.expID, "reprioritize_intents", reason); err != nil {
		return nil, err
	}

	results := make([]ReprioritizeIntentResult, len(updates))
	seen := map[int64]bool{}
	for _, entry := range ordered {
		u := entry.upd
		res := ReprioritizeIntentResult{IntentID: u.IntentID}
		if u.IntentID <= 0 {
			res.Skipped = "invalid intent_id"
			results[entry.idx] = res
			continue
		}
		if seen[u.IntentID] {
			res.Skipped = "duplicate intent_id in batch"
			results[entry.idx] = res
			continue
		}
		seen[u.IntentID] = true

		action := strings.ToLower(strings.TrimSpace(u.Action))
		if action == "" {
			action = "keep"
		}
		if action != "keep" && action != "park" && action != "retire" && action != "resume" {
			res.Skipped = fmt.Sprintf("invalid action %q", u.Action)
			results[entry.idx] = res
			continue
		}

		var state string
		var oldPriority int
		var raw []byte
		err := tx.QueryRow(`SELECT state, priority, payload FROM exploration_nodes
WHERE id=$1 AND exploration_id=$2 AND kind='intent' FOR UPDATE`, u.IntentID, s.expID).Scan(&state, &oldPriority, &raw)
		if err == sql.ErrNoRows {
			res.Skipped = "intent not found"
			results[entry.idx] = res
			continue
		}
		if err != nil {
			return nil, err
		}
		res.OldState, res.OldPriority = state, oldPriority
		res.NewState, res.NewPriority = state, oldPriority

		if state != "open" && state != "paused" && state != "waiting" {
			res.Skipped = fmt.Sprintf("state %q cannot be reprioritized", state)
			results[entry.idx] = res
			continue
		}
		var flags struct {
			Cleanup            bool   `json:"cleanup"`
			ResumeAfterRestart bool   `json:"resume_after_restart"`
			ParkReason         string `json:"park_reason"`
			WaitingReason      string `json:"waiting_reason"`
		}
		_ = json.Unmarshal(raw, &flags)
		if flags.Cleanup {
			res.Skipped = "cleanup intent cannot be modified"
			results[entry.idx] = res
			continue
		}
		if flags.ResumeAfterRestart && (action == "park" || action == "retire") {
			res.Skipped = "restart-resume intent cannot be parked"
			results[entry.idx] = res
			continue
		}

		newState := state
		targetParkReason := ""
		clearWaitingPremise := false
		switch action {
		case "park":
			if state == "waiting" {
				res.Skipped = "waiting is already dormant; use retire or drop_intent"
				results[entry.idx] = res
				continue
			}
			newState = "paused"
			targetParkReason = ParkReasonFocus
		case "retire":
			newState = "paused"
			targetParkReason = ParkReasonRetired
		case "resume":
			if state == "waiting" {
				switch flags.WaitingReason {
				case "premise_superseded", "premise_contested", "premise_vetoed":
					// Planner explicitly reviewed the TMS-invalidated waiting
					// branch and chose to reopen it.
					newState = "open"
					clearWaitingPremise = true
				default:
					res.Skipped = "waiting requires prerequisites; resume would bypass the requires gate"
					results[entry.idx] = res
					continue
				}
			} else if state == "paused" {
				newState = "open"
			}
		}
		newPriority := oldPriority
		if u.Priority != nil {
			newPriority = clampIntentPriority(*u.Priority)
		}
		res.NewState, res.NewPriority = newState, newPriority

		setPark := targetParkReason != "" && (newState != state || flags.ParkReason != targetParkReason)
		clearPark := newState == "open" && flags.ParkReason != ""
		if newState == state && newPriority == oldPriority && !setPark && !clearPark && !clearWaitingPremise {
			results[entry.idx] = res
			continue
		}

		if clearWaitingPremise {
			if _, err := tx.Exec(`UPDATE exploration_nodes
SET state=$3, priority=$4, content_version=content_version+1, updated_at=now(),
    payload = ((COALESCE(payload,'{}'::jsonb) - 'waiting_reason' - 'waiting_since' - 'park_reason')
      || jsonb_build_object('resumed_at', to_jsonb(now()), 'premise_reviewed', true))
WHERE id=$1 AND exploration_id=$2 AND kind='intent'`, u.IntentID, s.expID, newState, newPriority); err != nil {
				return nil, err
			}
		} else if setPark {
			if _, err := tx.Exec(`UPDATE exploration_nodes
SET state=$3, priority=$4, content_version=content_version+1, updated_at=now(),
    payload = COALESCE(payload,'{}'::jsonb) || jsonb_build_object('park_reason', $5::text)
WHERE id=$1 AND exploration_id=$2 AND kind='intent'`, u.IntentID, s.expID, newState, newPriority, targetParkReason); err != nil {
				return nil, err
			}
		} else if clearPark {
			if _, err := tx.Exec(`UPDATE exploration_nodes
SET state=$3, priority=$4, content_version=content_version+1, updated_at=now(),
    payload = (COALESCE(payload,'{}'::jsonb) - 'park_reason') || CASE WHEN $3='open' THEN jsonb_build_object('resumed_at', to_jsonb(now())) ELSE '{}'::jsonb END
WHERE id=$1 AND exploration_id=$2 AND kind='intent'`, u.IntentID, s.expID, newState, newPriority); err != nil {
				return nil, err
			}
		} else {
			if _, err := tx.Exec(`UPDATE exploration_nodes
SET state=$3, priority=$4, content_version=content_version+1, updated_at=now(),
    payload = CASE WHEN $3='open' AND state='paused'
      THEN COALESCE(payload,'{}'::jsonb) || jsonb_build_object('resumed_at', to_jsonb(now()))
      ELSE payload END
WHERE id=$1 AND exploration_id=$2 AND kind='intent'`, u.IntentID, s.expID, newState, newPriority); err != nil {
				return nil, err
			}
		}
		res.Changed = true
		results[entry.idx] = res
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return results, nil
}

// CountDeferredParkedIntents returns the count of intents parked via deferred_for_focus.
func (s *ExplorationStore) CountDeferredParkedIntents() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM exploration_nodes
WHERE exploration_id=$1 AND kind='intent' AND state='paused'
  AND COALESCE(payload->>'park_reason','')=$2`, s.expID, ParkReasonFocus).Scan(&n)
	return n, err
}

// FocusWorkCounts reports how much open/running work still belongs to the
// active focus targets. A deepen focus that keeps parked breadth branches out
// of the queue must justify itself with live focus-route work; the engine uses
// this count (together with focus age) to tell a real deep-dive from a focus
// that has quietly run dry.
type FocusWorkCounts struct {
	Open    int
	Running int
	// Waiting is a real branch whose prerequisites are not met yet. It is not
	// runnable work, but it must keep a deepen focus from being declared "dry"
	// while the route is still waiting for its next observation.
	Waiting int
}

// FocusWorkCounts counts open/running intents whose route or target assets
// match the focus. Intent routes use the same fallback chain as dispatch, so
// the count matches what the scheduler would consider focused work.
func (s *ExplorationStore) FocusWorkCounts(focus ExplorationFocus) (FocusWorkCounts, error) {
	focus = NormalizeExplorationFocus(focus)
	if !focus.HasTargets() {
		return FocusWorkCounts{}, nil
	}
	routeKeys := make([]string, 0, len(focus.FocusRoutes))
	for _, r := range focus.FocusRoutes {
		routeKeys = append(routeKeys, strings.ToLower(r))
	}
	assetIDs := focus.FocusAssetIDs
	if assetIDs == nil {
		assetIDs = []int64{}
	}
	var out FocusWorkCounts
	err := s.db.QueryRow(`WITH candidates AS (
  SELECT id, state, payload FROM exploration_nodes
  WHERE exploration_id=$1 AND kind='intent' AND state IN ('open','running','waiting')
), parents AS (
  SELECT e.dst_id, MIN(e.src_id) AS parent_id
  FROM exploration_edges e JOIN candidates c ON c.id=e.dst_id
  WHERE e.exploration_id=$1 AND e.rel='derived_from'
  GROUP BY e.dst_id
), routes AS (
  SELECT n.id, n.state, `+intentRouteSQL+` AS route, a.value AS asset
  FROM candidates n
  LEFT JOIN parents p ON p.dst_id=n.id
  LEFT JOIN LATERAL jsonb_array_elements_text(
    CASE WHEN jsonb_typeof(n.payload->'asset_ids')='array'
      THEN n.payload->'asset_ids' ELSE '[]'::jsonb END
  ) a ON true
), matched AS (
  SELECT DISTINCT id, state FROM routes
  WHERE lower(route) = ANY($2::text[])
     OR (asset ~ '^[0-9]{1,18}$' AND asset::bigint = ANY($3::bigint[]))
)
SELECT COUNT(*) FILTER (WHERE state='open'),
       COUNT(*) FILTER (WHERE state='running'),
       COUNT(*) FILTER (WHERE state='waiting')
FROM matched`, s.expID, routeKeys, assetIDs).Scan(&out.Open, &out.Running, &out.Waiting)
	if err != nil {
		return FocusWorkCounts{}, err
	}
	return out, nil
}

// AutoUnparkDeferred restores up to limit highest-priority deferred_for_focus intents back to open.
// Open-goal-linked branches recover ahead of unlinked background exploration; retired intents are ignored.
func (s *ExplorationStore) AutoUnparkDeferred(limit int) ([]int64, error) {
	if limit <= 0 {
		limit = 4
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := GraphOperationTx(tx, s.expID, "auto_unpark_deferred", "焦点路线暂无可执行工作，恢复暂缓支线"); err != nil {
		return nil, err
	}
	rows, err := tx.Query(`WITH pick AS (
  SELECT n.id FROM exploration_nodes n
  WHERE n.exploration_id=$1 AND n.kind='intent' AND n.state='paused'
    AND COALESCE(n.payload->>'park_reason','')=$2
  ORDER BY (EXISTS (
    SELECT 1 FROM exploration_edges e
    JOIN exploration_nodes g ON g.id=e.src_id AND g.exploration_id=e.exploration_id
    WHERE e.exploration_id=$1 AND e.dst_id=n.id AND e.rel='spawns'
      AND g.kind='goal' AND g.state='open'
  )) DESC, n.priority DESC, n.id ASC
  LIMIT $3
  FOR UPDATE OF n SKIP LOCKED
)
UPDATE exploration_nodes n
SET state='open', content_version=content_version+1, updated_at=now(),
    payload = (COALESCE(n.payload,'{}'::jsonb) - 'park_reason') || jsonb_build_object('resumed_at', to_jsonb(now()))
FROM pick
WHERE n.id = pick.id
RETURNING n.id`, s.expID, ParkReasonFocus, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return ids, nil
}

// RouteScoreStat aggregates volume and actual yield ROI per exploration route.
type RouteScoreStat struct {
	Route          string `json:"route"`
	Intents        int    `json:"intents"`
	Open           int    `json:"open"`
	Running        int    `json:"running"`
	PausedDeferred int    `json:"paused_deferred"`
	Done           int    `json:"done"`
	NoOutput       int    `json:"no_output"`
	Negative       int    `json:"negative"`
	Findings       int    `json:"findings"`
	Footholds      int    `json:"footholds"`
	Credentials    int    `json:"credentials"`
	Capabilities   int    `json:"capabilities"`
	ROIHint        string `json:"roi_hint,omitempty"`
}

// confirmedFindingSeverityExpr extracts a finding's normalized lower-case severity
// from the findings table row with fallback to the exploration node payload.
func confirmedFindingSeverityExpr(findingAlias, nodeAlias string) string {
	return fmt.Sprintf("LOWER(BTRIM(COALESCE(NULLIF(BTRIM(%s.severity),''), NULLIF(BTRIM(%s.payload->>'severity'),''), '')))", findingAlias, nodeAlias)
}

func confirmedFindingAncestryBonus(severity string) float64 {
	switch NormalizeFindingSeverityTier(severity) {
	case "low":
		return 0
	case "medium":
		return 20
	default:
		// Strong breakthrough boost (+80): wins same-tier ordering and triggers
		// FairWait protection without unconditionally leaping 2 tiers over explicit
		// higher-priority Planner overrides.
		return 80
	}
}

// RouteScorecard computes per-route effectiveness (yields vs empty runs) over the full task graph.
func (s *ExplorationStore) RouteScorecard(limit int) ([]RouteScoreStat, error) {
	if limit <= 0 {
		limit = 15
	}
	if limit > 50 {
		limit = 50
	}
	sevExpr := confirmedFindingSeverityExpr("f", "dst")
	rows, err := s.db.Query(`WITH parents AS (
  SELECT dst_id, MIN(src_id) AS parent_id FROM exploration_edges
  WHERE exploration_id=$1 AND rel='derived_from' GROUP BY dst_id
),
routed AS (
  SELECT n.id, n.state, COALESCE(n.payload->>'park_reason','') AS park_reason,
         `+intentRouteSQL+` AS route
  FROM exploration_nodes n LEFT JOIN parents p ON p.dst_id=n.id
  WHERE n.exploration_id=$1 AND n.kind='intent' AND n.state<>'deleted'
),
yields AS (
  SELECT e.src_id AS intent_id,
    COUNT(*) FILTER (WHERE dst.kind='finding' AND COALESCE(f.status,'') IN (`+FindingConfirmedForDisplaySQL+`)) AS findings,
    COUNT(*) FILTER (WHERE dst.kind='finding' AND COALESCE(f.status,'') IN (`+FindingConfirmedForDisplaySQL+`)
      AND `+sevExpr+` NOT IN ('medium','low','info','informational')) AS high_findings,
    COUNT(*) FILTER (WHERE dst.kind='finding' AND COALESCE(f.status,'') IN (`+FindingConfirmedForDisplaySQL+`)
      AND `+sevExpr+` = 'medium') AS medium_findings,
    COUNT(*) FILTER (WHERE dst.kind='foothold' AND dst.state='active') AS footholds,
    COUNT(*) FILTER (WHERE dst.kind='credential' AND dst.state='active') AS credentials,
    COUNT(*) FILTER (WHERE dst.kind IN ('foothold','credential') AND dst.state='active') AS capabilities
  FROM exploration_edges e
  JOIN exploration_nodes dst ON dst.id=e.dst_id AND dst.exploration_id=e.exploration_id
  LEFT JOIN LATERAL (
    SELECT status, severity FROM findings WHERE node_id=dst.id ORDER BY id DESC LIMIT 1
  ) f ON dst.kind='finding'
  WHERE e.exploration_id=$1 AND e.rel='yields'
  GROUP BY e.src_id
)
SELECT r.route,
  COUNT(*) AS intents,
  COUNT(*) FILTER (WHERE r.state='open') AS open,
  COUNT(*) FILTER (WHERE r.state='running') AS running,
  COUNT(*) FILTER (WHERE r.state='paused' AND r.park_reason=$3) AS paused_deferred,
  COUNT(*) FILTER (WHERE r.state NOT IN ('open','running','paused','waiting','deleted')) AS done,
  COUNT(*) FILTER (WHERE r.state='no_output') AS no_output,
  COUNT(*) FILTER (WHERE r.state='negative') AS negative,
  COALESCE(SUM(y.findings),0)::int AS findings,
  COALESCE(SUM(y.high_findings),0)::int AS high_findings,
  COALESCE(SUM(y.footholds),0)::int AS footholds,
  COALESCE(SUM(y.credentials),0)::int AS credentials,
  COALESCE(SUM(y.capabilities),0)::int AS capabilities
FROM routed r
LEFT JOIN yields y ON y.intent_id=r.id
GROUP BY r.route
ORDER BY (COALESCE(SUM(y.high_findings),0)*3 + COALESCE(SUM(y.footholds),0)*3 + COALESCE(SUM(y.credentials),0)*2 + COALESCE(SUM(y.capabilities),0)) DESC,
         (COUNT(*) FILTER (WHERE r.state IN ('open','running'))) DESC,
         intents DESC, r.route
LIMIT $2`, s.expID, limit, ParkReasonFocus)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]RouteScoreStat, 0, limit)
	for rows.Next() {
		var r RouteScoreStat
		var highFindings int
		if err := rows.Scan(&r.Route, &r.Intents, &r.Open, &r.Running, &r.PausedDeferred,
			&r.Done, &r.NoOutput, &r.Negative, &r.Findings, &highFindings, &r.Footholds, &r.Credentials, &r.Capabilities); err != nil {
			return nil, err
		}
		switch {
		case highFindings+r.Footholds+r.Credentials > 0:
			r.ROIHint = "high_yield"
		case r.Capabilities > 0:
			r.ROIHint = "promising"
		case r.Done >= 3 && r.NoOutput+r.Negative == r.Done:
			r.ROIHint = "stalled"
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// RouteLiveCount holds live open and running intent counts for one normalized route key.
type RouteLiveCount struct {
	Open    int
	Running int
}

// LiveRouteIntentCounts returns live (open/running) intent counts keyed by lower-case route name.
func (s *ExplorationStore) LiveRouteIntentCounts() (map[string]RouteLiveCount, error) {
	out := map[string]RouteLiveCount{}
	if s == nil || s.db == nil {
		return out, nil
	}
	rows, err := s.db.Query(`WITH candidates AS (
  SELECT id, state, payload FROM exploration_nodes
  WHERE exploration_id=$1 AND kind='intent' AND state IN ('open','running','waiting')
), parents AS (
  SELECT e.dst_id, MIN(e.src_id) AS parent_id
  FROM exploration_edges e JOIN candidates c ON c.id=e.dst_id
  WHERE e.exploration_id=$1 AND e.rel='derived_from'
  GROUP BY e.dst_id
)
SELECT LOWER(`+intentRouteSQL+`) AS route,
       COUNT(*) FILTER (WHERE n.state='open')::int AS open_cnt,
       COUNT(*) FILTER (WHERE n.state='running')::int AS running_cnt
FROM candidates n LEFT JOIN parents p ON p.dst_id=n.id
GROUP BY LOWER(`+intentRouteSQL+`)`, s.expID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var route string
		var cnt RouteLiveCount
		if err := rows.Scan(&route, &cnt.Open, &cnt.Running); err != nil {
			return nil, err
		}
		out[route] = cnt
	}
	return out, rows.Err()
}

// routeMomentumCooled is the SSOT momentum value stamped on a route after 5
// consecutive empty runs. Shared with scheduling.go's breadth-slot gate so
// cooled routes are never promoted ahead of fresh routes.
const routeMomentumCooled = -10

// IntentDispatchSignals holds bounded runtime scoring signals for candidate ranking.
type IntentDispatchSignals struct {
	AncestryBonus  map[int64]float64
	RouteMomentum  map[string]float64
	RunningByRoute map[string]int
	// GoalOpen marks intents with a host-verified link (goal --spawns--> intent
	// and goal_link_verified != false) to a goal that is still open. Unverified
	// goal labels are excluded from all goal-derived signals.
	GoalOpen map[int64]bool
	// GoalDemand marks eligible candidates linked to an open starving goal: a
	// capability goal only hands this bonus to candidates whose contract
	// declares a capability-class output. This is the operational "goal gap".
	GoalDemand map[int64]bool
	// DriftedUnlinked marks candidate intents with neither a goal --spawns-->
	// edge nor an explicit goal_unlinked_reason. Their lineage/momentum pull is
	// halved while a goal gap exists so side discoveries cannot outbid starving
	// goals; declared exploration is exempt (it already has a live quota).
	DriftedUnlinked map[int64]bool
	// GoalLinkUnverified marks intents whose goal_id could not be traced to the
	// goal's branch at creation time (payload.goal_link_verified=false). They keep
	// GoalOpen (the goal is still open) but lose the GoalTier bonus.
	GoalLinkUnverified map[int64]bool
	// GoalStale marks intents linked to an open goal that has no proves edge and
	// is older than goalStaleAfter.
	GoalStale map[int64]bool
	// HighImpactPeripheral marks intents linked to an open high-impact goal
	// (RCE/privilege/control/foothold) with an open capability gap whose own
	// payload targets a non-escalating peripheral/lateral probe (e.g., generic
	// horizontal IDOR without admin/credential/takeover path). They receive a
	// soft same-tier score penalty (-50) and do not receive +100 GoalGap.
	HighImpactPeripheral map[int64]bool
	// GoalGapCount is the number of open goals with no open/running linked intent.
	// It is a planner-visible liveness count; it includes zero-branch and
	// waiting-only goals that the scheduler cannot fill by itself.
	GoalGapCount int
	// ActionableGoalGap is true only when at least one candidate intent can
	// actually be dispatched to a starving goal. Scheduler gates use this instead
	// of GoalGapCount so a zero-branch/waiting-only goal cannot switch off breadth
	// and fairness for the whole task.
	ActionableGoalGap bool
}

// goalNoYieldAfter is how long a goal's open branches may produce nothing
// before the goal itself is treated as starving even though it has queued work.
// Running branches are exempt — they get their settlement before being judged.
const goalNoYieldAfter = 15 * time.Minute // shared with starvingOpenGoalStates in goal_progress.go

// IntentDispatchSignals computes lineage momentum and active concurrency signals for ids.
func (s *ExplorationStore) IntentDispatchSignals(ids []int64, routes map[int64]string) (IntentDispatchSignals, error) {
	sig := IntentDispatchSignals{
		AncestryBonus:        map[int64]float64{},
		RouteMomentum:        map[string]float64{},
		RunningByRoute:       map[string]int{},
		GoalOpen:             map[int64]bool{},
		GoalDemand:           map[int64]bool{},
		GoalStale:            map[int64]bool{},
		DriftedUnlinked:      map[int64]bool{},
		GoalLinkUnverified:   map[int64]bool{},
		HighImpactPeripheral: map[int64]bool{},
	}
	if len(ids) == 0 {
		return sig, nil
	}
	// 0) Goal linkage: goal --spawns--> intent, only open goals count. Collect
	// the goal per candidate so we can attach the gap/stale demand below.
	goalOf := map[int64]int64{}
	goalCreated := map[int64]time.Time{}
	intentPayload := map[int64][]byte{}
	if grows, gerr := s.db.Query(`SELECT e.dst_id, g.id, g.state, g.created_at,
  COALESCE(i.payload->>'goal_link_verified', ''), i.payload
FROM exploration_edges e
JOIN exploration_nodes g ON g.id=e.src_id AND g.exploration_id=e.exploration_id AND g.kind='goal'
JOIN exploration_nodes i ON i.id=e.dst_id AND i.exploration_id=e.exploration_id
WHERE e.exploration_id=$1 AND e.rel='spawns' AND e.dst_id=ANY($2::bigint[])
  AND g.state='open' AND NOT `+goalBlockedSQL+``, s.expID, ids); gerr == nil {
		for grows.Next() {
			var dst, gid int64
			var state, linkVerified string
			var createdAt time.Time
			var rawPayload []byte
			if grows.Scan(&dst, &gid, &state, &createdAt, &linkVerified, &rawPayload) == nil && state == "open" {
				// goal_link_verified=false means the host could not trace this
				// intent to the goal's branch. It loses every goal-derived
				// signal (soft +40, tier shift, stale/demand bonus) — a bare
				// goal_id label must not buy goal priority.
				if linkVerified == "false" {
					sig.GoalLinkUnverified[dst] = true
					continue
				}
				sig.GoalOpen[dst] = true
				goalOf[dst] = gid
				goalCreated[gid] = createdAt
				intentPayload[dst] = append([]byte(nil), rawPayload...)
			}
		}
		_ = grows.Close()
	}
	starveStates, serr := s.starvingOpenGoalStates()
	if serr != nil {
		return sig, serr
	}
	starveByID := make(map[int64]goalStarveState, len(starveStates))
	for _, st := range starveStates {
		starveByID[st.ID] = st
		if st.Starving {
			sig.GoalGapCount++
		}
	}
	highImpactGap := map[int64]bool{}
	if len(goalOf) > 0 {
		gids := make([]int64, 0, len(goalCreated))
		highImpactGIDs := make([]int64, 0, len(goalCreated))
		for gid := range goalCreated {
			gids = append(gids, gid)
			if st, ok := starveByID[gid]; ok && GoalRequiresHighImpact(st.Text) {
				highImpactGIDs = append(highImpactGIDs, gid)
			}
		}
		if len(highImpactGIDs) > 0 {
			if caps, cerr := s.GoalCapabilityProgress(highImpactGIDs); cerr == nil {
				for gid, cp := range caps {
					if cp.Gap {
						highImpactGap[gid] = true
					}
				}
			}
		}
		evidence := map[int64]int{}
		if evRows, qerr := s.db.Query(`SELECT dst_id, COUNT(*) FROM exploration_edges
WHERE exploration_id=$1 AND rel='proves' AND dst_id=ANY($2::bigint[])
GROUP BY dst_id`, s.expID, gids); qerr == nil {
			for evRows.Next() {
				var gid int64
				var n int
				if evRows.Scan(&gid, &n) == nil {
					evidence[gid] = n
				}
			}
			_ = evRows.Close()
		}
		for intentID, gid := range goalOf {
			isPeripheral := highImpactGap[gid] && IntentIsPeripheralForHighImpactGoal(intentPayload[intentID])
			if isPeripheral {
				sig.HighImpactPeripheral[intentID] = true
			}
			if evidence[gid] == 0 && !goalCreated[gid].IsZero() && time.Since(goalCreated[gid]) >= goalStaleAfter {
				sig.GoalStale[intentID] = true
			}
			st, ok := starveByID[gid]
			if !ok || !st.Starving {
				continue
			}
			// Non-escalating peripheral probes on a high-impact goal with an open
			// capability gap do not receive the +100 GoalGap turbo boost; keep
			// that boost for privilege/execution/escalation branches.
			if isPeripheral {
				continue
			}
			sig.GoalDemand[intentID] = true
		}
	}
	// Candidates with neither a goal edge nor a declared reason are silent drift.
	// Declared reasons (exploration/seed/human_direct/cleanup) keep their upside:
	// they are a deliberate, quota-limited channel, not drift.
	if drows, derr := s.db.Query(`SELECT n.id FROM exploration_nodes n
WHERE n.exploration_id=$1 AND n.id=ANY($2::bigint[])
  AND COALESCE(btrim(n.payload->>'goal_unlinked_reason'),'')=''
  AND NOT EXISTS (
    SELECT 1 FROM exploration_edges e
    JOIN exploration_nodes g ON g.id=e.src_id AND g.exploration_id=e.exploration_id AND g.kind='goal'
    WHERE e.exploration_id=$1 AND e.dst_id=n.id AND e.rel='spawns'
  )`, s.expID, ids); derr == nil {
		for drows.Next() {
			var id int64
			if drows.Scan(&id) == nil {
				sig.DriftedUnlinked[id] = true
			}
		}
		_ = drows.Close()
	}
	sig.ActionableGoalGap = len(sig.GoalDemand) > 0
	// 1) Derived parent signals for each candidate intent.
	srcSevExpr := confirmedFindingSeverityExpr("f", "src")
	rows, err := s.db.Query(`SELECT e.dst_id, src.kind, src.state, src.payload,
  COALESCE(f.status,''), `+srcSevExpr+`, COALESCE(f.vulnclass,''), COALESCE(f.name,'')
FROM exploration_edges e
JOIN exploration_nodes src ON src.id=e.src_id AND src.exploration_id=e.exploration_id
LEFT JOIN LATERAL (
  SELECT status, severity, vulnclass, name FROM findings WHERE node_id=src.id ORDER BY id DESC LIMIT 1
) f ON src.kind='finding'
WHERE e.exploration_id=$1 AND e.rel='derived_from' AND e.dst_id=ANY($2::bigint[])`, s.expID, ids)
	if err != nil {
		return sig, err
	}
	for rows.Next() {
		var dstID int64
		var kind, state, findingStatus, findingSeverity, findingVulnClass, findingName string
		var raw []byte
		if err := rows.Scan(&dstID, &kind, &state, &raw, &findingStatus, &findingSeverity, &findingVulnClass, &findingName); err != nil {
			rows.Close()
			return sig, err
		}
		bonus := 0.0
		switch kind {
		case KindFinding:
			switch {
			case FindingConfirmedForDisplay(findingStatus) || (findingStatus == "" && state == "confirmed"):
				bonus = confirmedFindingAncestryBonus(findingSeverity)
				if bonus > 10 && highImpactGap[goalOf[dstID]] {
					var fp struct {
						VulnClass string `json:"vulnclass"`
						Name      string `json:"name"`
						Summary   string `json:"summary"`
					}
					_ = json.Unmarshal(raw, &fp)
					vc := firstNonEmptyStr(findingVulnClass, fp.VulnClass)
					nm := firstNonEmptyStr(findingName, fp.Name)
					if !FindingAdvancesHighImpactGoal(vc, nm, fp.Summary) {
						// Under an unresolved high-impact privilege goal, a non-escalating
						// horizontal IDOR finding must not grant +80 breakthrough momentum
						// to spin off endless sibling IDOR chains.
						bonus = 10
					}
				}
			case findingStatus == FindingOpenProofGap:
				// An unresolved candidate is not progress toward a capability goal.
				bonus = 10
			case findingStatus == FindingPending || findingStatus == FindingInProgress:
				bonus = 5
			}
		case KindFoothold, KindCredential:
			if state == StateLootActive {
				bonus = 140
			}
		case KindHint:
			if state == StateHintActive {
				var hp struct {
					Source string `json:"source"`
				}
				_ = json.Unmarshal(raw, &hp)
				if hp.Source == "" || hp.Source == HintSourceHuman {
					bonus = 120
				} else {
					// System advisories (traffic_diff / stagnation / midrun) are
					// passive clues, never operator-grade +120 overrides.
					bonus = 15
				}
			}
		case KindFact:
			if state == "confirmed" {
				var p struct {
					Origin   string   `json:"origin"`
					Polarity string   `json:"polarity"`
					Enables  []string `json:"enables"`
				}
				_ = json.Unmarshal(raw, &p)
				if p.Polarity != "negative" {
					// Fact `enables` are worker-authored clues, not verified
					// capability progress: even access/credential/foothold tags
					// get the clue-level bonus (20), not a breakthrough (80).
					hasClue := false
					for _, en := range p.Enables {
						v := strings.ToLower(strings.TrimSpace(en))
						if CapabilityProgressEnable(v) || v == "surface" || v == "info" {
							hasClue = true
						}
					}
					switch {
					case hasClue:
						bonus = 20
					case strings.EqualFold(p.Origin, "proposal"):
						bonus = 40
					}
				}
			}
		}
		if bonus > sig.AncestryBonus[dstID] {
			sig.AncestryBonus[dstID] = bonus
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return sig, err
	}
	rows.Close()

	// 2) Running intent count & yield momentum per route.
	dstSevExpr := confirmedFindingSeverityExpr("f", "dst")
	rrows, err := s.db.Query(`WITH parents AS (
  SELECT dst_id, MIN(src_id) AS parent_id FROM exploration_edges
  WHERE exploration_id=$1 AND rel='derived_from' GROUP BY dst_id
),
routed AS (
  SELECT n.id, n.state, `+intentRouteSQL+` AS route
  FROM exploration_nodes n LEFT JOIN parents p ON p.dst_id=n.id
  WHERE n.exploration_id=$1 AND n.kind='intent' AND n.state<>'deleted'
),
yields AS (
  SELECT e.src_id AS intent_id,
    COUNT(*) FILTER (WHERE
      (dst.kind='finding' AND COALESCE(f.status,'') IN (`+FindingConfirmedForDisplaySQL+`)
        AND `+dstSevExpr+` NOT IN ('medium','low','info','informational'))
      OR (dst.kind IN ('foothold','credential') AND dst.state='active')) AS breakthroughs,
    COUNT(*) FILTER (WHERE
      (dst.kind='finding' AND COALESCE(f.status,'') IN (`+FindingConfirmedForDisplaySQL+`))
      OR (dst.kind IN ('foothold','credential') AND dst.state='active')
      OR (dst.kind='fact' AND dst.state='confirmed' AND COALESCE(dst.payload->>'polarity','') <> 'negative')) AS positive_yields
  FROM exploration_edges e
  JOIN exploration_nodes dst ON dst.id=e.dst_id AND dst.exploration_id=e.exploration_id
  LEFT JOIN LATERAL (
    SELECT status, severity FROM findings WHERE node_id=dst.id ORDER BY id DESC LIMIT 1
  ) f ON dst.kind='finding'
  WHERE e.exploration_id=$1 AND e.rel='yields'
  GROUP BY e.src_id
),
recent_settled AS (
  SELECT r.route, r.state, COALESCE(y.positive_yields, 0) AS positive_yields,
    ROW_NUMBER() OVER (PARTITION BY r.route ORDER BY r.id DESC) AS rn
  FROM routed r
  LEFT JOIN yields y ON y.intent_id=r.id
  WHERE r.state NOT IN ('open','running','paused','waiting','deleted')
),
streaks AS (
  SELECT route,
    COUNT(*) FILTER (WHERE rn <= 5) AS recent_total,
    COUNT(*) FILTER (WHERE rn <= 5 AND (state IN ('no_output','negative') OR (state='exhausted' AND positive_yields=0))) AS recent_empty
  FROM recent_settled
  GROUP BY route
)
SELECT r.route,
  COUNT(*) FILTER (WHERE r.state='running')::int AS running_cnt,
  COALESCE(SUM(y.breakthroughs),0)::int AS breakthroughs,
  COALESCE(MAX(s.recent_total),0)::int AS recent_total,
  COALESCE(MAX(s.recent_empty),0)::int AS recent_empty
FROM routed r
LEFT JOIN yields y ON y.intent_id=r.id
LEFT JOIN streaks s ON s.route=r.route
GROUP BY r.route`, s.expID)
	if err != nil {
		return sig, err
	}
	defer rrows.Close()
	for rrows.Next() {
		var route string
		var running, breakthroughs, recentTotal, recentEmpty int
		if err := rrows.Scan(&route, &running, &breakthroughs, &recentTotal, &recentEmpty); err != nil {
			return sig, err
		}
		if running > 0 {
			sig.RunningByRoute[route] = running
		}
		switch {
		case recentTotal >= 5 && recentEmpty == recentTotal:
			// Gentle same-tier nudge after 5 consecutive empty runs; never
			// blacklists deep/hard attack paths.
			sig.RouteMomentum[route] = routeMomentumCooled
		case breakthroughs >= 2:
			sig.RouteMomentum[route] = 60
		case breakthroughs == 1:
			sig.RouteMomentum[route] = 40
		}
	}
	return sig, rrows.Err()
}
