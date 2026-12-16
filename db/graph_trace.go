package db

// TraceNode is one node in a bounded causal-chain query (evidence -> finding /
// hypothesis -> goal, lineage, contradictions). TraceEdge preserves the relation
// direction so the caller can render the chain instead of a flat node list.
type TraceNode struct {
	ID      int64  `json:"id"`
	Kind    string `json:"kind"`
	State   string `json:"state"`
	Summary string `json:"summary,omitempty"`
	Depth   int    `json:"depth"`
}

type TraceEdge struct {
	From int64  `json:"from"`
	To   int64  `json:"to"`
	Rel  string `json:"rel"`
}

type GraphTrace struct {
	FocusID   int64       `json:"focus_id"`
	Nodes     []TraceNode `json:"nodes"`
	Edges     []TraceEdge `json:"edges"`
	Truncated bool        `json:"truncated,omitempty"`
}

// TraceGraph walks both directions of the exploration graph from focusID up to
// depth hops and returns the bounded induced subgraph.
func (s *ExplorationStore) TraceGraph(focusID int64, depth int) (*GraphTrace, error) {
	if depth <= 0 {
		depth = 2
	}
	if depth > 4 {
		depth = 4
	}
	out := &GraphTrace{FocusID: focusID, Nodes: []TraceNode{}, Edges: []TraceEdge{}}
	if focusID <= 0 {
		return out, nil
	}
	rows, err := s.db.Query(`WITH RECURSIVE walk(id, depth) AS (
  SELECT $2::bigint, 0
  UNION
  SELECT CASE WHEN e.src_id=w.id THEN e.dst_id ELSE e.src_id END, w.depth+1
  FROM walk w
  JOIN exploration_edges e ON e.exploration_id=$1 AND (e.src_id=w.id OR e.dst_id=w.id)
  WHERE w.depth < $3
)
SELECT w.id, MIN(w.depth) AS depth, n.kind, n.state, COALESCE(n.payload->>'summary','')
FROM walk w
JOIN exploration_nodes n ON n.id=w.id AND n.exploration_id=$1
GROUP BY w.id, n.kind, n.state, n.payload->>'summary'
ORDER BY depth, w.id
LIMIT 120`, s.expID, focusID, depth)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	seen := map[int64]bool{}
	for rows.Next() {
		var n TraceNode
		if err := rows.Scan(&n.ID, &n.Depth, &n.Kind, &n.State, &n.Summary); err != nil {
			return nil, err
		}
		if len(out.Nodes) >= 100 {
			out.Truncated = true
			break
		}
		out.Nodes = append(out.Nodes, n)
		if !seen[n.ID] {
			seen[n.ID] = true
			ids = append(ids, n.ID)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return out, nil
	}
	er, err := s.db.Query(`SELECT src_id, rel, dst_id FROM exploration_edges
WHERE exploration_id=$1 AND src_id=ANY($2::bigint[]) AND dst_id=ANY($2::bigint[])
ORDER BY src_id, rel, dst_id LIMIT 300`, s.expID, ids)
	if err != nil {
		return nil, err
	}
	defer er.Close()
	for er.Next() {
		var e TraceEdge
		if err := er.Scan(&e.From, &e.Rel, &e.To); err != nil {
			return nil, err
		}
		out.Edges = append(out.Edges, e)
	}
	return out, er.Err()
}
