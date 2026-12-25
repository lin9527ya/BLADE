package db

import (
	"encoding/json"
	"fmt"
)

// Hypothesis nodes separate an explicit cross-intent working expectation from
// confirmed facts. Evidence facts/findings point at a hypothesis with
// supports/refutes edges; single-intent hypotheses belong directly in
// intent.payload.hypothesis.
func (s *ExplorationStore) AddHypothesis(summary, hypothesis string, anchors []int64) (int64, error) {
	return s.AddHypothesisFrom(summary, hypothesis, "planner", anchors, 0)
}

// AddHypothesisFrom creates a hypothesis node with explicit origin and optional
// producerIntentID lineage edge (intent --yields--> hypothesis).
func (s *ExplorationStore) AddHypothesisFrom(summary, hypothesis, origin string, anchors []int64, producerIntentID int64) (int64, error) {
	if summary == "" {
		summary = hypothesis
	}
	if origin == "" {
		origin = "planner"
	}
	payload := map[string]any{"summary": summary}
	if hypothesis != "" {
		payload["hypothesis"] = hypothesis
	}
	id, err := s.AddNode(KindHypothesis, payload, 5, "open", origin, anchors)
	if err != nil {
		return 0, err
	}
	if producerIntentID > 0 {
		_, _ = s.db.Exec(`INSERT INTO exploration_edges(exploration_id,src_id,rel,dst_id) VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`,
			s.expID, producerIntentID, RelYields, id)
	}
	return id, nil
}

func (s *ExplorationStore) LinkHypothesisEvidence(hypothesisID int64, rel string, evidenceIDs []int64) error {
	if rel != RelSupports && rel != RelRefutes {
		return fmt.Errorf("hypothesis relation must be supports or refutes")
	}
	h, err := s.GetNode(hypothesisID)
	if err != nil {
		return err
	}
	if h == nil || h.Kind != KindHypothesis {
		return fmt.Errorf("hypothesis_id %d is not a hypothesis node", hypothesisID)
	}
	for _, eid := range evidenceIDs {
		e, err := s.GetNode(eid)
		if err != nil {
			return err
		}
		if e == nil || (e.Kind != KindFact && e.Kind != KindFinding) {
			return fmt.Errorf("evidence %d must be a fact or finding", eid)
		}
		if _, err := s.db.Exec(`INSERT INTO exploration_edges(exploration_id,src_id,rel,dst_id) VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`,
			s.expID, eid, rel, hypothesisID); err != nil {
			return err
		}
	}
	return nil
}

type HypothesisSummary struct {
	ID         int64  `json:"id"`
	State      string `json:"state"`
	Summary    string `json:"summary"`
	Hypothesis string `json:"hypothesis,omitempty"`
	Supports   int    `json:"supports"`
	Refutes    int    `json:"refutes"`
}

func (s *ExplorationStore) ListHypotheses(limit int) ([]HypothesisSummary, error) {
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	rows, err := s.db.Query(`SELECT n.id, n.state, COALESCE(n.payload->>'summary',''), COALESCE(n.payload->>'hypothesis',''),
  (SELECT COUNT(*) FROM exploration_edges e WHERE e.exploration_id=n.exploration_id AND e.dst_id=n.id AND e.rel='supports')::int,
  (SELECT COUNT(*) FROM exploration_edges e WHERE e.exploration_id=n.exploration_id AND e.dst_id=n.id AND e.rel='refutes')::int
FROM exploration_nodes n
WHERE n.exploration_id=$1 AND n.kind='hypothesis' AND n.state IN ('open','supported','refuted')
ORDER BY (n.state='open') DESC, n.id DESC LIMIT $2`, s.expID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []HypothesisSummary{}
	for rows.Next() {
		var h HypothesisSummary
		if err := rows.Scan(&h.ID, &h.State, &h.Summary, &h.Hypothesis, &h.Supports, &h.Refutes); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

func (s *ExplorationStore) SetHypothesisState(id int64, state, note string) error {
	if state != "open" && state != "supported" && state != "refuted" {
		return fmt.Errorf("hypothesis state must be open/supported/refuted")
	}
	payload := map[string]any{}
	if note != "" {
		payload["state_note"] = note
	}
	var res interface{ RowsAffected() (int64, error) }
	var err error
	if len(payload) > 0 {
		raw, _ := json.Marshal(payload)
		res, err = s.db.Exec(`UPDATE exploration_nodes SET state=$1, payload=payload||$2::jsonb, content_version=content_version+1
WHERE id=$3 AND exploration_id=$4 AND kind='hypothesis'`, state, string(raw), id, s.expID)
	} else {
		res, err = s.db.Exec(`UPDATE exploration_nodes SET state=$1, content_version=content_version+1
WHERE id=$2 AND exploration_id=$3 AND kind='hypothesis'`, state, id, s.expID)
	}
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("hypothesis %d not found", id)
	}
	return nil
}
