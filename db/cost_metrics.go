package db

// RouteCostStat attributes recorded LLM token usage to the exploration route of
// the intent node the activity belongs to.
type RouteCostStat struct {
	Route        string  `json:"route"`
	InputTokens  int64   `json:"input_tokens"`
	OutputTokens int64   `json:"output_tokens"`
	CacheRead    int64   `json:"cache_read_tokens"`
	CacheWrite   int64   `json:"cache_write_tokens"`
	CacheHitRate float64 `json:"cache_hit_rate"`
	Activities   int64   `json:"activities"`
}

func (s *ExplorationStore) RouteCostStats(limit int) ([]RouteCostStat, error) {
	if limit <= 0 {
		limit = 5
	}
	if limit > 20 {
		limit = 20
	}
	rows, err := s.db.Query(`WITH parents AS (
  SELECT dst_id, MIN(src_id) AS parent_id FROM exploration_edges
  WHERE exploration_id=$1 AND rel='derived_from' GROUP BY dst_id
)
SELECT LOWER(`+intentRouteSQL+`) AS route,
       COALESCE(SUM(a.input_tokens),0)::bigint,
       COALESCE(SUM(a.output_tokens),0)::bigint,
       COALESCE(SUM(a.cache_read_tokens),0)::bigint,
       COALESCE(SUM(a.cache_write_tokens),0)::bigint,
       COUNT(*)::bigint
FROM activity a
JOIN exploration_nodes n ON n.id=a.node_id AND n.exploration_id=a.exploration_id
LEFT JOIN parents p ON p.dst_id=n.id
WHERE a.exploration_id=$1 AND n.kind='intent'
  AND (COALESCE(a.input_tokens,0)+COALESCE(a.output_tokens,0)+COALESCE(a.cache_read_tokens,0)) > 0
GROUP BY 1
ORDER BY (COALESCE(SUM(a.input_tokens),0)+COALESCE(SUM(a.cache_read_tokens),0)+COALESCE(SUM(a.output_tokens),0)) DESC
LIMIT $2`, s.expID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RouteCostStat{}
	for rows.Next() {
		var r RouteCostStat
		if err := rows.Scan(&r.Route, &r.InputTokens, &r.OutputTokens, &r.CacheRead, &r.CacheWrite, &r.Activities); err != nil {
			return nil, err
		}
		den := r.InputTokens + r.CacheRead + r.CacheWrite
		if den > 0 {
			r.CacheHitRate = float64(r.CacheRead) / float64(den)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
