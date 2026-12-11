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
    payload = (n.payload - 'waiting_since') || jsonb_build_object('woken_at', to_jsonb(now()), 'resumed_at', to_jsonb(now()))
WHERE n.exploration_id=$1 AND n.kind='intent' AND n.state='waiting'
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
	res, err := s.db.Exec(`UPDATE exploration_nodes n
SET state='waiting', content_version=content_version+1,
    payload = n.payload || jsonb_build_object('waiting_since', to_jsonb(now()))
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
	n, err := res.RowsAffected()
	return int(n), err
}

// awakenWaitingTx is the in-transaction form of AwakenWaitingIntents, used by
// writers that want the flip to be atomic with the fact/loot insert that caused it.
func (s *ExplorationStore) awakenWaitingTx(tx *sql.Tx) ([]int64, error) {
	rows, err := tx.Query(`UPDATE exploration_nodes n
SET state='open', content_version=content_version+1,
    payload = (n.payload - 'waiting_since') || jsonb_build_object('woken_at', to_jsonb(now()), 'resumed_at', to_jsonb(now()))
WHERE n.exploration_id=$1 AND n.kind='intent' AND n.state='waiting'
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
