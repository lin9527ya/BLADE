package db

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// Frontier returns open intents ordered by priority desc then id (FIFO tiebreak).
func (s *ExplorationStore) Frontier(limit int) ([]*Node, error) {
	return s.frontierFiltered(limit, false)
}

// frontierFiltered 是 Frontier 的内部实现；excludeValidation=true 时排除自动
// 打法验证意图，供验证并发配额已满的派发器继续在探索意图里选活，避免大量
// 验证意图占满候选窗口把普通探索饿死。
func (s *ExplorationStore) frontierFiltered(limit int, excludeValidation bool) ([]*Node, error) {
	if limit <= 0 {
		limit = 50
	}
	// ARTEX parity: all open intents are dispatchable. depends_on is advisory by
	// default; only an intent explicitly marked strict waits for a live prerequisite
	// (open/running/paused). Dead prerequisites fail open so a failed upstream step
	// can never permanently starve the downstream chain.
	excludeSQL := ""
	if excludeValidation {
		excludeSQL = " AND COALESCE(n.payload->>'intent_kind','') <> '" + IntentKindPlaybookValidation + "'"
	}
	rows, err := s.db.Query(`SELECT `+nodeCols+` FROM exploration_nodes n
WHERE n.exploration_id=$1 AND n.kind='intent' AND n.state='open'
  AND `+intentClaimableSQL+excludeSQL+`
ORDER BY (COALESCE(n.payload->>'resume_after_restart','false')='true') DESC, n.priority DESC, n.id ASC LIMIT $2`, s.expID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanNodes(rows)
}

// FrontierForSlot and ScheduleReport share the same candidate window, scores
// and comparator. The explanation is not a second approximation of dispatch.
func (s *ExplorationStore) FrontierForSlot(slot string, pool []string, limit int) ([]*Node, error) {
	return s.FrontierForConcurrency(limit, 0)
}

// FrontierForConcurrency ranks open claimable intents and, when workers >= 3 and
// a dominant route already occupies maxPerRoute slots while other qualifying routes
// are ready, reserves breadth capacity by promoting the best divergent candidate first.
func (s *ExplorationStore) FrontierForConcurrency(limit, workers int) ([]*Node, error) {
	return s.frontierForConcurrency(limit, workers, false)
}

// FrontierForConcurrencyExcludingValidation 与 FrontierForConcurrency 同排序，
// 但候选窗口排除 playbook_validation：自动验证并发配额已满时，worker 派发器
// 用它继续挑选普通探索意图，保证自主探索不被验证队列饿死。
func (s *ExplorationStore) FrontierForConcurrencyExcludingValidation(limit, workers int) ([]*Node, error) {
	return s.frontierForConcurrency(limit, workers, true)
}

func (s *ExplorationStore) frontierForConcurrency(limit, workers int, excludeValidation bool) ([]*Node, error) {
	if limit <= 0 {
		limit = DispatchBatchSize
	}
	ranked, routes, signals, err := s.rankedFrontierWithSignalsFiltered(limit, time.Now(), excludeValidation)
	if err != nil {
		return nil, err
	}
	ranked = applyBreadthSlotReservation(ranked, routes, signals, workers)
	if len(ranked) > limit {
		ranked = ranked[:limit]
	}
	return ranked, nil
}

// frontierDivergentTail fetches up to limit claimable intents not already present
// in existing, prioritizing at least one earliest high-priority item per uncovered
// route so high-volume queues on one chain cannot hide unrelated exploration routes.
func (s *ExplorationStore) frontierDivergentTail(existing []*Node, limit int, excludeValidation bool) ([]*Node, error) {
	if limit <= 0 {
		return nil, nil
	}
	exclude := make([]int64, 0, len(existing))
	for _, n := range existing {
		if n != nil {
			exclude = append(exclude, n.ID)
		}
	}
	excludeSQL := ""
	if excludeValidation {
		excludeSQL = " AND COALESCE(n.payload->>'intent_kind','') <> '" + IntentKindPlaybookValidation + "'"
	}
	rows, err := s.db.Query(`WITH parents AS (
  SELECT dst_id, MIN(src_id) AS parent_id FROM exploration_edges
  WHERE exploration_id=$1 AND rel='derived_from'
  GROUP BY dst_id
),
tail AS (
  SELECT n.id, n.kind, n.payload, n.priority, n.state,
         COALESCE(n.origin,'') AS origin,
         COALESCE(n.owner,'') AS owner,
         COALESCE(n.blocked_reason,'') AS blocked_reason,
         COALESCE(n.delete_reason,'') AS delete_reason,
         COALESCE(n.semantic_outcome,'') AS semantic_outcome,
         COALESCE(n.semantic_note,'') AS semantic_note,
         n.created_at, n.logical_session_id, n.execution_generation, n.content_version,
         ROW_NUMBER() OVER (PARTITION BY LOWER(`+intentRouteSQL+`) ORDER BY n.priority DESC, n.id ASC) AS route_rn
  FROM exploration_nodes n
  LEFT JOIN parents p ON p.dst_id=n.id
  WHERE n.exploration_id=$1 AND n.kind='intent' AND n.state='open'
    AND `+intentClaimableSQL+excludeSQL+`
    AND NOT (n.id = ANY($2::bigint[]))
)
SELECT id, kind, payload, priority, state, origin, owner, blocked_reason, delete_reason, semantic_outcome, semantic_note, created_at, logical_session_id, execution_generation, content_version
FROM tail
ORDER BY (route_rn = 1) DESC, priority DESC, id ASC LIMIT $3`, s.expID, exclude, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanNodes(rows)
}

// ActiveSlotIntents returns the newest non-terminal intent per slot owner in pool
// (running first within a slot). Used by the task's fixed worker-slot list.
func (s *ExplorationStore) ActiveSlotIntents(pool []string) ([]*Node, error) {
	if len(pool) == 0 {
		return nil, nil
	}
	args := []any{s.expID}
	ph := make([]string, len(pool))
	for i, name := range pool {
		ph[i] = fmt.Sprintf("$%d", len(args)+1)
		args = append(args, name)
	}
	rows, err := s.db.Query(`SELECT DISTINCT ON (owner) `+nodeCols+`
FROM exploration_nodes
WHERE exploration_id=$1 AND kind='intent' AND owner IN (`+strings.Join(ph, ",")+`)
  AND state IN ('running','paused','open')
ORDER BY owner, (state='running') DESC, id DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanNodes(rows)
}

// LastActivityBySlot returns the newest activity timestamp per fixed slot.
func (s *ExplorationStore) LastActivityBySlot(slots []int) (map[int]time.Time, error) {
	out := map[int]time.Time{}
	if len(slots) == 0 {
		return out, nil
	}
	args := []any{s.expID}
	ph := make([]string, len(slots))
	for i, n := range slots {
		ph[i] = fmt.Sprintf("$%d", len(args)+1)
		args = append(args, n)
	}
	rows, err := s.db.Query(`SELECT slot_no, max(created_at) FROM activity
WHERE exploration_id=$1 AND slot_no IN (`+strings.Join(ph, ",")+`) GROUP BY slot_no`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var slot int
		var ts time.Time
		if err := rows.Scan(&slot, &ts); err != nil {
			return nil, err
		}
		out[slot] = ts
	}
	return out, rows.Err()
}

// ClaimIntentForSlot claims an open intent only if it is unowned, owned by this
// slot, or owned by a slot outside the current pool; writes this slot as owner.
func (s *ExplorationStore) ClaimIntentForSlot(id int64, slot string, ttl time.Duration, pool []string) (bool, error) {
	n, err := s.ClaimNode(context.Background(), id, slot, "open", ttl, pool, true)
	return n != nil, err
}

// ClaimPausedIntent atomically resumes a paused/interrupted intent into a slot:
// state + owner + lease move together, so the pool can never see it as open.
func (s *ExplorationStore) ClaimPausedIntent(id int64, fromState, slot string, ttl time.Duration) (bool, error) {
	n, err := s.ClaimNode(context.Background(), id, slot, fromState, ttl, nil, false)
	return n != nil, err
}

// HasActiveIntent reports whether this exploration has any intent still in play
// (state open, running, or waiting). waiting counts: an intent waiting on unmet
// prerequisites is not finished — treating it as drained would let the task be
// declared done while a scheduled branch has yet to wake. It is a liveness check,
// not the first-round kick signal: with strict dependencies, "open" can exist
// while nothing is claimable. Use HasDispatchableIntent for "worker has something
// to do"; this method remains the fallback when the dispatch snapshot cannot be read.
func (s *ExplorationStore) HasActiveIntent() (bool, error) {
	var exists bool
	err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM exploration_nodes
WHERE exploration_id=$1 AND kind='intent' AND state IN ('open','running','waiting'))`, s.expID).Scan(&exists)
	return exists, err
}

// IntentLeaseTTL is the intent lease window: a running intent whose last heartbeat is
// older than this is treated as a zombie (its worker hung or died) and reclaimed by the
// task coordinator's watchdog. It must exceed the longest legitimate silent stretch of a
// run — one LLM call with no tool activity — with margin; renewals happen on every
// activity, throttled to TTL/3 (see the engine's runIntent).
const IntentLeaseTTL = 15 * time.Minute

// ClaimIntent atomically moves an open intent to running, stamping the claimer, the
// heartbeat and a fresh lease expiry. Returns true if claimed.
func (s *ExplorationStore) ClaimIntent(id int64, owner string, ttl time.Duration) (bool, error) {
	n, err := s.ClaimNode(context.Background(), id, owner, "open", ttl, nil, false)
	return n != nil, err
}

// TouchIntentLease renews the lease on a running intent still owned by owner (heartbeat
// stamp + expiry extension). Returns false when the lease is no longer ours (the intent
// moved on, or another owner took over) — the caller's work is then no longer
// authoritative and its final state write will lose the CAS anyway.
func (s *ExplorationStore) TouchIntentLease(id int64, owner string, ttl time.Duration) (bool, error) {
	res, err := s.db.Exec(`UPDATE exploration_nodes SET heartbeat_at=now(), lease_expires_at=now()+($4 * interval '1 second')
WHERE id=$1 AND exploration_id=$2 AND kind='intent' AND state='running' AND COALESCE(owner,'')=$3`, id, s.expID, owner, int64(ttl/time.Second))
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// ExpiredLease is one running intent whose lease lapsed — the watchdog's reap list.
type ExpiredLease struct {
	Generation int64
	IntentID   int64
	Owner      string
	LastSeen   *time.Time // heartbeat_at, nil when never stamped
}

// ExpiredIntentLeases lists running intents whose lease lapsed. Intents without a lease
// (paused, or never claimed through ClaimIntent) are not listed: no lease, no watchdog
// jurisdiction.
func (s *ExplorationStore) ExpiredIntentLeases() ([]ExpiredLease, error) {
	rows, err := s.db.Query(`SELECT id, COALESCE(owner,''), heartbeat_at,execution_generation FROM exploration_nodes
WHERE exploration_id=$1 AND kind='intent' AND state='running'
  AND lease_expires_at IS NOT NULL AND lease_expires_at < now()
ORDER BY lease_expires_at`, s.expID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ExpiredLease
	for rows.Next() {
		var l ExpiredLease
		if err := rows.Scan(&l.IntentID, &l.Owner, &l.LastSeen, &l.Generation); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// ReopenExpiredIntent reclaims ONE lapsed lease: running -> open, owner cleared, so the
// pool re-claims it (the worker resumes from its transcript; graph writes already made
// stay). Guarded on the same owner AND a still-lapsed lease, so a worker that renewed or
// settled between the watchdog's scan and its reap wins the race harmlessly (false).
func (s *ExplorationStore) ReopenExpiredIntent(id int64, owner string, generation ...int64) (bool, error) {
	gen := int64(-1)
	if len(generation) > 0 {
		gen = generation[0]
	}
	res, err := s.db.Exec(`UPDATE exploration_nodes
SET state='open', completed_at=NULL, blocked_reason=NULL, lease_expires_at=NULL
WHERE id=$1 AND exploration_id=$2 AND kind='intent' AND state='running'
  AND COALESCE(owner,'')=$3 AND lease_expires_at IS NOT NULL AND lease_expires_at < now() AND ($4::bigint<0 OR execution_generation=$4)`, id, s.expID, owner, gen)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// IntentPriorOutput reports whether an intent already produced output in an
// earlier run (before this one was interrupted / requeued / paused-resumed).
//
// Why: the settler only sees WriteCounts of the CURRENT run. A resumed run that
// has nothing new to register (everything was already written by the prior run)
// used to settle as no_output, which makes the planner think the direction was
// never explored. Assets anchored to the intent count as "any output"; only
// graph yields of validation-grade kinds count as "validation output".
func (s *ExplorationStore) IntentPriorOutput(id int64) (anyOut, validation bool, err error) {
	if id <= 0 {
		return false, false, nil
	}
	err = s.db.QueryRow(`
SELECT
  EXISTS(
    SELECT 1 FROM exploration_edges e
    WHERE e.exploration_id=$1 AND e.src_id=$2 AND e.rel IN ('yields','leaves'))
  OR EXISTS(
    SELECT 1 FROM exploration_anchors a WHERE a.node_id=$2),
  EXISTS(
    SELECT 1 FROM exploration_edges e
    JOIN exploration_nodes d ON d.id=e.dst_id AND d.exploration_id=e.exploration_id
    WHERE e.exploration_id=$1 AND e.src_id=$2 AND e.rel='yields'
      AND d.kind IN ('fact','finding','foothold','credential','detection','artifact'))`,
		s.expID, id).Scan(&anyOut, &validation)
	return anyOut, validation, err
}

// HasIntentStartActivity reports whether the UI boundary row for this intent has
// already been written. Slot sessions can resume an intent, so the engine must not
// append a second boundary bubble on every run.
func (s *ExplorationStore) HasIntentStartActivity(nodeID int64) (bool, error) {
	var exists bool
	err := s.db.QueryRow(`SELECT EXISTS(
SELECT 1 FROM activity WHERE exploration_id=$1 AND node_id=$2 AND kind='intent' LIMIT 1)`,
		s.expID, nodeID).Scan(&exists)
	return exists, err
}

const frontierFairWait = 15 * time.Minute

func frontierOverdue(n *Node, now time.Time) bool {
	since := intentActiveSince(n)
	return !since.IsZero() && now.Sub(since) >= frontierFairWait
}

// FrontierForIDs reuses the normal claimability predicate for the bounded
// continuation set captured before goal drain. It does not bypass strict edges.
func (s *ExplorationStore) FrontierForIDs(ids []int64) ([]*Node, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := s.db.Query(`SELECT `+nodeCols+` FROM exploration_nodes n
 WHERE n.exploration_id=$1 AND n.kind='intent' AND n.state='open' AND n.id=ANY($2::bigint[])
 AND `+intentClaimableSQL+` ORDER BY n.priority DESC,n.id ASC`, s.expID, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanNodes(rows)
}
