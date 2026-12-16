package db

import "fmt"

// Hypothesis nodes separate an explicit expectation from confirmed facts.
// Evidence facts/findings point at a hypothesis with supports/refutes edges;
// the hypothesis state stays advisory until a caller/promotion explicitly changes it.
func (s *ExplorationStore) AddHypothesis(summary, hypothesis string, anchors []int64) (int64, error) {
	if summary == "" {
		summary = hypothesis
	}
	payload := map[string]any{"summary": summary}
	if hypothesis != "" {
		payload["hypothesis"] = hypothesis
	}
	return s.AddNode(KindHypothesis, payload, 5, "open", "planner", anchors)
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
