package db

import (
	"database/sql"
	"fmt"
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
// transaction as the invalidating write.
func (s *ExplorationStore) cascadeInvalidatedIntentsTx(tx *sql.Tx, invalidatedIDs []int64, reason string) (parked []int64, impactedRunning []int64, err error) {
	if len(invalidatedIDs) == 0 {
		return nil, nil, nil
	}
	if strings.TrimSpace(reason) == "" {
		reason = "premise_superseded"
	}
	seenParked := map[int64]bool{}
	// 1. Park open intents whose payload.requires just became unsatisfied.
	reqRows, err := tx.Query(`UPDATE exploration_nodes n
SET state='waiting', content_version=content_version+1,
    payload = n.payload || jsonb_build_object('waiting_since', to_jsonb(now()), 'waiting_reason', to_jsonb('requirement_unsatisfied'::text), 'invalidated_premise_ids', to_jsonb($2::bigint[]))
WHERE n.exploration_id=$1 AND n.kind='intent' AND n.state='open'
  AND n.payload ? 'requires'
  AND jsonb_array_length(blackboard_requirement_issues(n.payload, n.exploration_id))>0
RETURNING n.id`, s.expID, invalidatedIDs)
	if err != nil {
		return nil, nil, err
	}
	for reqRows.Next() {
		var id int64
		if err := reqRows.Scan(&id); err != nil {
			reqRows.Close()
			return nil, nil, err
		}
		if !seenParked[id] {
			seenParked[id] = true
			parked = append(parked, id)
		}
	}
	if err := reqRows.Err(); err != nil {
		reqRows.Close()
		return nil, nil, err
	}
	reqRows.Close()

	// 2. Park open intents directly derived_from any invalidated node (excluding verification intents).
	derRows, err := tx.Query(`UPDATE exploration_nodes n
SET state='waiting', content_version=content_version+1,
    payload = n.payload || jsonb_build_object('waiting_since', to_jsonb(now()), 'waiting_reason', to_jsonb($3::text), 'invalidated_premise_ids', to_jsonb($2::bigint[]))
WHERE n.exploration_id=$1 AND n.kind='intent' AND n.state='open'
  AND COALESCE(n.payload->>'verification','') <> 'true'
  AND COALESCE(n.payload->>'intent_kind','') <> 'verification'
  AND EXISTS (
    SELECT 1 FROM exploration_edges e
    WHERE e.exploration_id=$1 AND e.rel='derived_from'
      AND e.dst_id=n.id AND e.src_id=ANY($2::bigint[])
  )
RETURNING n.id`, s.expID, invalidatedIDs, reason)
	if err != nil {
		return nil, nil, err
	}
	for derRows.Next() {
		var id int64
		if err := derRows.Scan(&id); err != nil {
			derRows.Close()
			return nil, nil, err
		}
		if !seenParked[id] {
			seenParked[id] = true
			parked = append(parked, id)
		}
	}
	if err := derRows.Err(); err != nil {
		derRows.Close()
		return nil, nil, err
	}
	derRows.Close()

	// 3. Identify currently running intents relying on the invalidated facts (via requires or derived_from)
	// so the host can proactively SteerWork them instead of letting them burn turns on a dead premise.
	runRows, err := tx.Query(`SELECT n.id FROM exploration_nodes n
WHERE n.exploration_id=$1 AND n.kind='intent' AND n.state='running'
  AND COALESCE(n.payload->>'verification','') <> 'true'
  AND COALESCE(n.payload->>'intent_kind','') <> 'verification'
  AND (
    (n.payload ? 'requires' AND jsonb_array_length(blackboard_requirement_issues(n.payload, n.exploration_id))>0)
    OR EXISTS (
      SELECT 1 FROM exploration_edges e
      WHERE e.exploration_id=$1 AND e.rel='derived_from'
        AND e.dst_id=n.id AND e.src_id=ANY($2::bigint[])
    )
  )
ORDER BY n.id`, s.expID, invalidatedIDs)
	if err != nil {
		return nil, nil, err
	}
	defer runRows.Close()
	for runRows.Next() {
		var id int64
		if err := runRows.Scan(&id); err != nil {
			return nil, nil, err
		}
		impactedRunning = append(impactedRunning, id)
	}
	if err := runRows.Err(); err != nil {
		return nil, nil, err
	}
	return parked, impactedRunning, nil
}

// awakenWaitingTx is the in-transaction form of AwakenWaitingIntents, used by
// writers that want the flip to be atomic with the fact/loot insert that caused it.
func (s *ExplorationStore) awakenWaitingTx(tx *sql.Tx) ([]int64, error) {
	rows, err := tx.Query(`UPDATE exploration_nodes n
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
