package db

import "time"

// TimelineEntry is one row in the merged read-only audit timeline: graph change
// events and worker/planner activity ordered by time. It powers offline incident
// review ("why did the agent decide this then?").
type TimelineEntry struct {
	Time   time.Time `json:"time"`
	Source string    `json:"source"` // blackboard_event | activity
	Kind   string    `json:"kind"`
	Worker string    `json:"worker,omitempty"`
	Entity string    `json:"entity,omitempty"`
	Detail string    `json:"detail,omitempty"`
	NodeID *int64    `json:"node_id,omitempty"`
}

func (s *ExplorationStore) Timeline(limit int) ([]TimelineEntry, error) {
	if limit <= 0 {
		limit = 200
	}
	if limit > 2000 {
		limit = 2000
	}
	rows, err := s.db.Query(`SELECT t, source, kind, worker, entity, detail, node_id FROM (
  SELECT e.created_at AS t, 'blackboard_event' AS source, e.operation AS kind, ''::text AS worker,
         e.entity AS entity,
         (COALESCE(e.reason_code,'') || CASE WHEN COALESCE(e.old_state,'')<>COALESCE(e.new_state,'') THEN ' '||COALESCE(e.old_state,'')||'->'||COALESCE(e.new_state,'') ELSE '' END) AS detail,
         e.node_id
  FROM blackboard_events e
  WHERE e.exploration_id=$1
  UNION ALL
  SELECT a.created_at, 'activity', COALESCE(a.kind,''), COALESCE(a.worker,''), COALESCE(a.tool,''),
         COALESCE(a.summary,''), a.node_id
  FROM activity a
  WHERE a.exploration_id=$1
) u ORDER BY t DESC LIMIT $2`, s.expID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]TimelineEntry, 0, limit)
	for rows.Next() {
		var e TimelineEntry
		if err := rows.Scan(&e.Time, &e.Source, &e.Kind, &e.Worker, &e.Entity, &e.Detail, &e.NodeID); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
