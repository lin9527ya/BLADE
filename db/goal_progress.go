package db

import "database/sql"

// GoalProgress is the structural coverage of one goal: how many intents are
// linked to it, their lifecycle split, and how many evidence edges already prove
// it. It is deliberately descriptive, not an acceptance predicate; the planner
// still has to judge whether the evidence actually satisfies the goal.
type GoalProgress struct {
	IntentTotal int
	Open        int
	Running     int
	Waiting     int
	Done        int
	Evidence    int
}

// GoalProgressFor batches goal progress in two queries. Intents are linked with
// goal --spawns--> intent; evidence with evidence --proves--> goal. Goal ids not
// present in either relation are returned with zero counts.
func (s *ExplorationStore) GoalProgressFor(goalIDs []int64) (map[int64]GoalProgress, error) {
	out := map[int64]GoalProgress{}
	if len(goalIDs) == 0 {
		return out, nil
	}
	for _, id := range goalIDs {
		if id > 0 {
			out[id] = GoalProgress{}
		}
	}
	rows, err := s.db.Query(`SELECT e.src_id,
  COUNT(*),
  COUNT(*) FILTER (WHERE i.state='open'),
  COUNT(*) FILTER (WHERE i.state='running'),
  COUNT(*) FILTER (WHERE i.state='waiting'),
  COUNT(*) FILTER (WHERE i.state NOT IN ('open','running','paused','waiting','deleted'))
FROM exploration_edges e
JOIN exploration_nodes i ON i.id=e.dst_id AND i.exploration_id=e.exploration_id AND i.kind='intent'
WHERE e.exploration_id=$1 AND e.rel='spawns' AND e.src_id=ANY($2::bigint[]) AND i.state <> 'deleted'
GROUP BY e.src_id`, s.expID, goalIDs)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id int64
		var p GoalProgress
		if err := rows.Scan(&id, &p.IntentTotal, &p.Open, &p.Running, &p.Waiting, &p.Done); err != nil {
			rows.Close()
			return nil, err
		}
		out[id] = p
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	rows, err = s.db.Query(`SELECT dst_id, COUNT(*) FROM exploration_edges
WHERE exploration_id=$1 AND rel='proves' AND dst_id=ANY($2::bigint[])
GROUP BY dst_id`, s.expID, goalIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		p := out[id]
		p.Evidence = n
		out[id] = p
	}
	return out, rows.Err()
}

// CountIntentsWithoutGoal counts live (open/running/paused) intents that have no
// goal link AND no explicit goal_unlinked_reason. These are the silent drift
// directions; intentional exploration/seed/human direct writes are counted by
// CountDeclaredGoalUnlinked so they don't inflate the warning. Terminal intents
// are excluded so the number describes current drift, not history.
func (s *ExplorationStore) CountIntentsWithoutGoal() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM exploration_nodes i
WHERE i.exploration_id=$1 AND i.kind='intent' AND i.state IN ('open','running','paused','waiting')
  AND COALESCE(i.payload->>'goal_unlinked_reason','')=''
  AND NOT EXISTS (
    SELECT 1 FROM exploration_edges e
    JOIN exploration_nodes g ON g.id=e.src_id AND g.exploration_id=e.exploration_id
    WHERE e.exploration_id=$1 AND e.dst_id=i.id AND e.rel='spawns' AND g.kind='goal'
  )`, s.expID).Scan(&n)
	return n, err
}

// CountDeclaredGoalUnlinked counts live intents that explicitly declared why
// they do not serve a goal. This is deliberate exploration, not silent drift.
func (s *ExplorationStore) CountDeclaredGoalUnlinked() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM exploration_nodes i
WHERE i.exploration_id=$1 AND i.kind='intent' AND i.state IN ('open','running','paused','waiting')
  AND COALESCE(i.payload->>'goal_unlinked_reason','')<>''
  AND NOT EXISTS (
    SELECT 1 FROM exploration_edges e
    JOIN exploration_nodes g ON g.id=e.src_id AND g.exploration_id=e.exploration_id
    WHERE e.exploration_id=$1 AND e.dst_id=i.id AND e.rel='spawns' AND g.kind='goal'
  )`, s.expID).Scan(&n)
	return n, err
}

// CountOpenGoalsWithoutLiveIntent counts open goals that have no open/running
// intent linked through goal --spawns--> intent. Paused branches do not count
// as live: a goal covered only by parked work is exactly the drift this
// diagnostic is meant to surface.
func (s *ExplorationStore) CountOpenGoalsWithoutLiveIntent() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM exploration_nodes g
WHERE g.exploration_id=$1 AND g.kind='goal' AND g.state='open'
  AND NOT EXISTS (
    SELECT 1 FROM exploration_edges e
    JOIN exploration_nodes i ON i.id=e.dst_id AND i.exploration_id=e.exploration_id
    WHERE e.exploration_id=$1 AND e.src_id=g.id AND e.rel='spawns'
      AND i.kind='intent' AND i.state IN ('open','running')
  )`, s.expID).Scan(&n)
	return n, err
}

// CountOpenGoalsWaitingOnly counts open goals whose only linked live branch is
// waiting (no open/running work). Waiting is a real branch, not abandonment:
// the planner should see "waiting-only" separately from "no branch at all".
func (s *ExplorationStore) CountOpenGoalsWaitingOnly() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM exploration_nodes g
WHERE g.exploration_id=$1 AND g.kind='goal' AND g.state='open'
  AND EXISTS (
    SELECT 1 FROM exploration_edges e
    JOIN exploration_nodes i ON i.id=e.dst_id AND i.exploration_id=e.exploration_id
    WHERE e.exploration_id=$1 AND e.src_id=g.id AND e.rel='spawns'
      AND i.kind='intent' AND i.state='waiting'
  )
  AND NOT EXISTS (
    SELECT 1 FROM exploration_edges e
    JOIN exploration_nodes i ON i.id=e.dst_id AND i.exploration_id=e.exploration_id
    WHERE e.exploration_id=$1 AND e.src_id=g.id AND e.rel='spawns'
      AND i.kind='intent' AND i.state IN ('open','running')
  )`, s.expID).Scan(&n)
	return n, err
}

// CountClaimableUnlinkedExploration counts claimable open intents explicitly marked
// as unlinked exploration so open-goal runs can cap unlinked exploration saturation
// without restricting goal-linked intents.
func (s *ExplorationStore) CountClaimableUnlinkedExploration() (int, error) {
	var cnt int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM exploration_nodes n
WHERE n.exploration_id=$1 AND n.kind='intent' AND n.state='open'
  AND COALESCE(n.payload->>'goal_unlinked_reason','')='exploration'
  AND `+intentClaimableSQL, s.expID).Scan(&cnt)
	return cnt, err
}

// OpenGoalGapIDs lists open goals with no open/running linked intent, newest
// first. Used by the planner budget so the round can name the actual gap instead
// of only seeing an aggregate count.
func (s *ExplorationStore) OpenGoalGapIDs(limit int) ([]int64, error) {
	if limit <= 0 {
		limit = 8
	}
	rows, err := s.db.Query(`SELECT g.id FROM exploration_nodes g
WHERE g.exploration_id=$1 AND g.kind='goal' AND g.state='open'
  AND NOT EXISTS (
    SELECT 1 FROM exploration_edges e
    JOIN exploration_nodes i ON i.id=e.dst_id AND i.exploration_id=e.exploration_id
    WHERE e.exploration_id=$1 AND e.src_id=g.id AND e.rel='spawns'
      AND i.kind='intent' AND i.state IN ('open','running')
  )
ORDER BY g.id ASC LIMIT $2`, s.expID, limit)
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

// CountLiveUnlinkedExploration counts every live (open/running/paused/waiting)
// intent explicitly marked as unlinked exploration. The exploration budget must
// include running branches: counting only claimable/open work let a task keep
// adding side directions as soon as previous ones were claimed.
func (s *ExplorationStore) CountLiveUnlinkedExploration() (int, error) {
	var cnt int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM exploration_nodes n
WHERE n.exploration_id=$1 AND n.kind='intent' AND n.state IN ('open','running','paused','waiting')
  AND COALESCE(n.payload->>'goal_unlinked_reason','')='exploration'`, s.expID).Scan(&cnt)
	return cnt, err
}

// GoalDrift is one open goal's actionable drift metrics: whether any active
// branch exists, how many branches are dormant, how long since the last proof,
// and how many live direct branches have produced nothing yet.
type GoalDrift struct {
	GoalID                 int64
	NoLive                 bool
	Waiting                int
	LastEvidenceAgeMinutes int // -1 = no proves evidence
	DirectNoYield          int
}

// GoalDriftFor batches drift metrics for the given goals. It is a read model for
// the planner, not a scheduling or acceptance predicate.
func (s *ExplorationStore) GoalDriftFor(goalIDs []int64) (map[int64]GoalDrift, error) {
	out := map[int64]GoalDrift{}
	if len(goalIDs) == 0 {
		return out, nil
	}
	for _, id := range goalIDs {
		if id > 0 {
			out[id] = GoalDrift{GoalID: id, LastEvidenceAgeMinutes: -1}
		}
	}
	rows, err := s.db.Query(`
SELECT g.id,
  (SELECT COUNT(*) FROM exploration_edges e JOIN exploration_nodes i
     ON i.id=e.dst_id AND i.exploration_id=e.exploration_id
   WHERE e.exploration_id=$1 AND e.src_id=g.id AND e.rel='spawns'
     AND i.kind='intent' AND i.state IN ('open','running')),
  (SELECT COUNT(*) FROM exploration_edges e JOIN exploration_nodes i
     ON i.id=e.dst_id AND i.exploration_id=e.exploration_id
   WHERE e.exploration_id=$1 AND e.src_id=g.id AND e.rel='spawns'
     AND i.kind='intent' AND i.state='waiting'),
  (SELECT EXTRACT(EPOCH FROM (now()-MAX(e.created_at)))::bigint/60
     FROM exploration_edges e WHERE e.exploration_id=$1 AND e.rel='proves' AND e.dst_id=g.id),
  (SELECT COUNT(*) FROM exploration_edges e JOIN exploration_nodes i
     ON i.id=e.dst_id AND i.exploration_id=e.exploration_id
   WHERE e.exploration_id=$1 AND e.src_id=g.id AND e.rel='spawns'
     AND i.kind='intent' AND i.state IN ('open','running','paused','waiting')
     AND NOT EXISTS (SELECT 1 FROM exploration_edges y
       WHERE y.exploration_id=$1 AND y.src_id=i.id AND y.rel='yields'))
FROM exploration_nodes g
WHERE g.exploration_id=$1 AND g.kind='goal' AND g.id=ANY($2::bigint[])`, s.expID, goalIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var active, waiting, noYield int
		var evidenceAge sql.NullInt64
		if err := rows.Scan(&id, &active, &waiting, &evidenceAge, &noYield); err != nil {
			return nil, err
		}
		d := GoalDrift{GoalID: id, NoLive: active == 0, Waiting: waiting, DirectNoYield: noYield, LastEvidenceAgeMinutes: -1}
		if evidenceAge.Valid {
			d.LastEvidenceAgeMinutes = int(evidenceAge.Int64)
		}
		out[id] = d
	}
	return out, rows.Err()
}

// LiveIntentIDsWithoutGoal lists up to limit live intents that have neither a
// goal edge nor an explicit unlinked reason. The planner can use the ids to
// reclassify or retire silent drift instead of only seeing a count.
func (s *ExplorationStore) LiveIntentIDsWithoutGoal(limit int) ([]int64, error) {
	if limit <= 0 {
		limit = 5
	}
	rows, err := s.db.Query(`SELECT i.id FROM exploration_nodes i
WHERE i.exploration_id=$1 AND i.kind='intent' AND i.state IN ('open','running','paused','waiting')
  AND COALESCE(i.payload->>'goal_unlinked_reason','')=''
  AND NOT EXISTS (
    SELECT 1 FROM exploration_edges e
    JOIN exploration_nodes g ON g.id=e.src_id AND g.exploration_id=e.exploration_id
    WHERE e.exploration_id=$1 AND e.dst_id=i.id AND e.rel='spawns' AND g.kind='goal'
  )
ORDER BY i.id ASC LIMIT $2`, s.expID, limit)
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
