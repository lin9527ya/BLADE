package db

import "time"

type ProofGapFinding struct {
	ID       int64  `json:"id"`
	Severity string `json:"severity"`
	Summary  string `json:"summary"`
	AgeMin   int    `json:"age_min"`
}

// OutstandingProofGaps lists confirmed-candidate findings still waiting for
// proof, ordered by severity. Advisory only: the planner decides whether to
// close, downgrade, or park them.
func (s *ExplorationStore) OutstandingProofGaps(limit int) ([]ProofGapFinding, error) {
	if limit <= 0 {
		limit = 5
	}
	if limit > 20 {
		limit = 20
	}
	rows, err := s.db.Query(`SELECT id, COALESCE(LOWER(BTRIM(COALESCE(payload->>'severity',''))),''),
  COALESCE(payload->>'summary',''), created_at
FROM exploration_nodes
WHERE exploration_id=$1 AND kind='finding' AND state='open_proof_gap'
ORDER BY CASE COALESCE(LOWER(BTRIM(COALESCE(payload->>'severity',''))),'')
           WHEN 'critical' THEN 4 WHEN 'high' THEN 3 WHEN 'medium' THEN 2 ELSE 1 END DESC,
         id DESC LIMIT $2`, s.expID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ProofGapFinding{}
	now := time.Now()
	for rows.Next() {
		var f ProofGapFinding
		var created time.Time
		if err := rows.Scan(&f.ID, &f.Severity, &f.Summary, &created); err != nil {
			return nil, err
		}
		if !created.IsZero() {
			f.AgeMin = int(now.Sub(created).Minutes())
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

type LowSeverityDerivedIntent struct {
	IntentID  int64  `json:"intent_id"`
	FindingID int64  `json:"finding_id"`
	Severity  string `json:"severity"`
	Summary   string `json:"summary"`
}

// LowSeverityDerivedLiveIntents finds live intents derived from low/info
// confirmed findings. It is a cost/efficiency signal, not a block.
func (s *ExplorationStore) LowSeverityDerivedLiveIntents(limit int) ([]LowSeverityDerivedIntent, error) {
	if limit <= 0 {
		limit = 5
	}
	if limit > 20 {
		limit = 20
	}
	rows, err := s.db.Query(`SELECT i.id, f.id, COALESCE(LOWER(BTRIM(COALESCE(f.payload->>'severity',''))),''),
  COALESCE(i.payload->>'summary','')
FROM exploration_nodes i
JOIN exploration_edges e ON e.exploration_id=i.exploration_id AND e.dst_id=i.id AND e.rel IN ('derived_from','spawns')
JOIN exploration_nodes f ON f.id=e.src_id AND f.exploration_id=i.exploration_id
WHERE i.exploration_id=$1 AND i.kind='intent' AND i.state IN ('open','running')
  AND f.kind='finding' AND f.state='confirmed'
  AND COALESCE(LOWER(BTRIM(COALESCE(f.payload->>'severity',''))),'') IN ('low','info','informational')
ORDER BY i.id DESC LIMIT $2`, s.expID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []LowSeverityDerivedIntent{}
	for rows.Next() {
		var r LowSeverityDerivedIntent
		if err := rows.Scan(&r.IntentID, &r.FindingID, &r.Severity, &r.Summary); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
