package db

import (
	"encoding/json"
	"strings"
)

// ScopedFact is a valid (non-superseded, non-dismissed) causal neighbor within
// 2 hops of a worker's intent.
type ScopedFact struct {
	ID         int64            `json:"id"`
	Kind       string           `json:"kind"`
	State      string           `json:"state"`
	Summary    string           `json:"summary"`
	Confidence string           `json:"confidence,omitempty"`
	Polarity   string           `json:"polarity,omitempty"`
	Depth      int              `json:"depth"`
	Sources    []EvidenceSource `json:"source_refs,omitempty"`
}

// AreaDeadEnd is a confirmed negative fact or ruled_out finding anchored to the
// same target assets or produced along the same attack route across the ENTIRE
// exploration history (not truncated by any global recent-N window).
type AreaDeadEnd struct {
	ID            int64  `json:"id"`
	Kind          string `json:"kind"`
	Summary       string `json:"summary"`
	Limitations   string `json:"limitations,omitempty"`
	Preconditions string `json:"preconditions,omitempty"`
	ReopenIf      string `json:"reopen_if,omitempty"`
	Endpoint      string `json:"endpoint,omitempty"`
	IdentityScope string `json:"identity_scope,omitempty"`
	ObservedAt    string `json:"observed_at,omitempty"`
}

// ScopedHypothesis is an active hypothesis attached near the current intent or
// its target assets.
type ScopedHypothesis struct {
	ID         int64  `json:"id"`
	State      string `json:"state"`
	Summary    string `json:"summary"`
	Hypothesis string `json:"hypothesis,omitempty"`
	Supports   int    `json:"supports"`
	Refutes    int    `json:"refutes"`
}

// WorkerScopedView holds the bounded, high-signal, intent-local blackboard
// projection appended at the tail of a worker's initial turn (preserving the
// shared task-level KV-cache prefix).
type WorkerScopedView struct {
	IntentID     int64              `json:"intent_id"`
	LocalFacts   []ScopedFact       `json:"local_facts,omitempty"`
	AreaDeadEnds []AreaDeadEnd      `json:"area_dead_ends,omitempty"`
	Hypotheses   []ScopedHypothesis `json:"hypotheses,omitempty"`
	Checkpoint   map[string]any     `json:"checkpoint,omitempty"`
}

// ScopedWorkerContext returns the 2-hop causal subgraph, full-history same-area
// dead-ends (negative facts + ruled_out findings), nearby active hypotheses, and
// any saved checkpoint for intentID.
func (s *ExplorationStore) ScopedWorkerContext(intentID int64, assetIDs []int64, route string) (*WorkerScopedView, error) {
	out := &WorkerScopedView{IntentID: intentID}
	if s == nil || s.db == nil || intentID <= 0 {
		return out, nil
	}

	// 1. Read saved checkpoint from the intent's payload (written by save_checkpoint).
	var rawCP []byte
	if err := s.db.QueryRow(`SELECT payload->'checkpoint'
FROM exploration_nodes
WHERE id=$1 AND exploration_id=$2 AND kind='intent' AND payload ? 'checkpoint'`, intentID, s.expID).Scan(&rawCP); err == nil && len(rawCP) > 0 {
		var cp map[string]any
		if json.Unmarshal(rawCP, &cp) == nil && len(cp) > 0 {
			out.Checkpoint = cp
		}
	}

	// 2. 2-hop causal neighborhood (valid, non-superseded facts & findings).
	factRows, err := s.db.Query(`WITH RECURSIVE walk(id, depth) AS (
  SELECT $2::bigint, 0
  UNION
  SELECT CASE WHEN e.src_id=w.id THEN e.dst_id ELSE e.src_id END, w.depth+1
  FROM walk w
  JOIN exploration_edges e ON e.exploration_id=$1
    AND e.rel IN ('derived_from','spawns','yields','supports','refutes','proves')
    AND (e.src_id=w.id OR e.dst_id=w.id)
  WHERE w.depth < 2
)
SELECT n.id, MIN(w.depth) AS depth, n.kind, n.state, n.payload
FROM walk w
JOIN exploration_nodes n ON n.id=w.id AND n.exploration_id=$1
WHERE n.id <> $2
  AND n.kind IN ('fact','finding')
  AND n.state NOT IN ('dismissed','deleted','ruled_out','false_positive','retracted')
  AND NOT EXISTS (
    SELECT 1 FROM exploration_edges sup
    WHERE sup.exploration_id=$1 AND sup.rel='supersedes' AND sup.dst_id=n.id
  )
GROUP BY n.id, n.kind, n.state, n.payload
ORDER BY depth ASC, n.id DESC
LIMIT 10`, s.expID, intentID)
	if err != nil {
		return nil, err
	}
	for factRows.Next() {
		var f ScopedFact
		var raw []byte
		if err := factRows.Scan(&f.ID, &f.Depth, &f.Kind, &f.State, &raw); err != nil {
			factRows.Close()
			return nil, err
		}
		var p struct {
			Summary      string            `json:"summary"`
			Confidence   string            `json:"confidence"`
			Polarity     string            `json:"polarity"`
			EvidenceMeta *EvidenceMetadata `json:"evidence_meta"`
		}
		if json.Unmarshal(raw, &p) == nil {
			f.Summary = strings.TrimSpace(p.Summary)
			f.Confidence = strings.TrimSpace(p.Confidence)
			f.Polarity = strings.TrimSpace(p.Polarity)
			if p.EvidenceMeta != nil && len(p.EvidenceMeta.Sources) > 0 {
				f.Sources = p.EvidenceMeta.Sources
			}
		}
		if f.Summary != "" {
			out.LocalFacts = append(out.LocalFacts, f)
		}
	}
	if err := factRows.Err(); err != nil {
		factRows.Close()
		return nil, err
	}
	factRows.Close()

	// 3. Full-history area dead-ends (negative facts & ruled_out findings) scoped
	// by overlapping asset anchors OR matching route.
	cleanRoute := strings.ToLower(strings.TrimSpace(route))
	if len(assetIDs) > 0 || cleanRoute != "" {
		deadRows, err := s.db.Query(`SELECT n.id, n.kind, n.payload
FROM exploration_nodes n
WHERE n.exploration_id=$1
  AND (
    (n.kind='fact' AND n.state='confirmed' AND (COALESCE(n.payload->>'polarity','')='negative' OR COALESCE(n.payload->>'fact_type','')='dead_end')
      AND NOT EXISTS (
        SELECT 1 FROM exploration_edges sup
        WHERE sup.exploration_id=$1 AND sup.rel='supersedes' AND sup.dst_id=n.id
      ))
    OR (n.kind='finding' AND n.state='ruled_out')
  )
  AND (
    (cardinality($2::bigint[]) > 0 AND EXISTS (
      SELECT 1 FROM exploration_anchors a
      WHERE a.node_id=n.id AND a.asset_id=ANY($2::bigint[])
    ))
    OR ($3 <> '' AND EXISTS (
      SELECT 1 FROM exploration_edges y
      JOIN exploration_nodes src ON src.id=y.src_id AND src.exploration_id=$1
      WHERE y.exploration_id=$1 AND y.rel='yields' AND y.dst_id=n.id
        AND lower(COALESCE(NULLIF(src.payload->>'route',''), NULLIF(src.payload->'contract'->>'route',''), '')) = $3
    ))
  )
ORDER BY (COALESCE(n.payload->>'fact_type','')='dead_end') DESC, n.id DESC
LIMIT 8`, s.expID, assetIDs, cleanRoute)
		if err != nil {
			return nil, err
		}
		for deadRows.Next() {
			var d AreaDeadEnd
			var raw []byte
			if err := deadRows.Scan(&d.ID, &d.Kind, &raw); err != nil {
				deadRows.Close()
				return nil, err
			}
			var p struct {
				Summary         string            `json:"summary"`
				Limitations     string            `json:"limitations"`
				Counterevidence string            `json:"counterevidence"`
				Preconditions   string            `json:"preconditions"`
				ReopenIf        string            `json:"reopen_if"`
				EvidenceMeta    *EvidenceMetadata `json:"evidence_meta"`
			}
			if json.Unmarshal(raw, &p) == nil {
				d.Summary = strings.TrimSpace(p.Summary)
				d.Limitations = strings.TrimSpace(p.Limitations)
				if d.Limitations == "" {
					d.Limitations = strings.TrimSpace(p.Counterevidence)
				}
				d.Preconditions = strings.TrimSpace(p.Preconditions)
				d.ReopenIf = strings.TrimSpace(p.ReopenIf)
				if p.EvidenceMeta != nil {
					d.Endpoint = strings.TrimSpace(p.EvidenceMeta.Endpoint)
					d.IdentityScope = strings.TrimSpace(p.EvidenceMeta.IdentityScope)
					d.ObservedAt = strings.TrimSpace(p.EvidenceMeta.ObservedAt)
				}
			}
			if d.Summary != "" {
				out.AreaDeadEnds = append(out.AreaDeadEnds, d)
			}
		}
		if err := deadRows.Err(); err != nil {
			deadRows.Close()
			return nil, err
		}
		deadRows.Close()
	}

	// 4. Nearby active hypotheses (within 2 hops of intent or anchored to same assets).
	hypRows, err := s.db.Query(`WITH RECURSIVE walk(id, depth) AS (
  SELECT $2::bigint, 0
  UNION
  SELECT CASE WHEN e.src_id=w.id THEN e.dst_id ELSE e.src_id END, w.depth+1
  FROM walk w
  JOIN exploration_edges e ON e.exploration_id=$1 AND (e.src_id=w.id OR e.dst_id=w.id)
  WHERE w.depth < 2
)
SELECT n.id, n.state, COALESCE(n.payload->>'summary',''), COALESCE(n.payload->>'hypothesis',''),
  (SELECT COUNT(*) FROM exploration_edges e WHERE e.exploration_id=n.exploration_id AND e.dst_id=n.id AND e.rel='supports')::int,
  (SELECT COUNT(*) FROM exploration_edges e WHERE e.exploration_id=n.exploration_id AND e.dst_id=n.id AND e.rel='refutes')::int
FROM exploration_nodes n
WHERE n.exploration_id=$1 AND n.kind='hypothesis' AND n.state IN ('open','supported')
  AND (
    n.id IN (SELECT id FROM walk)
    OR (cardinality($3::bigint[]) > 0 AND EXISTS (
      SELECT 1 FROM exploration_anchors a WHERE a.node_id=n.id AND a.asset_id=ANY($3::bigint[])
    ))
  )
ORDER BY (n.state='open') DESC, n.id DESC
LIMIT 5`, s.expID, intentID, assetIDs)
	if err != nil {
		return nil, err
	}
	defer hypRows.Close()
	for hypRows.Next() {
		var h ScopedHypothesis
		if err := hypRows.Scan(&h.ID, &h.State, &h.Summary, &h.Hypothesis, &h.Supports, &h.Refutes); err != nil {
			return nil, err
		}
		out.Hypotheses = append(out.Hypotheses, h)
	}
	if err := hypRows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
