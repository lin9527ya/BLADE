package db

import (
	"database/sql"
	"fmt"
	"sort"
	"strings"
)

// HoloCell-style dormant spores: an intent whose payload.requires are not all
// satisfied is parked in state='waiting' instead of 'open'. It is invisible to
// the frontier and to claimable counts, so it consumes neither a worker slot nor
// planner attention; when a newly written fact/credential/foothold satisfies the
// remaining requirements the host flips it back to 'open' and queues a wake
// trigger.
//
// The satisfaction predicate is never re-implemented here: blackboard_intent_ready
// (db/blackboard.sql) already covers type/key/polarity/max_age/valid_until/
// credential-verification and excludes superseded/contradicted nodes. A second Go
// matcher would inevitably drift from it.

// intentReady asks the authoritative SQL predicate whether every requirement in
// payload['requires'] is satisfied inside this exploration (non-transactional
// form used by the AddIntent creation path).
func (s *ExplorationStore) intentReady(rawPayload []byte) (bool, error) {
	var ready bool
	if err := s.db.QueryRow(`SELECT blackboard_intent_ready($1::jsonb,$2)`, string(rawPayload), s.expID).Scan(&ready); err != nil {
		return false, err
	}
	return ready, nil
}

// AwakenWaitingIntents flips every waiting intent of this exploration whose
// requirements are now fully satisfied back to 'open'. It is called by the host
// after a fact/credential/foothold write commits (and periodically as a
// reconciliation sweep). It returns the woken intent ids so the caller can queue
// one mid-priority wake per intent.
//
// Note the UPDATE is conditional on state='waiting': an intent cannot be both
// waiting and running (ClaimNode only claims 'open'), so there is no CAS race
// with a worker's settlement.
func (s *ExplorationStore) AwakenWaitingIntents() ([]int64, error) {
	rows, err := s.db.Query(`UPDATE exploration_nodes n
SET state='open', content_version=content_version+1,
    payload = (n.payload - 'waiting_since' - 'waiting_reason' - 'invalidated_premise_ids') || jsonb_build_object('woken_at', to_jsonb(now()), 'resumed_at', to_jsonb(now()))
WHERE n.exploration_id=$1 AND n.kind='intent' AND n.state='waiting'
  AND COALESCE(n.payload->>'waiting_reason','') NOT IN ('premise_superseded', 'premise_contested', 'premise_vetoed')
  AND jsonb_array_length(blackboard_requirement_issues(n.payload, n.exploration_id))=0
RETURNING n.id`, s.expID)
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
	if len(ids) > 0 {
		// 审计行是尽力而为：唤醒本身幂等，下一次 sweep 会补上；审计失败不该
		// 让已经转 open 的意图回滚（那会让它们永远卡在 waiting 之外）。
		if tx, err := s.db.Begin(); err == nil {
			if _, err := GraphOperationTx(tx, s.expID, "intent_awakened",
				fmt.Sprintf("%d 条等待意图的前置已满足", len(ids))); err != nil {
				_ = tx.Rollback()
			} else {
				_ = tx.Commit()
			}
		}
	}
	return ids, nil
}

// ParkUnreadyOpenIntents is the reconciliation counterpart of AwakenWaitingIntents:
// an open intent whose requirements reverted to unsatisfied (a prerequisite fact
// was superseded or dismissed after the intent was created) must go back to
// sleeping, otherwise the frontier would hand it to a worker with a dead premise.
//
// Bounded by limit so a pathological graph cannot turn one sweep into a full scan
// stall.
func (s *ExplorationStore) ParkUnreadyOpenIntents(limit int) (int, error) {
	if limit <= 0 {
		limit = 200
	}
	res1, err := s.db.Exec(`UPDATE exploration_nodes n
SET state='waiting', content_version=content_version+1,
    payload = n.payload || jsonb_build_object('waiting_since', to_jsonb(now()), 'waiting_reason', to_jsonb('requirement_unsatisfied'::text))
WHERE n.id IN (
  SELECT id FROM exploration_nodes
  WHERE exploration_id=$1 AND kind='intent' AND state='open'
    AND payload ? 'requires'
    AND jsonb_array_length(blackboard_requirement_issues(payload, exploration_id))>0
  ORDER BY id LIMIT $2
)`, s.expID, limit)
	if err != nil {
		return 0, err
	}
	n1, err := res1.RowsAffected()
	if err != nil {
		return 0, err
	}
	rem := limit - int(n1)
	if rem <= 0 {
		return int(n1), nil
	}
	// Also park open intents whose derived_from parent fact was superseded or dismissed
	// (excluding explicit verification intents which exist to re-test contested claims).
	res2, err := s.db.Exec(`UPDATE exploration_nodes n
SET state='waiting', content_version=content_version+1,
    payload = n.payload || jsonb_build_object('waiting_since', to_jsonb(now()), 'waiting_reason', to_jsonb('premise_superseded'::text))
WHERE n.id IN (
  SELECT i.id FROM exploration_nodes i
  WHERE i.exploration_id=$1 AND i.kind='intent' AND i.state='open'
    AND COALESCE(i.payload->>'verification','') <> 'true'
    AND COALESCE(i.payload->>'intent_kind','') <> 'verification'
    AND EXISTS (
      SELECT 1 FROM exploration_edges d
      JOIN exploration_nodes p ON p.id=d.src_id AND p.exploration_id=i.exploration_id AND p.kind='fact'
      WHERE d.exploration_id=i.exploration_id AND d.rel='derived_from' AND d.dst_id=i.id
        AND (
          p.state='dismissed'
          OR EXISTS (
            SELECT 1 FROM exploration_edges s
            WHERE s.exploration_id=i.exploration_id AND s.rel='supersedes' AND s.dst_id=p.id
          )
        )
    )
  ORDER BY i.id LIMIT $2
)`, s.expID, rem)
	if err != nil {
		return int(n1), err
	}
	n2, err := res2.RowsAffected()
	return int(n1 + n2), err
}

// cascadeInvalidatedIntentsTx immediately parks open intents and identifies running
// intents whose premise was superseded, contradicted, or vetoed inside the same
// transaction as the invalidating write. Delegates to propagateTaintTx for
// deterministic ORDER BY id FOR UPDATE locking and multi-hop TMS propagation.
func (s *ExplorationStore) cascadeInvalidatedIntentsTx(tx *sql.Tx, invalidatedIDs []int64, reason string) (parked []int64, impactedRunning []int64, err error) {
	_, parked, impactedRunning, err = s.propagateTaintTx(tx, invalidatedIDs, reason, 8)
	return parked, impactedRunning, err
}

// propagateTaintTx is the single TMS invalidation & taint-propagation routine
// (Batch 5A). Inside the caller's transaction it:
//  1. Walks forward from rootIDs along derived_from/yields edges up to maxDepth
//     (default 8, cycle-safe, skipping explicit verification intents).
//  2. Locks downstream facts/hypotheses in deterministic ORDER BY id FOR UPDATE
//     order and stamps payload.taint_source + payload.taint_reason.
//  3. Locks and parks all affected open intents (both downstream derived_from
//     chains and intents whose payload.requires just became unsatisfied) in
//     deterministic ORDER BY id FOR UPDATE order.
//  4. Returns (taintedEvidenceIDs, parkedIntents, impactedRunning) so the caller
//     can pass taintedEvidenceIDs to RecomputeGoalProofTx and steer running work.
func (s *ExplorationStore) propagateTaintTx(tx *sql.Tx, rootIDs []int64, reason string, maxDepth int) (taintedEvidenceIDs []int64, parked []int64, impactedRunning []int64, err error) {
	if len(rootIDs) == 0 {
		return nil, nil, nil, nil
	}
	if strings.TrimSpace(reason) == "" {
		reason = "premise_superseded"
	}
	if maxDepth <= 0 {
		maxDepth = 8
	}
	rootSet := make(map[int64]bool, len(rootIDs))
	dedupRoots := make([]int64, 0, len(rootIDs))
	for _, id := range rootIDs {
		if id > 0 && !rootSet[id] {
			rootSet[id] = true
			dedupRoots = append(dedupRoots, id)
		}
	}
	if len(dedupRoots) == 0 {
		return nil, nil, nil, nil
	}
	sort.Slice(dedupRoots, func(i, j int) bool { return dedupRoots[i] < dedupRoots[j] })

	// 1. Bounded forward walk along derived_from / yields edges (cycle-safe).
	walkRows, err := tx.Query(`WITH RECURSIVE reach(node_id, depth, path) AS (
  SELECT u.id, 0, ARRAY[u.id]
  FROM unnest($2::bigint[]) AS u(id)
  UNION ALL
  SELECT e.dst_id, r.depth + 1, r.path || e.dst_id
  FROM reach r
  JOIN exploration_edges e
    ON e.exploration_id=$1
   AND e.src_id=r.node_id
   AND e.rel IN ('derived_from','yields')
  JOIN exploration_nodes dst
    ON dst.id=e.dst_id AND dst.exploration_id=$1 AND dst.state <> 'deleted'
  WHERE r.depth < $3
    AND NOT (e.dst_id = ANY(r.path))
    AND NOT (dst.kind='intent' AND (COALESCE(dst.payload->>'verification','')='true' OR COALESCE(dst.payload->>'intent_kind','')='verification'))
)
SELECT DISTINCT n.id, n.kind, n.state
FROM reach r
JOIN exploration_nodes n ON n.id=r.node_id AND n.exploration_id=$1
WHERE r.depth > 0 AND n.state <> 'deleted'
ORDER BY n.id`, s.expID, dedupRoots, maxDepth)
	if err != nil {
		return nil, nil, nil, err
	}
	var taintNodeIDs []int64
	var downstreamOpenIntents []int64
	runningSet := map[int64]bool{}
	for walkRows.Next() {
		var id int64
		var kind, state string
		if err := walkRows.Scan(&id, &kind, &state); err != nil {
			walkRows.Close()
			return nil, nil, nil, err
		}
		if rootSet[id] {
			continue
		}
		switch kind {
		case KindFact, KindHypothesis:
			taintNodeIDs = append(taintNodeIDs, id)
		case KindIntent:
			if state == "open" {
				downstreamOpenIntents = append(downstreamOpenIntents, id)
			} else if state == "running" {
				runningSet[id] = true
			}
		}
	}
	if err := walkRows.Err(); err != nil {
		walkRows.Close()
		return nil, nil, nil, err
	}
	walkRows.Close()

	// 2. Also gather open/running intents whose payload.requires just became unsatisfied.
	reqIntentRows, err := tx.Query(`SELECT n.id, n.state
FROM exploration_nodes n
WHERE n.exploration_id=$1 AND n.kind='intent' AND n.state IN ('open','running')
  AND n.payload ? 'requires'
  AND jsonb_array_length(blackboard_requirement_issues(n.payload, n.exploration_id))>0
ORDER BY n.id`, s.expID)
	if err != nil {
		return nil, nil, nil, err
	}
	reqOpenSet := map[int64]bool{}
	for reqIntentRows.Next() {
		var id int64
		var state string
		if err := reqIntentRows.Scan(&id, &state); err != nil {
			reqIntentRows.Close()
			return nil, nil, nil, err
		}
		if state == "open" {
			reqOpenSet[id] = true
		} else if state == "running" {
			runningSet[id] = true
		}
	}
	if err := reqIntentRows.Err(); err != nil {
		reqIntentRows.Close()
		return nil, nil, nil, err
	}
	reqIntentRows.Close()

	// 3. Deterministic lock order (ORDER BY id FOR UPDATE) across all nodes we
	// will mutate in this transaction (tainted facts/hypotheses + open intents).
	toLockSet := map[int64]bool{}
	for _, id := range taintNodeIDs {
		toLockSet[id] = true
	}
	for _, id := range downstreamOpenIntents {
		toLockSet[id] = true
	}
	for id := range reqOpenSet {
		toLockSet[id] = true
	}
	if len(toLockSet) > 0 {
		lockIDs := make([]int64, 0, len(toLockSet))
		for id := range toLockSet {
			lockIDs = append(lockIDs, id)
		}
		sort.Slice(lockIDs, func(i, j int) bool { return lockIDs[i] < lockIDs[j] })
		lrows, lerr := tx.Query(`SELECT id FROM exploration_nodes
WHERE exploration_id=$1 AND id=ANY($2::bigint[])
ORDER BY id FOR UPDATE`, s.expID, lockIDs)
		if lerr != nil {
			return nil, nil, nil, lerr
		}
		for lrows.Next() {
			var ignored int64
			if err := lrows.Scan(&ignored); err != nil {
				lrows.Close()
				return nil, nil, nil, err
			}
		}
		if err := lrows.Err(); err != nil {
			lrows.Close()
			return nil, nil, nil, err
		}
		lrows.Close()
	}

	// 4. Stamp taint_source + taint_reason onto downstream facts/hypotheses.
	if len(taintNodeIDs) > 0 {
		if _, err := tx.Exec(`UPDATE exploration_nodes
SET content_version=content_version+1,
    payload = payload || jsonb_build_object('taint_source', to_jsonb($2::bigint[]), 'taint_reason', to_jsonb($3::text))
WHERE exploration_id=$1 AND id=ANY($4::bigint[]) AND kind IN ('fact','hypothesis') AND state <> 'deleted'`,
			s.expID, dedupRoots, reason, taintNodeIDs); err != nil {
			return nil, nil, nil, err
		}
	}

	// 5. Park affected open intents (requirement_unsatisfied first, then derived_from reason).
	seenParked := map[int64]bool{}
	if len(reqOpenSet) > 0 {
		reqIDs := make([]int64, 0, len(reqOpenSet))
		for id := range reqOpenSet {
			reqIDs = append(reqIDs, id)
		}
		sort.Slice(reqIDs, func(i, j int) bool { return reqIDs[i] < reqIDs[j] })
		rows, qerr := tx.Query(`UPDATE exploration_nodes n
SET state='waiting', content_version=content_version+1,
    payload = n.payload || jsonb_build_object('waiting_since', to_jsonb(now()), 'waiting_reason', to_jsonb('requirement_unsatisfied'::text), 'invalidated_premise_ids', to_jsonb($2::bigint[]))
WHERE n.exploration_id=$1 AND n.id=ANY($3::bigint[]) AND n.kind='intent' AND n.state='open'
RETURNING n.id`, s.expID, dedupRoots, reqIDs)
		if qerr != nil {
			return nil, nil, nil, qerr
		}
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, nil, nil, err
			}
			if !seenParked[id] {
				seenParked[id] = true
				parked = append(parked, id)
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, nil, nil, err
		}
		rows.Close()
	}
	var derOpenIDs []int64
	for _, id := range downstreamOpenIntents {
		if !seenParked[id] {
			derOpenIDs = append(derOpenIDs, id)
		}
	}
	if len(derOpenIDs) > 0 {
		sort.Slice(derOpenIDs, func(i, j int) bool { return derOpenIDs[i] < derOpenIDs[j] })
		rows, qerr := tx.Query(`UPDATE exploration_nodes n
SET state='waiting', content_version=content_version+1,
    payload = n.payload || jsonb_build_object('waiting_since', to_jsonb(now()), 'waiting_reason', to_jsonb($3::text), 'invalidated_premise_ids', to_jsonb($2::bigint[]))
WHERE n.exploration_id=$1 AND n.id=ANY($4::bigint[]) AND n.kind='intent' AND n.state='open'
RETURNING n.id`, s.expID, dedupRoots, reason, derOpenIDs)
		if qerr != nil {
			return nil, nil, nil, qerr
		}
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, nil, nil, err
			}
			if !seenParked[id] {
				seenParked[id] = true
				parked = append(parked, id)
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, nil, nil, err
		}
		rows.Close()
	}

	// Build sorted taintedEvidenceIDs = union(dedupRoots, taintNodeIDs) and impactedRunning.
	evSet := make(map[int64]bool, len(dedupRoots)+len(taintNodeIDs))
	for _, id := range dedupRoots {
		evSet[id] = true
	}
	for _, id := range taintNodeIDs {
		evSet[id] = true
	}
	taintedEvidenceIDs = make([]int64, 0, len(evSet))
	for id := range evSet {
		taintedEvidenceIDs = append(taintedEvidenceIDs, id)
	}
	sort.Slice(taintedEvidenceIDs, func(i, j int) bool { return taintedEvidenceIDs[i] < taintedEvidenceIDs[j] })

	for id := range runningSet {
		impactedRunning = append(impactedRunning, id)
	}
	sort.Slice(impactedRunning, func(i, j int) bool { return impactedRunning[i] < impactedRunning[j] })
	sort.Slice(parked, func(i, j int) bool { return parked[i] < parked[j] })
	return taintedEvidenceIDs, parked, impactedRunning, nil
}

// awakenWaitingTx is the in-transaction form of AwakenWaitingIntents, used by
// writers that want the flip to be atomic with the fact/loot insert that caused it.
// Locks candidate waiting rows in deterministic ORDER BY id FOR UPDATE order to
// prevent deadlocks against concurrent invalidation cascades.
func (s *ExplorationStore) awakenWaitingTx(tx *sql.Tx) ([]int64, error) {
	lockRows, err := tx.Query(`SELECT n.id FROM exploration_nodes n
WHERE n.exploration_id=$1 AND n.kind='intent' AND n.state='waiting'
  AND COALESCE(n.payload->>'waiting_reason','') NOT IN ('premise_superseded', 'premise_contested', 'premise_vetoed')
  AND jsonb_array_length(blackboard_requirement_issues(n.payload, n.exploration_id))=0
ORDER BY n.id FOR UPDATE`, s.expID)
	if err != nil {
		return nil, err
	}
	var locked []int64
	for lockRows.Next() {
		var id int64
		if err := lockRows.Scan(&id); err != nil {
			lockRows.Close()
			return nil, err
		}
		locked = append(locked, id)
	}
	if err := lockRows.Err(); err != nil {
		lockRows.Close()
		return nil, err
	}
	lockRows.Close()
	if len(locked) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(`UPDATE exploration_nodes n
SET state='open', content_version=content_version+1,
    payload = (n.payload - 'waiting_since' - 'waiting_reason' - 'invalidated_premise_ids') || jsonb_build_object('woken_at', to_jsonb(now()), 'resumed_at', to_jsonb(now()))
WHERE n.exploration_id=$1 AND n.id=ANY($2::bigint[]) AND n.kind='intent' AND n.state='waiting'
RETURNING n.id`, s.expID, locked)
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
	return ids, rows.Err()
}

// CountWaitingIntents counts sleeping intents (used by the dispatch snapshot and
// the planner's bounded view).
func (s *ExplorationStore) CountWaitingIntents() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM exploration_nodes
WHERE exploration_id=$1 AND kind='intent' AND state='waiting'`, s.expID).Scan(&n)
	return n, err
}

// WaitingIntentSignature mirrors BlockedIntentSignature for the blocked-intent
// watchdog: it changes only when the set of sleeping intents or their missing
// requirements change, so a sweep can de-duplicate repeated planner wakes.
func (s *ExplorationStore) WaitingIntentSignature() (string, error) {
	rows, err := s.db.Query(`SELECT n.id,
  COALESCE(jsonb_array_length(blackboard_requirement_issues(n.payload, n.exploration_id)),0)
FROM exploration_nodes n
WHERE n.exploration_id=$1 AND n.kind='intent' AND n.state='waiting'
ORDER BY n.id`, s.expID)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var b strings.Builder
	for rows.Next() {
		var id int64
		var missing int
		if err := rows.Scan(&id, &missing); err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "%d=%d;", id, missing)
	}
	return b.String(), rows.Err()
}
