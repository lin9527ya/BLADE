package db

import (
	"encoding/json"
	"time"
)

// SalientFact is a high-signal unconsumed fact ranked across the ENTIRE
// exploration graph (not capped to the latest 120 rows), ensuring breakthrough
// capabilities, open leads, and pinned findings remain visible to the Planner
// even after thousands of subsequent probe/negative facts accumulate.
type SalientFact struct {
	ID         int64
	Summary    string
	Detail     string
	Polarity   string
	Confidence string
	Origin     string
	Enables    []string
	Pinned     bool
	LeadCount  int
	Salience   int
	CreatedAt  time.Time
}

// ListSalientUnconsumedFacts queries the entire exploration graph for confirmed,
// non-negative facts not yet derived into any non-deleted child intent and not
// currently folded into an active cold digest (pinned facts always stay visible),
// ordered by strategic salience DESC, id DESC.
func (s *ExplorationStore) ListSalientUnconsumedFacts(limit int) ([]SalientFact, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 12
	}
	if limit > 100 {
		limit = 100
	}
	rows, err := s.db.Query(`WITH scored AS (
  SELECT n.id,
         COALESCE(n.payload->>'summary','') AS summary,
         COALESCE(n.payload->>'detail','') AS detail,
         COALESCE(n.payload->>'polarity','') AS polarity,
         COALESCE(n.payload->>'confidence','') AS confidence,
         COALESCE(n.origin,'') AS origin,
         COALESCE(n.payload->'enables','[]'::jsonb) AS enables_json,
         COALESCE(n.payload->'pinned' = 'true'::jsonb, false) AS pinned,
         CASE WHEN jsonb_typeof(n.payload->'leads') = 'array'
              THEN jsonb_array_length(n.payload->'leads') ELSE 0 END AS lead_count,
         (
           CASE WHEN (n.payload->'pinned' = 'true'::jsonb) THEN 100 ELSE 0 END
           + CASE WHEN jsonb_typeof(n.payload->'enables') = 'array'
                   AND EXISTS (
                     SELECT 1 FROM jsonb_array_elements_text(n.payload->'enables') ev(v)
                     WHERE lower(ev.v) IN ('credential','foothold','access','privilege','rce','admin')
                   ) THEN 60
                  WHEN jsonb_typeof(n.payload->'enables') = 'array'
                   AND EXISTS (
                     SELECT 1 FROM jsonb_array_elements_text(n.payload->'enables') ev(v)
                     WHERE lower(ev.v) = 'surface'
                   ) THEN 20
                  ELSE 0 END
           + CASE WHEN jsonb_typeof(n.payload->'leads') = 'array'
                   AND jsonb_array_length(n.payload->'leads') > 0 THEN 40 ELSE 0 END
           + CASE WHEN lower(COALESCE(n.origin,'')) = 'proposal'
                   OR lower(COALESCE(n.payload->>'origin','')) = 'proposal' THEN 25 ELSE 0 END
           + CASE WHEN COALESCE(n.payload->>'confidence','') = 'observed'
                   AND COALESCE(n.payload->>'polarity','') = 'positive' THEN 20
                  WHEN COALESCE(n.origin,'') IN ('ks:cve_match','ks:traffic_diff')
                   OR COALESCE(n.payload->>'fact_type','') IN ('cve_lead','traffic_diff_lead') THEN 1
                  ELSE 5 END
         ) AS salience,
         n.created_at
  FROM exploration_nodes n
  WHERE n.exploration_id=$1
    AND n.kind='fact'
    AND n.state NOT IN ('origin','dismissed','deleted')
    AND COALESCE(n.payload->>'polarity','') <> 'negative'
    AND NOT EXISTS (
      SELECT 1 FROM exploration_edges e
      JOIN exploration_nodes i ON i.id=e.dst_id AND i.exploration_id=e.exploration_id
      WHERE e.exploration_id=$1 AND e.src_id=n.id AND e.rel='derived_from'
        AND i.kind='intent' AND i.state <> 'deleted'
    )
    AND (
      (n.payload->'pinned' = 'true'::jsonb)
      OR NOT EXISTS (
        SELECT 1 FROM exploration_edges cov
        JOIN exploration_nodes d ON d.id=cov.src_id AND d.exploration_id=cov.exploration_id
        WHERE cov.exploration_id=$1 AND cov.dst_id=n.id AND cov.rel='covers'
          AND d.kind='digest' AND d.state='active'
      )
    )
)
SELECT id, summary, detail, polarity, confidence, origin, enables_json::text, pinned, lead_count, salience, created_at
FROM scored
ORDER BY salience DESC, id DESC
LIMIT $2`, s.expID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]SalientFact, 0, limit)
	for rows.Next() {
		var f SalientFact
		var enablesRaw string
		if err := rows.Scan(&f.ID, &f.Summary, &f.Detail, &f.Polarity, &f.Confidence, &f.Origin,
			&enablesRaw, &f.Pinned, &f.LeadCount, &f.Salience, &f.CreatedAt); err != nil {
			return nil, err
		}
		if enablesRaw != "" && enablesRaw != "[]" {
			_ = json.Unmarshal([]byte(enablesRaw), &f.Enables)
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// CapabilitiesTotals aggregates enables capability tags across ALL active facts
// in the exploration graph via SQL (avoiding the 120-row delta window truncation).
func (s *ExplorationStore) CapabilitiesTotals() (map[string]int, error) {
	out := map[string]int{}
	if s == nil || s.db == nil {
		return out, nil
	}
	rows, err := s.db.Query(`SELECT ev.v, COUNT(*)::int
FROM exploration_nodes n,
     LATERAL jsonb_array_elements_text(n.payload->'enables') AS ev(v)
WHERE n.exploration_id=$1
  AND n.kind='fact'
  AND n.state NOT IN ('origin','dismissed','deleted')
  AND jsonb_typeof(n.payload->'enables') = 'array'
GROUP BY ev.v`, s.expID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var capName string
		var cnt int
		if err := rows.Scan(&capName, &cnt); err != nil {
			return nil, err
		}
		if capName != "" && cnt > 0 {
			out[capName] = cnt
		}
	}
	return out, rows.Err()
}
