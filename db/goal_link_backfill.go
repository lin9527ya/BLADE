package db

import (
	"context"
	"log"
)

// BackfillGoalLinkVerified stamps payload.goal_link_verified=true on legacy
// live intents that carry a valid goal_id without the flag yet.
//
// Aligned with the autonomous divergent exploration policy: any intent bound to
// a real goal node in this exploration is trusted (goal_link_verified=true), so
// restarts never downgrade divergent open-goal hypotheses back to false.
// Idempotent: rows already carrying goal_link_verified are left untouched.
func (s *ExplorationStore) BackfillGoalLinkVerified(ctx context.Context) (int, error) {
	if s == nil || s.db == nil {
		return 0, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT n.id, COALESCE(n.payload->>'goal_id','')
FROM exploration_nodes n
WHERE n.exploration_id=$1 AND n.kind='intent'
  AND n.state IN ('open','running','paused','waiting')
  AND COALESCE(n.payload->>'goal_id','') <> ''
  AND COALESCE(n.payload->>'goal_link_verified','') = ''`, s.expID)
	if err != nil {
		return 0, err
	}
	type row struct {
		id     int64
		goalID int64
	}
	var pending []row
	for rows.Next() {
		var r row
		var goalRaw string
		if rows.Scan(&r.id, &goalRaw) != nil {
			continue
		}
		r.goalID = parseInt64(goalRaw)
		if r.goalID > 0 {
			pending = append(pending, r)
		}
	}
	_ = rows.Close()
	if len(pending) == 0 {
		return 0, nil
	}
	stamped := 0
	for _, r := range pending {
		var exists bool
		if qerr := s.db.QueryRowContext(ctx, `SELECT EXISTS(
  SELECT 1 FROM exploration_nodes
  WHERE id=$1 AND exploration_id=$2 AND kind='goal' AND state <> 'deleted'
)`, r.goalID, s.expID).Scan(&exists); qerr != nil {
			continue
		}
		if _, uerr := s.db.ExecContext(ctx, `UPDATE exploration_nodes
SET payload = payload || jsonb_build_object('goal_link_verified', $2::boolean)
WHERE id=$1 AND exploration_id=$3`, r.id, exists, s.expID); uerr != nil {
			log.Printf("[goal-link] backfill intent %d failed: %v", r.id, uerr)
			continue
		}
		stamped++
	}
	return stamped, nil
}
