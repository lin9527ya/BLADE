package db

import (
	"context"
	"log"
)

// BackfillGoalLinkVerified (re)computes payload.goal_link_verified for live
// intents that carry a goal_id. It stamps legacy intents created before the
// host-side check existed, and it re-evaluates rows already carrying the flag:
// when the reachability rule tightens (e.g. task-root assets no longer count as
// proof of a goal link), previously-stamped true values must not keep granting
// GoalOpen / GoalTier / hardCap exemptions forever.
//
// The verdict is conservative — true only when the same reachability check
// passes now — and idempotent: rows whose stored value already matches are left
// untouched and not counted. Returns the number of rows changed.
func (s *ExplorationStore) BackfillGoalLinkVerified(ctx context.Context) (int, error) {
	if s == nil || s.db == nil {
		return 0, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT n.id, COALESCE(n.payload->>'goal_id',''),
  COALESCE(n.payload->>'goal_link_verified','')
FROM exploration_nodes n
WHERE n.exploration_id=$1 AND n.kind='intent'
  AND n.state IN ('open','running','paused','waiting')
  AND COALESCE(n.payload->>'goal_id','') <> ''`, s.expID)
	if err != nil {
		return 0, err
	}
	type row struct {
		id      int64
		goalID  int64
		current string
	}
	var pending []row
	for rows.Next() {
		var r row
		var goalRaw, current string
		if rows.Scan(&r.id, &goalRaw, &current) != nil {
			continue
		}
		r.goalID = parseInt64(goalRaw)
		r.current = current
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
		var parents, assets []int64
		// Parents for the reachability walk: normal lineage (derived_from) plus the
		// facts/intents this one yielded from (some fixtures and hand-built graphs
		// point yields at the new intent).
		prows, perr := s.db.QueryContext(ctx, `SELECT e.src_id FROM exploration_edges e
WHERE e.exploration_id=$1 AND e.dst_id=$2 AND e.rel IN ('derived_from','yields')
UNION
SELECT e.dst_id FROM exploration_edges e
WHERE e.exploration_id=$1 AND e.src_id=$2 AND e.rel IN ('derived_from','yields')`, s.expID, r.id)
		if perr == nil {
			for prows.Next() {
				var id int64
				if prows.Scan(&id) == nil {
					parents = append(parents, id)
				}
			}
			_ = prows.Close()
		}
		arows, aerr := s.db.QueryContext(ctx, `SELECT asset_id FROM exploration_anchors
WHERE exploration_id=$1 AND node_id=$2`, s.expID, r.id)
		if aerr == nil {
			for arows.Next() {
				var id int64
				if arows.Scan(&id) == nil {
					assets = append(assets, id)
				}
			}
			_ = arows.Close()
		}
		reachable, hasBranches, rerr := s.GoalBranchReachability(r.goalID, parents, assets)
		if rerr != nil {
			continue
		}
		verified := reachable || !hasBranches
		want := "false"
		if verified {
			want = "true"
		}
		if r.current == want {
			continue
		}
		if _, uerr := s.db.ExecContext(ctx, `UPDATE exploration_nodes
SET payload = payload || jsonb_build_object('goal_link_verified', $2::boolean)
WHERE id=$1 AND exploration_id=$3`, r.id, verified, s.expID); uerr != nil {
			log.Printf("[goal-link] backfill intent %d failed: %v", r.id, uerr)
			continue
		}
		stamped++
	}
	return stamped, nil
}
