package db

import (
	"encoding/json"
	"fmt"
	"strings"
)

// SetBranchRootID assigns the root branch identifier for an exploration node
// so token consumption and deterministic folding can be attributed per branch.
func (s *ExplorationStore) SetBranchRootID(nodeID, branchRootID int64) error {
	if nodeID <= 0 || branchRootID <= 0 {
		return nil
	}
	_, err := s.db.Exec(`UPDATE exploration_nodes SET branch_root_id=$1 WHERE id=$2 AND exploration_id=$3`,
		branchRootID, nodeID, s.expID)
	return err
}

// GetBranchRootID resolves a node's branch_root_id, falling back to nodeID itself.
func (s *ExplorationStore) GetBranchRootID(nodeID int64) int64 {
	if nodeID <= 0 {
		return 0
	}
	var root int64
	if err := s.db.QueryRow(`SELECT COALESCE(branch_root_id, 0) FROM exploration_nodes WHERE id=$1 AND exploration_id=$2`,
		nodeID, s.expID).Scan(&root); err == nil && root > 0 {
		return root
	}
	return nodeID
}

// ResolveBranchRootForParents returns the inherited branch_root_id for a newly
// created intent from its non-origin parent nodes (0 = this intent starts a new
// root branch and should use its own node ID).
func (s *ExplorationStore) ResolveBranchRootForParents(parentIDs []int64) int64 {
	if s == nil || len(parentIDs) == 0 {
		return 0
	}
	originID, _ := s.OriginFactID()
	for _, pid := range parentIDs {
		if pid <= 0 || pid == originID {
			continue
		}
		if root := s.GetBranchRootID(pid); root > 0 && root != originID {
			return root
		}
	}
	return 0
}

// BranchTokenSpend returns token spend per branch_root_id for taskID.
func (s *ExplorationStore) BranchTokenSpend(taskID string) (map[int64]int64, error) {
	if s == nil || s.db == nil {
		return map[int64]int64{}, nil
	}
	return s.db.BranchTokenSpend(taskID)
}

// TaskMode returns the normalized Route A task_mode ("coverage" | "reachability") for taskID.
func (s *ExplorationStore) TaskMode(taskID int64) string {
	if s == nil || s.db == nil || taskID <= 0 {
		return TaskModeCoverage
	}
	mode, err := s.db.GetTaskMode(taskID)
	if err != nil {
		return TaskModeCoverage
	}
	return mode
}

// PendingVerifyCount returns how many findings for taskID are awaiting independent Verifier checks.
func (s *ExplorationStore) PendingVerifyCount(taskID int64) int {
	if s == nil || s.db == nil || taskID <= 0 {
		return 0
	}
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM findings WHERE task_id=$1 AND verify_status=$2`,
		taskID, VerifyStatusPending).Scan(&n)
	return n
}

// SetFoldedSummary stores a deterministic 1-line folded handle on a closed or refuted node.
func (s *ExplorationStore) SetFoldedSummary(nodeID int64, summary string) error {
	if nodeID <= 0 {
		return nil
	}
	_, err := s.db.Exec(`UPDATE exploration_nodes SET folded_summary=$1 WHERE id=$2 AND exploration_id=$3`,
		utf8Clean(strings.TrimSpace(summary)), nodeID, s.expID)
	return err
}

// MarkNodeRefuted marks an existing node (intent/fact) as refuted with an optional unlock_hint
// and deterministic folded summary.
func (s *ExplorationStore) MarkNodeRefuted(nodeID int64, unlockHint, foldedSummary string) error {
	if nodeID <= 0 {
		return nil
	}
	_, err := s.db.Exec(`UPDATE exploration_nodes SET is_refuted=true, unlock_hint=$1, folded_summary=CASE WHEN $2<>'' THEN $2 ELSE folded_summary END WHERE id=$3 AND exploration_id=$4`,
		utf8Clean(strings.TrimSpace(unlockHint)), utf8Clean(strings.TrimSpace(foldedSummary)), nodeID, s.expID)
	return err
}

// AddRefutedFact appends a negative-knowledge fact node (is_refuted=true) linked to
// intentID so both Planner and future Workers targeting the same assets avoid repeating
// already-disproven paths.
func (s *ExplorationStore) AddRefutedFact(intentID int64, summary, detail, unlockHint, origin string, assetIDs []int64) (int64, error) {
	payloadMap := map[string]any{
		"summary":     strings.TrimSpace(summary),
		"detail":      strings.TrimSpace(detail),
		"confidence":  "observed",
		"is_refuted":  true,
		"unlock_hint": strings.TrimSpace(unlockHint),
	}
	raw, _ := json.Marshal(payloadMap)
	raw = jsonbClean(raw)
	if origin == "" {
		origin = "verifier"
	}
	branchRoot := s.GetBranchRootID(intentID)
	var branchArg any
	if branchRoot > 0 {
		branchArg = branchRoot
	}
	folded := fmt.Sprintf("[REFUTED | blocker: %s]", strings.TrimSpace(summary))
	if uh := strings.TrimSpace(unlockHint); uh != "" {
		folded = fmt.Sprintf("[REFUTED | %s | unlock: %s]", strings.TrimSpace(summary), uh)
	}
	var id int64
	err := s.db.QueryRow(`
INSERT INTO exploration_nodes(exploration_id, kind, payload, priority, state, origin, is_refuted, unlock_hint, folded_summary, branch_root_id)
VALUES ($1, 'fact', $2, 5, 'confirmed', $3, true, $4, $5, $6)
RETURNING id`,
		s.expID, string(raw), origin, utf8Clean(strings.TrimSpace(unlockHint)), utf8Clean(folded), branchArg).Scan(&id)
	if err != nil {
		return 0, err
	}
	for _, aid := range assetIDs {
		if aid > 0 {
			_, _ = s.db.Exec(`INSERT INTO exploration_anchors(node_id, asset_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`, id, aid)
		}
	}
	if intentID > 0 {
		_ = s.Link(intentID, RelYields, id)
	}
	return id, nil
}

// ListRefutedForAssets returns refuted negative-knowledge nodes in this exploration
// anchored to any of assetIDs (or all refuted nodes when assetIDs is empty), ordered
// chronologically (created_at ASC, id ASC) for KV-cache-friendly injection.
func (s *ExplorationStore) ListRefutedForAssets(assetIDs []int64, limit int) ([]*Node, error) {
	if limit <= 0 {
		limit = 20
	}
	if len(assetIDs) > 0 {
		r, qerr := s.db.Query(`
SELECT `+nodeCols+`
FROM exploration_nodes n
WHERE n.exploration_id = $1 AND n.is_refuted = true
  AND EXISTS (
      SELECT 1 FROM exploration_anchors a
      WHERE a.node_id = n.id AND a.asset_id = ANY($2::bigint[])
  )
ORDER BY n.created_at ASC, n.id ASC
LIMIT $3`, s.expID, assetIDs, limit)
		if qerr != nil {
			return nil, qerr
		}
		defer r.Close()
		return scanNodes(r)
	}
	r, err := s.db.Query(`
SELECT `+nodeCols+`
FROM exploration_nodes
WHERE exploration_id = $1 AND is_refuted = true
ORDER BY created_at ASC, id ASC
LIMIT $2`, s.expID, limit)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return scanNodes(r)
}

// ListByKindAsc lists nodes of a kind in strict chronological append-only order
// (created_at ASC, id ASC) so Planner prompt prefixes stay KV-cache stable.
func (s *ExplorationStore) ListByKindAsc(kind string, limit int) ([]*Node, error) {
	if limit <= 0 {
		limit = 500
	}
	rows, err := s.db.Query(`SELECT `+nodeCols+` FROM exploration_nodes
WHERE exploration_id=$1 AND kind=$2 ORDER BY created_at ASC, id ASC LIMIT $3`, s.expID, kind, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanNodes(rows)
}

// MarkNodeStale marks a historical fact node as stale without mutating its payload,
// allowing Planner and Workers to receive an append-only tail state-change notice
// while keeping the chronological KV-cache prefix untouched.
func (s *ExplorationStore) MarkNodeStale(nodeID int64, reason string) error {
	if nodeID <= 0 {
		return fmt.Errorf("fact_id 必须为正整数")
	}
	res, err := s.db.Exec(`UPDATE exploration_nodes
SET is_stale = true, stale_reason = $1
WHERE id = $2 AND exploration_id = $3 AND kind = 'fact'`,
		utf8Clean(strings.TrimSpace(reason)), nodeID, s.expID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("未找到本任务的 fact 节点 #%d", nodeID)
	}
	return nil
}

// ListStaleNodes returns fact nodes marked stale in strict chronological order
// (created_at ASC, id ASC) for KV-cache-safe tail projection.
func (s *ExplorationStore) ListStaleNodes(limit int) ([]*Node, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.Query(`SELECT `+nodeCols+` FROM exploration_nodes
WHERE exploration_id=$1 AND is_stale = true
ORDER BY created_at ASC, id ASC LIMIT $2`, s.expID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanNodes(rows)
}

// BranchYield summarizes productive outputs per branch_root_id so Planner can
// evaluate token spend vs real breakthroughs without rigid hard caps.
type BranchYield struct {
	Facts   int `json:"facts"`
	Proven  int `json:"proven"`
	Refuted int `json:"refuted"`
}

// BranchYieldStats aggregates non-refuted facts, proven findings, and refuted
// paths per branch_root_id across this exploration (resolving legacy nodes via
// their producing intent's branch_root_id).
func (s *ExplorationStore) BranchYieldStats() (map[int64]BranchYield, error) {
	rows, err := s.db.Query(`
SELECT COALESCE(NULLIF(n.branch_root_id, 0), NULLIF(i.branch_root_id, 0), i.id, 0) AS br,
       COUNT(DISTINCT n.id) FILTER (WHERE n.kind='fact' AND n.state<>'origin' AND NOT n.is_refuted) AS facts,
       COUNT(DISTINCT n.id) FILTER (WHERE n.kind='finding' AND COALESCE(n.payload->>'verify_status','')='proven') AS proven,
       COUNT(DISTINCT n.id) FILTER (WHERE n.is_refuted) AS refuted
FROM exploration_nodes n
LEFT JOIN exploration_edges e ON e.exploration_id = n.exploration_id AND e.dst_id = n.id AND e.rel = 'yields'
LEFT JOIN exploration_nodes i ON i.id = e.src_id AND i.kind = 'intent'
WHERE n.exploration_id = $1 AND n.kind IN ('fact','finding')
GROUP BY br`, s.expID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]BranchYield{}
	for rows.Next() {
		var br int64
		var y BranchYield
		if err := rows.Scan(&br, &y.Facts, &y.Proven, &y.Refuted); err != nil {
			return nil, err
		}
		if br > 0 {
			out[br] = y
		}
	}
	return out, rows.Err()
}

// QueryEntityNodes performs a zero-token read-only keyword/tag search across
// exploration nodes (including closed/folded branches and direct source tasks)
// so Planner can synthesize cross-branch clues on demand.
func (s *ExplorationStore) QueryEntityNodes(keyword, tag string, limit int) ([]*Node, error) {
	if limit <= 0 {
		limit = 20
	}
	if limit > 50 {
		limit = 50
	}
	kw := strings.TrimSpace(keyword)
	tg := strings.ToLower(strings.TrimSpace(tag))

	expIDs := []int64{s.expID}
	sourceByExp := map[int64]int64{}
	if sources, err := s.DirectSourceStores(); err == nil {
		for _, src := range sources {
			expIDs = append(expIDs, src.Task.ExplorationID)
			sourceByExp[src.Task.ExplorationID] = src.Task.TaskID
		}
	}

	where := []string{"exploration_id = ANY($1::bigint[])", "kind IN ('fact','finding','intent','hint')"}
	args := []any{expIDs}
	switch tg {
	case "fact", "finding", "intent", "hint":
		args = append(args, tg)
		where = append(where, fmt.Sprintf("kind = $%d", len(args)))
	case "refuted":
		where = append(where, "is_refuted = true")
	case "stale":
		where = append(where, "is_stale = true")
	}
	if kw != "" {
		args = append(args, "%"+kw+"%")
		p := len(args)
		where = append(where, fmt.Sprintf("(payload::text ILIKE $%d OR folded_summary ILIKE $%d OR unlock_hint ILIKE $%d OR stale_reason ILIKE $%d)", p, p, p, p))
	}
	args = append(args, limit)
	q := `SELECT exploration_id, ` + nodeCols + ` FROM exploration_nodes WHERE ` + strings.Join(where, " AND ") +
		fmt.Sprintf(" ORDER BY id ASC LIMIT $%d", len(args))
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Node
	for rows.Next() {
		var expID int64
		var n Node
		var payload []byte
		if err := rows.Scan(
			&expID, &n.ID, &n.Kind, &payload, &n.Priority, &n.State, &n.Origin, &n.Owner,
			&n.BlockedReason, &n.DeleteReason, &n.SemanticOutcome, &n.SemanticNote,
			&n.IsRefuted, &n.UnlockHint, &n.FoldedSummary, &n.BranchRootID, &n.IsStale, &n.StaleReason,
			&n.CreatedAt, &n.LogicalSessionID, &n.ExecutionGeneration, &n.ContentVersion,
		); err != nil {
			return nil, err
		}
		n.Payload = json.RawMessage(payload)
		if srcTask, ok := sourceByExp[expID]; ok {
			n.Inherited = true
			n.SourceTaskID = srcTask
		}
		out = append(out, &n)
	}
	return out, rows.Err()
}

// QueryEntityAssets performs a zero-token read-only keyword/tag search over assets
// visible to taskID (via task_ids or task_scope) for cross-branch entity synthesis.
func (s *AssetStore) QueryEntityAssets(taskID int64, keyword, tag string, limit int) ([]*Asset, error) {
	if s == nil || s.db == nil || taskID <= 0 {
		return nil, nil
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 50 {
		limit = 50
	}
	kw := strings.TrimSpace(keyword)
	tg := strings.ToLower(strings.TrimSpace(tag))

	where := []string{`(
		$1 = ANY(a.task_ids)
		OR EXISTS (
			SELECT 1 FROM task_scope ts
			WHERE ts.task_id = $1 AND (
				   (ts.kind='company'     AND a.company_id = ts.company_id)
				OR (ts.kind='root_domain' AND a.root_domain = ts.domain)
				OR (ts.kind='subdomain'   AND a.domain = ts.domain)
				OR (ts.kind IN ('ip','cidr') AND ts.net >>= try_inet(a.ip))
			)
		)
	)`}
	args := []any{taskID}
	switch tg {
	case "root_domain", "ip", "subdomain", "app", "service", "endpoint":
		args = append(args, tg)
		where = append(where, fmt.Sprintf("a.type = $%d", len(args)))
	case "credential":
		where = append(where, "(cardinality(a.auth) > 0 OR a.extra::text ILIKE '%token%' OR a.extra::text ILIKE '%password%' OR a.extra::text ILIKE '%secret%' OR a.extra::text ILIKE '%key%')")
	}
	if kw != "" {
		args = append(args, "%"+kw+"%")
		p := len(args)
		where = append(where, fmt.Sprintf(`(
			COALESCE(a.domain,'') ILIKE $%d OR COALESCE(a.url,'') ILIKE $%d OR COALESCE(a.ip,'') ILIKE $%d
			OR COALESCE(a.page_title,'') ILIKE $%d OR COALESCE(a.service_name,'') ILIKE $%d
			OR array_to_string(a.technologies, ',') ILIKE $%d
			OR COALESCE(a.extra::text,'') ILIKE $%d
			OR COALESCE(array_to_json(a.params)::text,'') ILIKE $%d
			OR COALESCE(array_to_json(a.auth)::text,'') ILIKE $%d
		)`, p, p, p, p, p, p, p, p, p))
	}
	args = append(args, limit)
	q := `SELECT DISTINCT a.id, a.type, COALESCE(a.domain,''), COALESCE(a.root_domain,''),
       COALESCE(a.ip,''), a.port, COALESCE(a.app_name,''), COALESCE(a.url,''),
       COALESCE(a.service_name,''), a.status_code, COALESCE(a.page_title,''), COALESCE(a.method,''),
       COALESCE(array_to_json(a.technologies), '[]'::json)::text,
       COALESCE(array_to_json(a.auth), '[]'::json)::text,
       COALESCE(a.extra::text, '{}')
FROM assets a WHERE ` + strings.Join(where, " AND ") + fmt.Sprintf(" ORDER BY a.id ASC LIMIT $%d", len(args))
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Asset
	for rows.Next() {
		var a Asset
		var port, sc *int
		var techJSON, authJSON, extraJSON string
		if err := rows.Scan(
			&a.ID, &a.Type, &a.Domain, &a.RootDomain, &a.IP, &port,
			&a.AppName, &a.URL, &a.ServiceName, &sc, &a.PageTitle, &a.Method,
			&techJSON, &authJSON, &extraJSON,
		); err != nil {
			return nil, err
		}
		a.Port = port
		a.StatusCode = sc
		_ = json.Unmarshal([]byte(techJSON), &a.Technologies)
		_ = json.Unmarshal([]byte(authJSON), &a.Auth)
		_ = json.Unmarshal([]byte(extraJSON), &a.Extra)
		out = append(out, &a)
	}
	return out, rows.Err()
}
