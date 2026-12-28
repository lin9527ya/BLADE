package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// HoloCell-style race: the planner may place several mutually exclusive
// hypotheses about the same obstacle in one race_group. They run in parallel;
// the first one to produce evidence that passes the entry gate wins the group,
// and every other live member is cancelled as race_lost. The winner keeps
// running its own line; losers keep every fact they already wrote (they are real
// observations) and are simply not counted as the winner's output.
//
// The cancellation deliberately happens in a SEPARATE transaction after the
// evidence commits, guarded by a per-group advisory lock:
//
//   - every authoritative write opens its transaction with CheckWriteAuthorityTx,
//     which takes FOR UPDATE on the writer's own intent row (db/write_authority.go).
//     If the same transaction then updated sibling intents, two racing workers
//     would each hold their own row and wait on the other — a deterministic
//     deadlock, not an edge case.
//   - taking the advisory lock first (before any row lock) serialises resolution
//     per group and removes the cycle entirely.
//   - the winner marker is write-once. The first resolver wins; a later candidate
//     only marks itself lost, so a group can never have two winners or fire two
//     race_won triggers.

var raceGroupPattern = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,64}$`)

// ValidRaceGroup reports whether a race_group string is well-formed.
func ValidRaceGroup(g string) bool { return raceGroupPattern.MatchString(g) }

// ErrNoRace is returned when the producing intent is not part of a race group.
var ErrNoRace = errors.New("intent is not part of a race_group")

// RaceOutcome describes a resolved race. Losers lists intents that were flipped
// to race_lost by this call (possibly empty if this candidate lost the race).
type RaceOutcome struct {
	Group          string
	WinnerIntentID int64
	WinnerNodeID   int64
	Losers         []int64
	Won            bool
}

// raceWinnerPredicate decides whether a fact node is strong enough to win a
// group: it must be an observed, positive observation, and NOT a pure
// info/surface-only recon note (which is an intermediate step and must not
// prematurely kill sibling workers testing alternative exploit hypotheses).
func raceWinnerPredicate(confidence, polarity string, rawPayload []byte) bool {
	if confidence != ConfidenceObserved || polarity != "positive" {
		return false
	}
	if len(rawPayload) > 0 {
		var p struct {
			RaceWinner bool     `json:"race_winner"`
			Enables    []string `json:"enables"`
		}
		if json.Unmarshal(rawPayload, &p) == nil && !p.RaceWinner && len(p.Enables) > 0 {
			onlyRecon := true
			for _, en := range p.Enables {
				v := strings.ToLower(strings.TrimSpace(en))
				if v != "" && v != "info" && v != "surface" {
					onlyRecon = false
					break
				}
			}
			if onlyRecon {
				return false
			}
		}
	}
	return true
}

// ResolveRaceForWinner is called by the tool layer immediately after a fact
// commits. It returns ErrNoRace when the producing intent carries no race_group,
// so callers can ignore the non-race path cheaply.
func (s *ExplorationStore) ResolveRaceForWinner(nodeID int64) (*RaceOutcome, error) {
	return s.resolveRace(nodeID, true)
}

// ResolveOrphanRaces is the crash-window repair: it finds race groups with more
// than one live intent and no winner marker and resolves each deterministically
// (smallest producing node id wins, i.e. BIGSERIAL order). Called from the
// deadline coordinator's slow sweep; cheap when no group needs repair.
func (s *ExplorationStore) ResolveOrphanRaces(limit int) ([]RaceOutcome, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.Query(`SELECT COALESCE(payload->>'race_group','') AS g
FROM exploration_nodes
WHERE exploration_id=$1 AND kind='intent' AND payload ? 'race_group'
GROUP BY g
HAVING COUNT(*) FILTER (WHERE state IN ('open','running','paused','waiting')) > 1
   AND NOT bool_or(COALESCE((payload->>'race_winner')::boolean,false))
LIMIT $2`, s.expID, limit)
	if err != nil {
		return nil, err
	}
	var groups []string
	for rows.Next() {
		var g string
		if err := rows.Scan(&g); err != nil {
			rows.Close()
			return nil, err
		}
		groups = append(groups, g)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []RaceOutcome
	for _, g := range groups {
		if o, err := s.resolveRaceGroupOrphan(g); err == nil && o != nil {
			out = append(out, *o)
		}
	}
	return out, nil
}

func (s *ExplorationStore) resolveRaceGroupOrphan(group string) (*RaceOutcome, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtextextended($1,0))`,
		fmt.Sprintf("blade.race:%d:%s", s.expID, group)); err != nil {
		return nil, err
	}
	// 幂等复查：可能已被并发解析。
	var winner int64
	if err := tx.QueryRow(`SELECT id FROM exploration_nodes
WHERE exploration_id=$1 AND kind='intent' AND payload->>'race_group'=$2
  AND COALESCE((payload->>'race_winner')::boolean,false) LIMIT 1`, s.expID, group).Scan(&winner); err == nil {
		return nil, nil
	} else if err != sql.ErrNoRows {
		return nil, err
	}
	// 选一个有最近产出节点的活态成员；没有产出节点的组不解析（无胜负可言）。
	var winnerNode sql.NullInt64
	var winnerGoal string
	if err := tx.QueryRow(`SELECT i.id, n.id, COALESCE(i.payload->>'goal_id','')
FROM exploration_nodes i
JOIN exploration_edges e ON e.exploration_id=i.exploration_id AND e.src_id=i.id AND e.rel='yields'
JOIN exploration_nodes n ON n.id=e.dst_id AND n.kind='fact'
WHERE i.exploration_id=$1 AND i.kind='intent' AND i.payload->>'race_group'=$2
  AND i.state IN ('open','running','paused','waiting')
  AND COALESCE(n.payload->>'confidence','')='observed'
  AND COALESCE(n.payload->>'polarity','')='positive'
ORDER BY n.id ASC LIMIT 1`, s.expID, group).Scan(&winner, &winnerNode, &winnerGoal); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	o, err := s.cancelRaceLosersTx(tx, group, winner, winnerNode.Int64, winnerGoal)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return o, nil
}

// resolveRace is the write-path resolver: it looks up the producing intent and
// validates the winner predicate before touching siblings.
func (s *ExplorationStore) resolveRace(nodeID int64, _ bool) (*RaceOutcome, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// 由 yields 边反查产出意图；fact 只能有一个产出意图。
	var intentID int64
	var group, confidence, polarity, goalID string
	var factPayload []byte
	err = tx.QueryRow(`SELECT i.id, COALESCE(i.payload->>'race_group',''),
       COALESCE(n.payload->>'confidence',''), COALESCE(n.payload->>'polarity',''),
       COALESCE(i.payload->>'goal_id',''), n.payload
FROM exploration_nodes n
JOIN exploration_edges e ON e.exploration_id=n.exploration_id AND e.dst_id=n.id AND e.rel='yields'
JOIN exploration_nodes i ON i.id=e.src_id AND i.kind='intent'
WHERE n.id=$1 AND n.exploration_id=$2 AND n.kind='fact'
LIMIT 1`, nodeID, s.expID).Scan(&intentID, &group, &confidence, &polarity, &goalID, &factPayload)
	if err == sql.ErrNoRows {
		return nil, ErrNoRace
	}
	if err != nil {
		return nil, err
	}
	if group == "" {
		return nil, ErrNoRace
	}
	if !raceWinnerPredicate(confidence, polarity, factPayload) {
		// 不达获胜条件：不取消任何人，也不写 marker。
		return &RaceOutcome{Group: group, WinnerIntentID: intentID, WinnerNodeID: nodeID, Won: false}, nil
	}
	if _, err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtextextended($1,0))`,
		fmt.Sprintf("blade.race:%d:%s", s.expID, group)); err != nil {
		return nil, err
	}
	// marker 只写一次：已有赢家则本条落败。
	var existing int64
	if err := tx.QueryRow(`SELECT id FROM exploration_nodes
WHERE exploration_id=$1 AND kind='intent' AND payload->>'race_group'=$2
  AND COALESCE((payload->>'race_winner')::boolean,false) LIMIT 1`, s.expID, group).Scan(&existing); err == nil {
		// 已有赢家：把自己（若仍活态）标成落败，但不取消其他人。
		if _, err := tx.Exec(`UPDATE exploration_nodes
SET state='race_lost', completed_at=now(), owner=NULL, lease_expires_at=NULL,
    content_version=content_version+1,
    payload = payload || jsonb_build_object('race_won_by_intent',$3::bigint,'race_lost_at',to_jsonb(now()))
WHERE id=$1 AND exploration_id=$2 AND state IN ('open','running','paused','waiting')`,
			intentID, s.expID, existing); err != nil {
			return nil, err
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		return &RaceOutcome{Group: group, WinnerIntentID: existing, WinnerNodeID: nodeID, Won: false}, nil
	} else if err != sql.ErrNoRows {
		return nil, err
	}
	out, err := s.cancelRaceLosersTx(tx, group, intentID, nodeID, goalID)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}

// cancelRaceLosersTx marks this intent as the winner and flips every other live
// member of the group to race_lost. Caller holds the per-group advisory lock and
// an open transaction. It upsets the DB but is *not* a concurrent badge: the
// winner's own row is not locked here, so the UPDATE is a plain row update on
// siblings the caller does not already hold — see the package comment on why the
// advisory lock is taken before any row lock.
func (s *ExplorationStore) cancelRaceLosersTx(tx *sql.Tx, group string, winnerIntent, winnerNode int64, winnerGoal string) (*RaceOutcome, error) {
	if _, err := tx.Exec(`UPDATE exploration_nodes
SET payload = payload || jsonb_build_object('race_winner',true,'race_winner_node',$3::bigint),
    content_version=content_version+1
WHERE id=$1 AND exploration_id=$2`, winnerIntent, s.expID, winnerNode); err != nil {
		return nil, err
	}
	rows, err := tx.Query(`UPDATE exploration_nodes
SET state='race_lost', completed_at=now(), owner=NULL, lease_expires_at=NULL,
    blocked_reason=NULL, content_version=content_version+1,
    payload = payload || jsonb_build_object('race_won_by_intent',$3::bigint,'race_lost_at',to_jsonb(now()))
WHERE exploration_id=$1 AND kind='intent'
  AND payload->>'race_group'=$2 AND id<>$3
  AND state IN ('open','running','paused','waiting')
  AND COALESCE(payload->>'goal_id','')=$4
  AND COALESCE(payload->>'cleanup','') <> 'true'
RETURNING id`, s.expID, group, winnerIntent, winnerGoal)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var losers []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		losers = append(losers, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return &RaceOutcome{Group: group, WinnerIntentID: winnerIntent, WinnerNodeID: winnerNode, Losers: losers, Won: true}, nil
}

// ResolveRaceForFinding is the finding analogue of ResolveRaceForWinner. A
// finding wins its group when it is confirmed-for-display and severity is
// high or medium (low is an inference by the tool's own definition). The tool
// layer already ran the evidence gate, so the db layer only checks the
// persisted status/severity and never re-derives the gate.
func (s *ExplorationStore) ResolveRaceForFinding(nodeID int64) (*RaceOutcome, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var intentID int64
	var group, status, severity, goalID string
	err = tx.QueryRow(`SELECT i.id, COALESCE(i.payload->>'race_group',''),
       COALESCE(f.status,''), COALESCE(f.severity,''), COALESCE(i.payload->>'goal_id','')
FROM exploration_nodes n
JOIN exploration_edges e ON e.exploration_id=n.exploration_id AND e.dst_id=n.id AND e.rel='yields'
JOIN exploration_nodes i ON i.id=e.src_id AND i.kind='intent'
LEFT JOIN LATERAL (
  SELECT status, severity FROM findings WHERE node_id=n.id AND exploration_id=n.exploration_id ORDER BY id DESC LIMIT 1
) f ON true
WHERE n.id=$1 AND n.exploration_id=$2 AND n.kind='finding'
LIMIT 1`, nodeID, s.expID).Scan(&intentID, &group, &status, &severity, &goalID)
	if err == sql.ErrNoRows {
		return nil, ErrNoRace
	}
	if err != nil {
		return nil, err
	}
	if group == "" {
		return nil, ErrNoRace
	}
	// 只有"仍可成立的发现"能赢：被排除/撤回/忽略/待补证的状态是已经否掉的结论，
	// 不能拿它们去取消别人的假设。pending 与 confirmed-display 都算——工具层只在
	// 证据门通过后才调到这里（confirmed 或 confidence=high）。
	if !FindingConfirmedForDisplay(status) {
		// pending/open_proof_gap and every closed status are not conclusions; only a
		// confirmed-existence finding may cancel a sibling hypothesis.
		return &RaceOutcome{Group: group, WinnerIntentID: intentID, WinnerNodeID: nodeID, Won: false}, nil
	}
	sev := strings.ToLower(strings.TrimSpace(severity))
	if sev != SeverityHigh && sev != SeverityCritical && sev != SeverityMedium {
		return &RaceOutcome{Group: group, WinnerIntentID: intentID, WinnerNodeID: nodeID, Won: false}, nil
	}
	if _, err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtextextended($1,0))`,
		fmt.Sprintf("blade.race:%d:%s", s.expID, group)); err != nil {
		return nil, err
	}
	var existing int64
	if err := tx.QueryRow(`SELECT id FROM exploration_nodes
WHERE exploration_id=$1 AND kind='intent' AND payload->>'race_group'=$2
  AND COALESCE((payload->>'race_winner')::boolean,false) LIMIT 1`, s.expID, group).Scan(&existing); err == nil {
		if _, err := tx.Exec(`UPDATE exploration_nodes
SET state='race_lost', completed_at=now(), owner=NULL, lease_expires_at=NULL,
    content_version=content_version+1,
    payload = payload || jsonb_build_object('race_won_by_intent',$3::bigint,'race_lost_at',to_jsonb(now()))
WHERE id=$1 AND exploration_id=$2 AND state IN ('open','running','paused','waiting')`,
			intentID, s.expID, existing); err != nil {
			return nil, err
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		return &RaceOutcome{Group: group, WinnerIntentID: existing, WinnerNodeID: nodeID, Won: false}, nil
	} else if err != sql.ErrNoRows {
		return nil, err
	}
	// Winner marker 也写 race_winner_node，便于 ResumeRace 复用同一结构。
	if _, err := tx.Exec(`UPDATE exploration_nodes
SET payload = payload || jsonb_build_object('race_winner',true,'race_winner_node',$3::bigint),
    content_version=content_version+1
WHERE id=$1 AND exploration_id=$2`, intentID, s.expID, nodeID); err != nil {
		return nil, err
	}
	rows, err := tx.Query(`UPDATE exploration_nodes
SET state='race_lost', completed_at=now(), owner=NULL, lease_expires_at=NULL,
    blocked_reason=NULL, content_version=content_version+1,
    payload = payload || jsonb_build_object('race_won_by_intent',$3::bigint,'race_lost_at',to_jsonb(now()))
WHERE exploration_id=$1 AND kind='intent'
  AND payload->>'race_group'=$2 AND id<>$3
  AND state IN ('open','running','paused','waiting')
  AND COALESCE(payload->>'goal_id','')=$4
  AND COALESCE(payload->>'cleanup','') <> 'true'
RETURNING id`, s.expID, group, intentID, goalID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var losers []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		losers = append(losers, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &RaceOutcome{Group: group, WinnerIntentID: intentID, WinnerNodeID: nodeID, Losers: losers, Won: true}, nil
}

// RaceGroupLiveMembers lists the ids of intents in a group that are still live.
// Used by tests and by the trigger renderer; not on the hot path.
func (s *ExplorationStore) RaceGroupLiveMembers(group string) ([]int64, error) {
	rows, err := s.db.Query(`SELECT id FROM exploration_nodes
WHERE exploration_id=$1 AND kind='intent' AND payload->>'race_group'=$2
  AND state IN ('open','running','paused','waiting') ORDER BY id`, s.expID, group)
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

// RaceGroupGoalConflict reports whether an existing race group already contains
// a member linked to a different goal. A race group models hypotheses about the
// same obstacle; mixing goals lets one goal's winner cancel another goal's only
// branch. The tool layer rejects such a group before writing a new member.
func (s *ExplorationStore) RaceGroupGoalConflict(group string, goalID int64) (bool, error) {
	goal := ""
	if goalID > 0 {
		goal = fmt.Sprintf("%d", goalID)
	}
	var conflict bool
	err := s.db.QueryRow(`SELECT EXISTS(
  SELECT 1 FROM exploration_nodes
  WHERE exploration_id=$1 AND kind='intent' AND payload->>'race_group'=$2
    AND COALESCE(payload->>'goal_id','') <> $3
)`, s.expID, group, goal).Scan(&conflict)
	return conflict, err
}
