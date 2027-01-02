package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

const nodeCols = `id, kind, payload, priority, state, COALESCE(origin,''), COALESCE(owner,''), COALESCE(blocked_reason,''), COALESCE(delete_reason,''), COALESCE(semantic_outcome,''), COALESCE(semantic_note,''), COALESCE(is_refuted,false), COALESCE(unlock_hint,''), COALESCE(folded_summary,''), COALESCE(branch_root_id,0), COALESCE(is_stale,false), COALESCE(stale_reason,''), created_at, logical_session_id, execution_generation, content_version`

func scanNode(sc interface{ Scan(...any) error }) (*Node, error) {
	var n Node
	var payload []byte
	if err := sc.Scan(&n.ID, &n.Kind, &payload, &n.Priority, &n.State, &n.Origin, &n.Owner, &n.BlockedReason, &n.DeleteReason, &n.SemanticOutcome, &n.SemanticNote, &n.IsRefuted, &n.UnlockHint, &n.FoldedSummary, &n.BranchRootID, &n.IsStale, &n.StaleReason, &n.CreatedAt, &n.LogicalSessionID, &n.ExecutionGeneration, &n.ContentVersion); err != nil {
		return nil, err
	}
	n.Payload = json.RawMessage(payload)
	return &n, nil
}

func scanNodes(rows RowSet) ([]*Node, error) {
	var out []*Node
	for rows.Next() {
		n, err := scanNode(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// ListByKind lists nodes of a kind (newest first).
func (s *ExplorationStore) ListByKind(kind string, limit int) ([]*Node, error) {
	if limit <= 0 {
		limit = 500
	}
	rows, err := s.db.Query(`SELECT `+nodeCols+` FROM exploration_nodes
WHERE exploration_id=$1 AND kind=$2 ORDER BY id DESC LIMIT $3`, s.expID, kind, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanNodes(rows)
}

// BlackboardQuery is a read-side filter over exploration nodes. All fields are
// BlackboardQuery selects a bounded slice of exploration nodes. Every field is
// optional; empty/zero means no filter. Route matches contract.route or legacy
// risk_area. AssetID filters through exploration_anchors.
type BlackboardQuery struct {
	Kind           string
	State          string
	Route          string
	Q              string
	AssetID        int64
	Polarity       string
	Confidence     string
	Enables        string
	UnconsumedOnly bool
	GoalID         int64
	Limit          int
	Offset         int
}

// QueryBlackboard returns one newest-first page plus the exact total. It is a
// read-only projection for agents that need an asset/route/hypothesis slice
// beyond the bounded overview window.
func (s *ExplorationStore) QueryBlackboard(q BlackboardQuery) ([]*Node, int, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = 20
	}
	if limit > 200 {
		limit = 200
	}
	offset := q.Offset
	if offset < 0 {
		offset = 0
	}
	args := []any{s.expID}
	where := []string{"n.exploration_id=$1"}
	add := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	if kind := strings.TrimSpace(q.Kind); kind != "" {
		where = append(where, "n.kind="+add(kind))
	}
	if state := strings.TrimSpace(q.State); state != "" {
		where = append(where, "n.state="+add(state))
	}
	if q.AssetID > 0 {
		where = append(where, "EXISTS (SELECT 1 FROM exploration_anchors a WHERE a.node_id=n.id AND a.asset_id="+add(q.AssetID)+")")
	}
	if route := strings.TrimSpace(q.Route); route != "" {
		ph := add(route)
		where = append(where, "(COALESCE(n.payload->'contract'->>'route','')="+ph+" OR COALESCE(n.payload->>'risk_area','')="+ph+")")
	}
	if pol := strings.ToLower(strings.TrimSpace(q.Polarity)); pol != "" {
		where = append(where, "lower(COALESCE(n.payload->>'polarity',''))="+add(pol))
	}
	if conf := strings.ToLower(strings.TrimSpace(q.Confidence)); conf != "" {
		where = append(where, "lower(COALESCE(n.payload->>'confidence',''))="+add(conf))
	}
	if en := strings.ToLower(strings.TrimSpace(q.Enables)); en != "" {
		ph := add(en)
		where = append(where, "jsonb_typeof(n.payload->'enables')='array' AND EXISTS (SELECT 1 FROM jsonb_array_elements_text(n.payload->'enables') ev(v) WHERE lower(ev.v)="+ph+")")
	}
	if q.UnconsumedOnly {
		where = append(where, "n.kind='fact' AND n.state NOT IN ('origin','dismissed','deleted') AND COALESCE(n.payload->>'polarity','') <> 'negative' AND NOT EXISTS (SELECT 1 FROM exploration_edges e JOIN exploration_nodes i ON i.id=e.dst_id AND i.exploration_id=e.exploration_id WHERE e.exploration_id=$1 AND e.src_id=n.id AND e.rel='derived_from' AND i.kind='intent' AND i.state <> 'deleted')")
	}
	if q.GoalID > 0 {
		ph := add(q.GoalID)
		where = append(where, `n.id IN (
  WITH RECURSIVE branch(id, depth) AS (
    SELECT e.dst_id, 1 FROM exploration_edges e
    WHERE e.exploration_id=$1 AND e.src_id=`+ph+` AND e.rel='spawns'
    UNION
    SELECT e.dst_id, branch.depth + 1
    FROM exploration_edges e JOIN branch ON branch.id = e.src_id
    WHERE e.exploration_id=$1 AND e.rel IN ('yields','derived_from','spawns') AND branch.depth < 6
  )
  SELECT id FROM branch
)`)
	}
	var queryPh string
	if text := strings.TrimSpace(q.Q); text != "" {
		escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(text)
		queryPh = add("%" + escaped + "%")
		where = append(where, "(COALESCE(n.payload->>'summary','') ILIKE "+queryPh+
			" OR COALESCE(n.payload->>'detail','') ILIKE "+queryPh+
			" OR COALESCE(n.payload->>'hypothesis','') ILIKE "+queryPh+")")
	}
	whereSQL := strings.Join(where, " AND ")
	var total int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM exploration_nodes n WHERE "+whereSQL, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	lim := add(limit)
	off := add(offset)
	orderBy := "n.id DESC"
	if queryPh != "" {
		// Rank a summary hit above a hypothesis hit above a detail-only hit so a
		// keyword search surfaces the node that is actually about the query first.
		orderBy = "(CASE WHEN COALESCE(n.payload->>'summary','') ILIKE " + queryPh + " THEN 3 ELSE 0 END" +
			" + CASE WHEN COALESCE(n.payload->>'hypothesis','') ILIKE " + queryPh + " THEN 2 ELSE 0 END" +
			" + CASE WHEN COALESCE(n.payload->>'detail','') ILIKE " + queryPh + " THEN 1 ELSE 0 END) DESC, n.id DESC"
	}
	rows, err := s.db.Query(`SELECT `+nodeCols+` FROM exploration_nodes n WHERE `+whereSQL+
		` ORDER BY `+orderBy+` LIMIT `+lim+` OFFSET `+off, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	nodes, err := scanNodes(rows)
	return nodes, total, err
}

// ListByKindState lists nodes of a kind in one state (newest first).
//
// 先按状态过滤再截窗口：hint 里 consumed 的历史会越积越多，若先取最新 N 条再在内存里
// 过滤 active，更老的 active 提示会被永远挤出窗口——planner 看不到它，也就永远无法采纳。
func (s *ExplorationStore) ListByKindState(kind, state string, limit int) ([]*Node, error) {
	if limit <= 0 {
		limit = 500
	}
	rows, err := s.db.Query(`SELECT `+nodeCols+` FROM exploration_nodes
WHERE exploration_id=$1 AND kind=$2 AND state=$3 ORDER BY id DESC LIMIT $4`, s.expID, kind, state, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanNodes(rows)
}

// CountByKindState counts nodes of a kind in one state. Unlike len(ListByKindState(...))
// it stays exact when the list window is capped — pending_hints must not under-report
// just because the overview only shows the newest 50.
func (s *ExplorationStore) CountByKindState(kind, state string) (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM exploration_nodes
WHERE exploration_id=$1 AND kind=$2 AND state=$3`, s.expID, kind, state).Scan(&n)
	return n, err
}

// ListByKindPage returns one newest-first page of nodes of a kind for reverse
// pagination: up to `limit` nodes with id < `before` (before<=0 = the newest page).
// hasMore reports whether still-older nodes exist, so a client (e.g. the worker
// session list) can page past the old fixed cap instead of losing older intents.
func (s *ExplorationStore) ListByKindPage(kind string, before int64, limit int) ([]*Node, bool, error) {
	return s.ListByKindPageExcludingState(kind, "", before, limit)
}

// ListByKindPageExcludingState behaves like ListByKindPage, optionally omitting
// rows matching `excludeState` (for example `"deleted"` when populating the
// active worker session list) so soft-deleted rows do not crowd active pages.
func (s *ExplorationStore) ListByKindPageExcludingState(kind, excludeState string, before int64, limit int) ([]*Node, bool, error) {
	if limit <= 0 {
		limit = 300
	}
	where := `exploration_id=$1 AND kind=$2 AND ($3 <= 0 OR id < $3)`
	args := []any{s.expID, kind, before}
	if excludeState != "" {
		args = append(args, excludeState)
		where += fmt.Sprintf(` AND state <> $%d`, len(args))
	}
	args = append(args, limit+1)
	rows, err := s.db.Query(`SELECT `+nodeCols+` FROM exploration_nodes
WHERE `+where+` ORDER BY id DESC LIMIT $`+fmt.Sprintf("%d", len(args)), args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	nodes, err := scanNodes(rows)
	if err != nil {
		return nil, false, err
	}
	hasMore := len(nodes) > limit
	if hasMore {
		nodes = nodes[:limit]
	}
	return nodes, hasMore, nil
}

// listByKindPageFiltered is ListByKindPage with an optional summary keyword
// filter (payload->>'summary' ILIKE %q%). Fetches one extra row so the caller can
// probe hasMore. Empty q = no filter. Newest-first by id.
func (s *ExplorationStore) listByKindPageFiltered(kind string, before int64, limit int, q string) ([]*Node, error) {
	where := `exploration_id=$1 AND kind=$2 AND ($3 <= 0 OR id < $3)`
	args := []any{s.expID, kind, before}
	if q != "" {
		args = append(args, "%"+q+"%")
		where += fmt.Sprintf(` AND payload->>'summary' ILIKE $%d`, len(args))
	}
	args = append(args, limit+1)
	rows, err := s.db.Query(`SELECT `+nodeCols+` FROM exploration_nodes
WHERE `+where+` ORDER BY id DESC LIMIT $`+fmt.Sprintf("%d", len(args)), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanNodes(rows)
}

// listFindingsPageFiltered is the finding-specific paginated read: it excludes
// closed findings (retracted/false_positive/duplicate/ruled_out) in SQL so a page
// and its total are not skewed by tombstones that the model never sees.
func (s *ExplorationStore) listFindingsPageFiltered(before int64, limit int) ([]*Node, error) {
	args := []any{s.expID, before, limit + 1}
	rows, err := s.db.Query(`SELECT `+nodeCols+` FROM exploration_nodes
WHERE exploration_id=$1 AND kind='finding' AND ($2 <= 0 OR id < $2)
AND NOT EXISTS (
  SELECT 1 FROM findings f
  WHERE f.node_id=exploration_nodes.id
    AND f.status IN ('retracted','false_positive','duplicate','ruled_out')
)
ORDER BY id DESC LIMIT $3`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanNodes(rows)
}

func (s *ExplorationStore) countFindingsFiltered() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM exploration_nodes
WHERE exploration_id=$1 AND kind='finding'
AND NOT EXISTS (
  SELECT 1 FROM findings f
  WHERE f.node_id=exploration_nodes.id
    AND f.status IN ('retracted','false_positive','duplicate','ruled_out')
)`, s.expID).Scan(&n)
	return n, err
}

// countByKindFiltered counts nodes of a kind under the same summary filter, for a
// page's total. Empty q = count all of that kind.
func (s *ExplorationStore) countByKindFiltered(kind, q string) (int, error) {
	where := `exploration_id=$1 AND kind=$2`
	args := []any{s.expID, kind}
	if q != "" {
		args = append(args, "%"+q+"%")
		where += fmt.Sprintf(` AND payload->>'summary' ILIKE $%d`, len(args))
	}
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM exploration_nodes WHERE `+where, args...).Scan(&n)
	return n, err
}

// CountFinishedIntents counts this exploration's intents in a terminal state
// (done/negative/out-of-scope/blocked/exhausted/stopped/no_output) — graph_overview's
// done_intents_total, so the planner knows recent_done_intents (capped at a recent
// window) is a truncated view and stays cautious about "already tried" dedup.
// stopped 也算：被终止的方向必须能被看见，否则会被当成「没派过」重派。
func (s *ExplorationStore) CountFinishedIntents() (int, error) {
	var n int
	// 用常量而不是字面量：这份清单过去被抄成多处 SQL，加终态时漏改会让意图在某些
	// 查询里继续显示为"进行中"（见 IntentTerminalStates 的注释）。
	err := s.db.QueryRow(`SELECT COUNT(*) FROM exploration_nodes
WHERE exploration_id=$1 AND kind='intent' AND state IN `+IntentTerminalStatesSQL, s.expID).Scan(&n)
	return n, err
}

// CountEdges 是本 exploration 的边总数（SQL COUNT，不是 Edges(5000) 的窗口长度）。
func (s *ExplorationStore) CountEdges() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM exploration_edges WHERE exploration_id=$1`, s.expID).Scan(&n)
	return n, err
}

// CountOpenIntents counts this exploration's open intents — graph_overview's
// frontier_open, so the planner knows open_intents (capped at the top-N by
// priority) is a truncated view and there may be more claimable work.
func (s *ExplorationStore) CountOpenIntents() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM exploration_nodes
WHERE exploration_id=$1 AND kind='intent' AND state='open'`, s.expID).Scan(&n)
	return n, err
}

// intentClaimableSQL 是 Frontier / CountClaimableIntents / 批量计数共用的可领谓词。
//
// advisory（默认）永远可领；strict 只在前置仍处于 open/running/paused 时等待。
// 前置进入任何终态（包括 blocked/exhausted/stopped/out-of-scope/no_output/deleted）
// 即 fail-open：死前置不能被当成永久闸门，否则一次失败会把整条下游链饿死。
// 所有引用处必须使用别名 n 指向 exploration_nodes。
const intentClaimableSQL = `(
  COALESCE(n.payload->>'depends_on_mode', 'advisory') <> 'strict'
  OR NOT EXISTS (
    SELECT 1 FROM exploration_edges e
    JOIN exploration_nodes prerequisite
      ON prerequisite.id=e.dst_id AND prerequisite.exploration_id=e.exploration_id
    WHERE e.exploration_id=n.exploration_id AND e.src_id=n.id AND e.rel='depends_on'
      AND prerequisite.state IN ('open','running','paused','waiting')
  )
)`

// IntentDispatch 是一次队列快照：Open/Running/Paused 是状态计数，Claimable 是按当前依赖语义
// 真正能派给 worker 的 open 数，Blocked 是 open 中因 strict 活跃前置领不了的数。
type IntentDispatch struct {
	Open      int
	Running   int
	Paused    int
	Waiting   int // 休眠等前置（HoloCell 孢子）：不可领、不占槽位，唤醒后转 open
	Claimable int
	Blocked   int
	// 平台按指纹自动创建的 playbook_validation 是独立辅助队列：它不占用
	// Planner 的自主探索 hard/soft cap，也不能因为队列里只有它可领就跳过首轮规划
	// 或阻塞 deferred unpark。以下字段把总计数拆成探索/自动验证两部分。
	ValidationRunning   int
	ValidationClaimable int
	ValidationOpen      int
	ExploreRunning      int
	ExploreClaimable    int
	ExploreOpen         int
}

// ExploreWorkCounts 返回普通自主探索意图的 running/claimable 计数。对只填了
// 总计数的零值构造（旧测试/外部快照）退化为总数，不把无验证场景误判成空闲。
func (d IntentDispatch) ExploreWorkCounts() (running, claimable int) {
	if d.ValidationRunning == 0 && d.ValidationClaimable == 0 {
		return d.Running, d.Claimable
	}
	return d.ExploreRunning, d.ExploreClaimable
}

// IntentDispatchSnapshot 用一条聚合查询给出队列快照，供首轮 kick、goalless 分支和态势
// 计数使用，避免 open/running/claimable 分开查时互相漂移。
func (s *ExplorationStore) IntentDispatchSnapshot() (IntentDispatch, error) {
	var out IntentDispatch
	err := s.db.QueryRow(`SELECT
  COUNT(*) FILTER (WHERE n.state='open'),
  COUNT(*) FILTER (WHERE n.state='open' AND COALESCE(n.payload->>'intent_kind','')=$2),
  COUNT(*) FILTER (WHERE n.state='running'),
  COUNT(*) FILTER (WHERE n.state='paused'),
  COUNT(*) FILTER (WHERE n.state='waiting'),
  COUNT(*) FILTER (WHERE n.state='open' AND `+intentClaimableSQL+`),
  COUNT(*) FILTER (WHERE n.state='running' AND COALESCE(n.payload->>'intent_kind','')=$2),
  COUNT(*) FILTER (WHERE n.state='open' AND `+intentClaimableSQL+` AND COALESCE(n.payload->>'intent_kind','')=$2)
FROM exploration_nodes n
WHERE n.exploration_id=$1 AND n.kind='intent'`, s.expID, IntentKindPlaybookValidation).Scan(
		&out.Open, &out.ValidationOpen, &out.Running, &out.Paused, &out.Waiting, &out.Claimable,
		&out.ValidationRunning, &out.ValidationClaimable)
	if err != nil {
		return out, err
	}
	out.ExploreRunning = out.Running - out.ValidationRunning
	if out.ExploreRunning < 0 {
		out.ExploreRunning = 0
	}
	out.ExploreClaimable = out.Claimable - out.ValidationClaimable
	if out.ExploreClaimable < 0 {
		out.ExploreClaimable = 0
	}
	out.ExploreOpen = out.Open - out.ValidationOpen
	if out.ExploreOpen < 0 {
		out.ExploreOpen = 0
	}
	out.Blocked = out.Open - out.Claimable
	if out.Blocked < 0 {
		out.Blocked = 0
	}
	return out, nil
}

// IntentBlocker is one live prerequisite holding an open intent back.
type IntentBlocker struct {
	ID    int64  `json:"id"`
	State string `json:"state"`
}

// BlockedOpenIntent is the compact explanation the UI/planner needs for a
// strict dependency that is waiting on a live prerequisite. It is read-only;
// scheduling still follows FrontierForSlot.
type BlockedOpenIntent struct {
	IntentID  int64           `json:"intent_id"`
	Summary   string          `json:"summary"`
	Mode      string          `json:"mode,omitempty"`
	DependsOn []int64         `json:"depends_on,omitempty"`
	Blockers  []IntentBlocker `json:"blockers,omitempty"`
}

// ListBlockedOpenIntents returns up to limit open strict intents whose
// prerequisites are still open/running/paused, with the blocker states. This
// makes the "open but not claimable" state visible instead of leaving it only
// as a difference between two counters.
func (s *ExplorationStore) ListBlockedOpenIntents(limit int) ([]BlockedOpenIntent, error) {
	if limit <= 0 {
		limit = 10
	}
	if limit > 100 {
		limit = 100
	}
	rows, err := s.db.Query(`WITH blocked AS (
  SELECT n.id, n.payload
  FROM exploration_nodes n
  WHERE n.exploration_id=$1 AND n.kind='intent' AND n.state='open'
    AND COALESCE(n.payload->>'depends_on_mode','advisory')='strict'
    AND EXISTS (
      SELECT 1 FROM exploration_edges e
      JOIN exploration_nodes d ON d.id=e.dst_id AND d.exploration_id=e.exploration_id
      WHERE e.exploration_id=n.exploration_id AND e.src_id=n.id AND e.rel='depends_on'
        AND d.state IN ('open','running','paused','waiting')
    )
  ORDER BY n.priority DESC, n.id ASC
  LIMIT $2
)
SELECT b.id, b.payload, d.id, d.state
FROM blocked b
JOIN exploration_edges e
  ON e.exploration_id=$1 AND e.src_id=b.id AND e.rel='depends_on'
JOIN exploration_nodes d
  ON d.id=e.dst_id AND d.exploration_id=e.exploration_id
WHERE d.state IN ('open','running','paused','waiting')
ORDER BY b.id, d.id`, s.expID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byID := map[int64]*BlockedOpenIntent{}
	order := make([]int64, 0, limit)
	for rows.Next() {
		var id int64
		var payload []byte
		var blockerID int64
		var blockerState string
		if err := rows.Scan(&id, &payload, &blockerID, &blockerState); err != nil {
			return nil, err
		}
		item := byID[id]
		if item == nil {
			var p struct {
				Summary   string  `json:"summary"`
				Mode      string  `json:"depends_on_mode"`
				DependsOn []int64 `json:"depends_on"`
			}
			_ = json.Unmarshal(payload, &p)
			item = &BlockedOpenIntent{
				IntentID: id, Summary: p.Summary, Mode: p.Mode, DependsOn: p.DependsOn,
			}
			byID[id] = item
			order = append(order, id)
		}
		item.Blockers = append(item.Blockers, IntentBlocker{ID: blockerID, State: blockerState})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]BlockedOpenIntent, 0, len(order))
	for _, id := range order {
		out = append(out, *byID[id])
	}
	return out, nil
}

// BlockedIntentSignature returns a stable fingerprint of open intents that are
// currently blocked by a live strict prerequisite. The watchdog compares signatures so
// a persistent strict cycle/paused prerequisite wakes the planner once, not every
// 30 seconds. An empty signature means no open intent has a live strict prerequisite.
func (s *ExplorationStore) BlockedIntentSignature() (string, error) {
	rows, err := s.db.Query(`SELECT n.id,
  COALESCE(string_agg(d.id::text || ':' || d.state, ',' ORDER BY d.id), '')
FROM exploration_nodes n
JOIN exploration_edges e
  ON e.exploration_id=n.exploration_id AND e.src_id=n.id AND e.rel='depends_on'
JOIN exploration_nodes d
  ON d.id=e.dst_id AND d.exploration_id=e.exploration_id
WHERE n.exploration_id=$1 AND n.kind='intent' AND n.state='open'
  AND COALESCE(n.payload->>'depends_on_mode','advisory')='strict'
  AND d.state IN ('open','running','paused','waiting')
GROUP BY n.id
ORDER BY n.id`, s.expID)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var b strings.Builder
	for rows.Next() {
		var id int64
		var deps string
		if err := rows.Scan(&id, &deps); err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "%d=%s;", id, deps)
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	return b.String(), nil
}

// HasDispatchableIntent reports whether a worker has anything it can do right now:
// a running intent counts as work in progress, and an open intent that passes the
// claimable predicate is immediately dispatchable. This is deliberately stricter
// than HasActiveIntent: "open but strict-blocked" is not work, and must not suppress
// the first planner round (or the goalless watchdog).
func (s *ExplorationStore) HasDispatchableIntent() (bool, error) {
	d, err := s.IntentDispatchSnapshot()
	if err != nil {
		return false, err
	}
	return d.Running > 0 || d.Claimable > 0, nil
}

// DependencyActiveSources returns the source intent ids whose depends_on prerequisite
// is still live (open/running/paused). Only used for advisory soft ordering:
// a candidate with a live prerequisite is still claimable, just later in the queue.
func (s *ExplorationStore) DependencyActiveSources(sourceIDs []int64) (map[int64]bool, error) {
	out := map[int64]bool{}
	if len(sourceIDs) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(`SELECT DISTINCT e.src_id
FROM exploration_edges e
JOIN exploration_nodes p ON p.id=e.dst_id AND p.exploration_id=e.exploration_id
WHERE e.exploration_id=$1 AND e.rel='depends_on' AND e.src_id = ANY($2)
  AND p.state IN ('open','running','paused','waiting')`, s.expID, sourceIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// CountClaimableIntents 数"现在就能被 worker 领走"的意图：与 Frontier 同一谓词。
// advisory 下等于所有 open；strict 下只排除前置仍活跃的意图。
//
// 与 CountOpenIntents 的区别是队列背压要用的：strict 被挡的步骤不消耗 worker，
// 拿它们占额度会在 worker 全空闲时反而拒新活。
// IntentStateCountsFor batches CountIntentStates for many explorations (the
// metrics page lists every task). One GROUP BY replaces one query per task.
func (d *DB) IntentStateCountsFor(explorationIDs []int64) (map[int64]map[string]int, error) {
	return d.IntentStateCountsForContext(context.Background(), explorationIDs)
}

func (d *DB) IntentStateCountsForContext(ctx context.Context, explorationIDs []int64) (map[int64]map[string]int, error) {
	out := map[int64]map[string]int{}
	if len(explorationIDs) == 0 {
		return out, nil
	}
	rows, err := d.QueryContext(ctx, `SELECT exploration_id, state, COUNT(*)
FROM exploration_nodes
WHERE kind='intent' AND exploration_id = ANY($1)
GROUP BY exploration_id, state`, explorationIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var explorationID int64
		var state string
		var n int
		if err := rows.Scan(&explorationID, &state, &n); err != nil {
			return nil, err
		}
		if out[explorationID] == nil {
			out[explorationID] = map[string]int{}
		}
		out[explorationID][state] = n
	}
	return out, rows.Err()
}

// ClaimableIntentCountsFor batches the claimable-intent count with the same
// dependency predicate as CountClaimableIntents.
func (d *DB) ClaimableIntentCountsFor(explorationIDs []int64) (map[int64]int, error) {
	return d.ClaimableIntentCountsForContext(context.Background(), explorationIDs)
}

func (d *DB) ClaimableIntentCountsForContext(ctx context.Context, explorationIDs []int64) (map[int64]int, error) {
	out := map[int64]int{}
	if len(explorationIDs) == 0 {
		return out, nil
	}
	rows, err := d.QueryContext(ctx, `SELECT n.exploration_id, COUNT(*)
FROM exploration_nodes n
WHERE n.exploration_id = ANY($1) AND n.kind='intent' AND n.state='open'
  AND `+intentClaimableSQL+`
GROUP BY n.exploration_id`, explorationIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var explorationID int64
		var n int
		if err := rows.Scan(&explorationID, &n); err != nil {
			return nil, err
		}
		out[explorationID] = n
	}
	return out, rows.Err()
}

func (s *ExplorationStore) CountClaimableIntents() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM exploration_nodes n
WHERE n.exploration_id=$1 AND n.kind='intent' AND n.state='open'
  AND `+intentClaimableSQL, s.expID).Scan(&n)
	return n, err
}

// CountByKind counts this exploration's nodes of one kind. graph_overview 的
// findings_total / facts 用它：ListByKind 有行数上限，取 len() 会在任务超过上限后
// 把「截断的窗口大小」当成总数报出去，而 findings_total 是目标判定的依据。
func (s *ExplorationStore) CountByKind(kind string) (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM exploration_nodes
WHERE exploration_id=$1 AND kind=$2`, s.expID, kind).Scan(&n)
	return n, err
}

// CountByKindExcludingState counts one kind while omitting a state. The
// graph_overview intent total uses it to keep planner-dropped (state='deleted')
// intents out of the “active exploration” count; the nodes themselves stay for
// lineage and audit.
func (s *ExplorationStore) CountByKindExcludingState(kind, state string) (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM exploration_nodes
WHERE exploration_id=$1 AND kind=$2 AND state<>$3`, s.expID, kind, state).Scan(&n)
	return n, err
}

// GetNode returns one node of this exploration by id (nil, nil if not found).
func (s *ExplorationStore) GetNode(id int64) (*Node, error) {
	n, err := scanNode(s.db.QueryRow(`SELECT `+nodeCols+` FROM exploration_nodes WHERE id=$1 AND exploration_id=$2`, id, s.expID))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return n, err
}

// Nodes lists all nodes (for graph viz).
func (s *ExplorationStore) Nodes(limit int) ([]*Node, error) {
	if limit <= 0 {
		limit = 2000
	}
	rows, err := s.db.Query(`SELECT `+nodeCols+` FROM exploration_nodes WHERE exploration_id=$1 ORDER BY id LIMIT $2`, s.expID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanNodes(rows)
}

// NodesNewest returns up to limit newest nodes (ordered ascending by id for
// deterministic graph layout) along with the real total node count so graph UI
// endpoints do not silently drop newest discoveries when graphs grow large.
func (s *ExplorationStore) NodesNewest(limit int) ([]*Node, int64, error) {
	if limit <= 0 {
		limit = 2000
	}
	var total int64
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM exploration_nodes WHERE exploration_id=$1`, s.expID).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.db.Query(`SELECT `+nodeCols+` FROM exploration_nodes WHERE exploration_id=$1 ORDER BY id DESC LIMIT $2`, s.expID, limit)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	nodes, err := scanNodes(rows)
	if err != nil {
		return nil, 0, err
	}
	for i, j := 0, len(nodes)-1; i < j; i, j = i+1, j-1 {
		nodes[i], nodes[j] = nodes[j], nodes[i]
	}
	return nodes, total, nil
}

// NodeFilter narrows a NodesPage query. Empty fields include every value.
type NodeFilter struct {
	Kinds  []string // exploration_nodes.kind
	States []string // exploration_nodes.state
	Query  string   // case-insensitive substring over payload text / origin
	Asc    bool     // true = oldest first (replay); default newest first (broadcast)
	// OnlyConfirmedFindings 把 finding 节点限制为「已确认存在」的漏洞：
	// findings.status ∈ confirmed/resolved/fixed/risk_accepted。report_finding
	// 默认写 pending，节点 state 却是 confirmed，所以必须查 findings 行，不能
	// 只看节点 state。播报板/探索链路用它挡住未确认候选和已排除项。
	OnlyConfirmedFindings bool
}

// NodesPage returns one 1-based page of this exploration's nodes plus the total
// matching count. The 播报板 reads the graph as a time series, so it pages in SQL
// rather than pulling the whole graph like Nodes does. Ordering is by id, which
// is BIGSERIAL and therefore creation order — stable when several nodes share a
// created_at second.
func (s *ExplorationStore) NodesPage(f NodeFilter, page, size int) ([]*Node, int, error) {
	if page < 1 {
		page = 1
	}
	if size <= 0 {
		size = 20
	}
	if size > 200 {
		size = 200
	}
	offset := (page - 1) * size

	conds := []string{"exploration_id=$1"}
	args := []any{s.expID}
	addIn := func(column string, values []string) {
		if len(values) == 0 {
			return
		}
		marks := make([]string, 0, len(values))
		for _, v := range values {
			args = append(args, v)
			marks = append(marks, "$"+fmt.Sprint(len(args)))
		}
		conds = append(conds, column+" IN ("+strings.Join(marks, ",")+")")
	}
	addIn("kind", f.Kinds)
	addIn("state", f.States)
	if f.OnlyConfirmedFindings {
		conds = append(conds, `(exploration_nodes.kind <> 'finding' OR COALESCE((SELECT f.status FROM findings f WHERE f.node_id=exploration_nodes.id ORDER BY f.id DESC LIMIT 1), 'pending') IN (`+FindingConfirmedForDisplaySQL+`))`)
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		args = append(args, "%"+q+"%")
		mark := "$" + fmt.Sprint(len(args))
		ors := []string{"payload::text ILIKE " + mark, "COALESCE(origin,'') ILIKE " + mark}
		// 纯数字(或 UI 里带 # 前缀的形式,如「#41」)当作节点 id 精确匹配,方便直接定位某个节点。
		if idStr := strings.TrimPrefix(q, "#"); idStr != "" {
			if id, err := strconv.ParseInt(idStr, 10, 64); err == nil {
				args = append(args, id)
				ors = append(ors, "id = $"+fmt.Sprint(len(args)))
			}
		}
		conds = append(conds, "("+strings.Join(ors, " OR ")+")")
	}
	where := " WHERE " + strings.Join(conds, " AND ")

	var total int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM exploration_nodes`+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	order := "DESC"
	if f.Asc {
		order = "ASC"
	}
	args = append(args, size, offset)
	rows, err := s.db.Query(`SELECT `+nodeCols+` FROM exploration_nodes`+where+
		` ORDER BY id `+order+
		` LIMIT $`+fmt.Sprint(len(args)-1)+` OFFSET $`+fmt.Sprint(len(args)), args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	nodes, err := scanNodes(rows)
	if err != nil {
		return nil, 0, err
	}
	if err := s.PopulateFindingStatuses(nodes); err != nil {
		return nil, 0, err
	}
	return nodes, total, nil
}

// NodesByIDs loads the given nodes of this exploration in id order. Used to
// resolve the neighbours of a 播报板 page without fetching the whole graph.
func (s *ExplorationStore) NodesByIDs(ids []int64) ([]*Node, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	args := make([]any, 0, len(ids)+1)
	args = append(args, s.expID)
	marks := make([]string, 0, len(ids))
	for _, id := range ids {
		args = append(args, id)
		marks = append(marks, "$"+fmt.Sprint(len(args)))
	}
	rows, err := s.db.Query(`SELECT `+nodeCols+` FROM exploration_nodes
WHERE exploration_id=$1 AND id IN (`+strings.Join(marks, ",")+`) ORDER BY id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	nodes, err := scanNodes(rows)
	if err != nil {
		return nil, err
	}
	if err := s.PopulateFindingStatuses(nodes); err != nil {
		return nil, err
	}
	return nodes, nil
}

// EdgesTouching returns every edge with one end among ids — the 播报板 uses it to
// spell out where a node came from and what it produced.
func (s *ExplorationStore) EdgesTouching(ids []int64) ([]Edge, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	args := make([]any, 0, len(ids)+1)
	args = append(args, s.expID)
	marks := make([]string, 0, len(ids))
	for _, id := range ids {
		args = append(args, id)
		marks = append(marks, "$"+fmt.Sprint(len(args)))
	}
	list := strings.Join(marks, ",")
	rows, err := s.db.Query(`SELECT src_id, rel, dst_id, COALESCE(attrs,'{}'::jsonb) FROM exploration_edges
WHERE exploration_id=$1 AND (src_id IN (`+list+`) OR dst_id IN (`+list+`))`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Edge
	for rows.Next() {
		var e Edge
		var attrs []byte
		if err := rows.Scan(&e.From, &e.Rel, &e.To, &attrs); err != nil {
			return nil, err
		}
		e.Attrs = json.RawMessage(attrs)
		out = append(out, e)
	}
	return out, rows.Err()
}

// Edge is one row from exploration_edges.
type Edge struct {
	From int64
	Rel  string
	To   int64
	// Attrs 是边上的附加语义（AD 的 can 边放 {"rights":[...]}）。其余关系的边是空对象，
	// 读方按「没有就是没有」处理，不必区分 nil / {}。
	Attrs json.RawMessage
}

// EdgeRights 读出一条 can 边的权限名列表（attrs.rights）。空/畸形一律当作没有——
// 标注是附加信息，不该阻断任何读取路径（同 NodeTechniques）。
func EdgeRights(e Edge) []string {
	if len(e.Attrs) == 0 {
		return nil
	}
	var a struct {
		Rights []string `json:"rights"`
	}
	_ = json.Unmarshal(e.Attrs, &a)
	return a.Rights
}

// Edges lists exploration edges (for graph viz).
func (s *ExplorationStore) Edges(limit int) ([]Edge, error) {
	if limit <= 0 {
		limit = 5000
	}
	rows, err := s.db.Query(`SELECT src_id, rel, dst_id, COALESCE(attrs,'{}'::jsonb) FROM exploration_edges WHERE exploration_id=$1 ORDER BY src_id, rel, dst_id LIMIT $2`, s.expID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Edge
	for rows.Next() {
		var e Edge
		var attrs []byte
		if err := rows.Scan(&e.From, &e.Rel, &e.To, &attrs); err != nil {
			return nil, err
		}
		e.Attrs = json.RawMessage(attrs)
		out = append(out, e)
	}
	return out, rows.Err()
}

// DerivedChildrenForNodes maps each source node id in srcIDs to child node ids
// via RelDerivedFrom/RelSpawns without loading the full edge table.
func (s *ExplorationStore) DerivedChildrenForNodes(srcIDs []int64) (map[int64][]int64, error) {
	out := map[int64][]int64{}
	if len(srcIDs) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(`SELECT src_id, dst_id FROM exploration_edges
WHERE exploration_id=$1 AND src_id=ANY($2::bigint[]) AND rel IN ('derived_from','spawns')`, s.expID, srcIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var src, dst int64
		if err := rows.Scan(&src, &dst); err != nil {
			return nil, err
		}
		out[src] = append(out[src], dst)
	}
	return out, rows.Err()
}

// FactProducersForNodes maps each target node id in dstIDs to the producing
// intent id via RelYields.
func (s *ExplorationStore) FactProducersForNodes(dstIDs []int64) (map[int64]int64, error) {
	out := map[int64]int64{}
	if len(dstIDs) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(`SELECT dst_id, src_id FROM exploration_edges
WHERE exploration_id=$1 AND dst_id=ANY($2::bigint[]) AND rel='yields'`, s.expID, dstIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var dst, src int64
		if err := rows.Scan(&dst, &src); err != nil {
			return nil, err
		}
		out[dst] = src
	}
	return out, rows.Err()
}

// LootUsedMap reports which active loot IDs already have a RelUses edge from a
// consuming intent state, without loading all task intents and 5000 edges.
func (s *ExplorationStore) LootUsedMap(lootIDs []int64) (map[int64]bool, error) {
	out := map[int64]bool{}
	if len(lootIDs) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(`SELECT e.dst_id, u.state
FROM exploration_edges e
JOIN exploration_nodes u ON u.id=e.src_id AND u.exploration_id=e.exploration_id
WHERE e.exploration_id=$1 AND e.dst_id=ANY($2::bigint[]) AND e.rel='uses'`, s.expID, lootIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var state string
		if err := rows.Scan(&id, &state); err != nil {
			return nil, err
		}
		if LootConsumingIntentState(state) {
			out[id] = true
		}
	}
	return out, rows.Err()
}

// EdgesForNodes returns edges whose endpoints both belong to nodeIDs, keeping
// capped graph views free of dangling links.
func (s *ExplorationStore) EdgesForNodes(nodeIDs []int64, limit int) ([]Edge, error) {
	if len(nodeIDs) == 0 {
		return nil, nil
	}
	if limit <= 0 {
		limit = 5000
	}
	rows, err := s.db.Query(`SELECT src_id, rel, dst_id, COALESCE(attrs,'{}'::jsonb)
FROM exploration_edges
WHERE exploration_id=$1 AND src_id=ANY($2::bigint[]) AND dst_id=ANY($2::bigint[])
ORDER BY src_id, rel, dst_id LIMIT $3`, s.expID, nodeIDs, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Edge
	for rows.Next() {
		var e Edge
		var attrs []byte
		if err := rows.Scan(&e.From, &e.Rel, &e.To, &attrs); err != nil {
			return nil, err
		}
		e.Attrs = json.RawMessage(attrs)
		out = append(out, e)
	}
	return out, rows.Err()
}

// FactsYielded returns the ids of fact nodes an intent produced (intent --yields-->
// fact), oldest first. Used to spell out the round's incremental facts to the planner
// alongside the finished worker's output. Best-effort: returns nil for an intent with
// no facts (or a missing one).
func (s *ExplorationStore) FactsYielded(intentID int64) ([]int64, error) {
	rows, err := s.db.Query(`SELECT n.id
		FROM exploration_edges e
		JOIN exploration_nodes n ON n.id=e.dst_id AND n.exploration_id=e.exploration_id
		WHERE e.exploration_id=$1 AND e.src_id=$2 AND e.rel=$3 AND n.kind=$4
		ORDER BY n.id`, s.expID, intentID, RelYields, KindFact)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// FindingLineage returns the sub-DAG that leads FROM the exploration root TO the
// given node: the node itself plus all its ancestors (nodes reverse-reachable by
// following edges backward), and every edge whose both endpoints are in that set.
// Used to render "how this finding was reached" — origin → … → finding. Returns
// empty (not error) for a nonexistent node.
func (s *ExplorationStore) FindingLineage(nodeID int64) ([]*Node, []Edge, error) {
	// anc = the node + everything that can reach it via edges (walk src<-dst).
	nodeRows, err := s.db.Query(`
WITH RECURSIVE anc(id) AS (
    SELECT $2::bigint
  UNION
    SELECT e.src_id
    FROM exploration_edges e
    JOIN anc ON e.dst_id = anc.id
    WHERE e.exploration_id = $1
)
SELECT `+nodeCols+`
FROM exploration_nodes
WHERE exploration_id = $1 AND id IN (SELECT id FROM anc)
ORDER BY id`, s.expID, nodeID)
	if err != nil {
		return nil, nil, err
	}
	nodes, err := scanNodes(nodeRows)
	if err != nil {
		return nil, nil, err
	}
	if len(nodes) == 0 {
		return nil, nil, nil
	}
	// edges among the ancestor set only (the lineage's internal relations).
	edgeRows, err := s.db.Query(`
WITH RECURSIVE anc(id) AS (
    SELECT $2::bigint
  UNION
    SELECT e.src_id
    FROM exploration_edges e
    JOIN anc ON e.dst_id = anc.id
    WHERE e.exploration_id = $1
)
SELECT src_id, rel, dst_id
FROM exploration_edges
WHERE exploration_id = $1
  AND src_id IN (SELECT id FROM anc)
  AND dst_id IN (SELECT id FROM anc)`, s.expID, nodeID)
	if err != nil {
		return nil, nil, err
	}
	defer edgeRows.Close()
	var edges []Edge
	for edgeRows.Next() {
		var e Edge
		if err := edgeRows.Scan(&e.From, &e.Rel, &e.To); err != nil {
			return nil, nil, err
		}
		edges = append(edges, e)
	}
	return nodes, edges, edgeRows.Err()
}

// FindingIntents maps each finding id to the intent that produced it (the
// intent --yields--> finding edge; report_finding links it). Findings with no
// producing intent are absent. Precise (JOIN, no edge-scan limit).
func (s *ExplorationStore) FindingIntents() (map[int64]int64, error) {
	rows, err := s.db.Query(`SELECT e.dst_id, e.src_id
FROM exploration_edges e
JOIN exploration_nodes n ON n.id = e.dst_id AND n.exploration_id = e.exploration_id
WHERE e.exploration_id=$1 AND e.rel=$2 AND n.kind='finding'`, s.expID, RelYields)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int64{}
	for rows.Next() {
		var findingID, intentID int64
		if err := rows.Scan(&findingID, &intentID); err != nil {
			return nil, err
		}
		out[findingID] = intentID
	}
	return out, rows.Err()
}

// FindingIntentsTerminal is the inherited-history variant: it returns finding
// lineage only when the producing intent has reached an immutable terminal
// state. This keeps a source task's live worker topology private.
func (s *ExplorationStore) FindingIntentsTerminal() (map[int64]int64, error) {
	rows, err := s.db.Query(`SELECT e.dst_id, e.src_id
	FROM exploration_edges e
	JOIN exploration_nodes finding ON finding.id=e.dst_id AND finding.exploration_id=e.exploration_id
	JOIN exploration_nodes intent ON intent.id=e.src_id AND intent.exploration_id=e.exploration_id
	WHERE e.exploration_id=$1 AND e.rel=$2 AND finding.kind='finding'
	  AND intent.kind='intent' AND intent.state IN `+IntentTerminalStatesSQL+``, s.expID, RelYields)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int64{}
	for rows.Next() {
		var findingID, intentID int64
		if err := rows.Scan(&findingID, &intentID); err != nil {
			return nil, err
		}
		out[findingID] = intentID
	}
	return out, rows.Err()
}

// RouteStat is one route bucket over the complete intent graph (not the bounded
// display window). route/open/running/done counts drive the planner's route
// diversity view.
type RouteStat struct {
	Route   string
	Intents int
	Open    int
	Running int
	Done    int
}

// CVEIntentDistribution summarizes how many intents in the exploration focus on
// known CVE / component-advisory checks vs. target-native behavioral testing.
type CVEIntentDistribution struct {
	Total           int
	Live            int
	CVETotal        int
	CVELive         int
	CVERunning      int
	CVEClaimable    int
	NonCVELive      int
	NonCVERunning   int
	NonCVEClaimable int
}

const (
	// cveIntentRegexGo uses Go RE2 word boundaries (\b).
	cveIntentRegexGo = `(?i)(^cve[-_:/ ]|\bcve-\d{4}-\d+|\b(cnvd|cnnvd)-\d{4}-\d+|\bghsa-[0-9a-z-]{8,}|\blookup_cves\b|\bcve_exploit\b|\b(1|n)-?day\b|\b(cosmicsting|sessionreaper|stylesmuggler|polyshell|prestashield)\b|known[-_ ]?cve|cms[-_ ]?cve|cve\s*(检索|清单|收敛|核验|匹配|扫描|验证)|检索\s*cve|往年\s*cve|精确\s*cve|版本钉死|钉死.*版本|已知漏洞|已知\s*cve|历史\s*(cve|漏洞|上传/遍历漏洞)|公开\s*(cve|漏洞|poc|exp)|组件\s*cve|版本\s*(cve|已知漏洞)|nuclei.*(cve|模板|template))`
	// cveIntentRegexPG uses PostgreSQL ARE word boundaries (\y); in PostgreSQL
	// regex syntax \b matches backspace (0x08), NOT a word boundary.
	cveIntentRegexPG = `(?i)(^cve[-_:/ ]|\ycve-\d{4}-\d+|\y(cnvd|cnnvd)-\d{4}-\d+|\yghsa-[0-9a-z-]{8,}|\ylookup_cves\y|\ycve_exploit\y|\y(1|n)-?day\y|\y(cosmicsting|sessionreaper|stylesmuggler|polyshell|prestashield)\y|known[-_ ]?cve|cms[-_ ]?cve|cve\s*(检索|清单|收敛|核验|匹配|扫描|验证)|检索\s*cve|往年\s*cve|精确\s*cve|版本钉死|钉死.*版本|已知漏洞|已知\s*cve|历史\s*(cve|漏洞|上传/遍历漏洞)|公开\s*(cve|漏洞|poc|exp)|组件\s*cve|版本\s*(cve|已知漏洞)|nuclei.*(cve|模板|template))`
)

var knownCVEIntentRe = regexp.MustCompile(cveIntentRegexGo)

// IsKnownCVEText reports whether an intent's route/mechanism/summary describes
// a known-CVE / historical public component-advisory verification task rather
// than target-native behavioral testing (custom routes, authz/IDOR, business
// logic, companion services, misconfigurations).
func IsKnownCVEText(route, mechanism, summary string) bool {
	return knownCVEIntentRe.MatchString(route) ||
		knownCVEIntentRe.MatchString(mechanism) ||
		knownCVEIntentRe.MatchString(summary)
}

// IntentIsKnownCVE reports whether a non-validation intent node is primarily a
// known-CVE / historical component-advisory verification intent.
func IntentIsKnownCVE(n *Node) bool {
	if n == nil || len(n.Payload) == 0 || IntentIsPlaybookValidation(n) {
		return false
	}
	var p struct {
		Route     string `json:"route"`
		Mechanism string `json:"mechanism"`
		Summary   string `json:"summary"`
		Contract  struct {
			Route     string `json:"route"`
			Mechanism string `json:"mechanism"`
		} `json:"contract"`
	}
	if json.Unmarshal(n.Payload, &p) != nil {
		return false
	}
	route := strings.TrimSpace(p.Route)
	if route == "" {
		route = strings.TrimSpace(p.Contract.Route)
	}
	mech := strings.TrimSpace(p.Mechanism)
	if mech == "" {
		mech = strings.TrimSpace(p.Contract.Mechanism)
	}
	return IsKnownCVEText(route, mech, p.Summary)
}

// CVEIntentStats counts total/live/running/claimable CVE-focused intents vs.
// non-CVE intents in one indexed pass so both the scheduler and Planner budget
// diagnostics can prevent exact-version CMS CVE tunneling.
func (s *ExplorationStore) CVEIntentStats() (CVEIntentDistribution, error) {
	var out CVEIntentDistribution
	if s == nil || s.db == nil {
		return out, nil
	}
	err := s.db.QueryRow(`WITH intents AS (
  SELECT n.state,
         (n.state='open' AND `+intentClaimableSQL+`) AS is_claimable,
         (
           COALESCE(NULLIF(n.payload->>'route',''), NULLIF(n.payload->'contract'->>'route',''), '') ~ $2
           OR COALESCE(NULLIF(n.payload->>'mechanism',''), NULLIF(n.payload->'contract'->>'mechanism',''), '') ~ $2
           OR COALESCE(n.payload->>'summary','') ~ $2
         ) AS is_cve
  FROM exploration_nodes n
  WHERE n.exploration_id=$1
    AND n.kind='intent'
    AND n.state <> 'deleted'
    AND COALESCE(n.payload->>'intent_kind','') <> '`+IntentKindPlaybookValidation+`'
    AND COALESCE(n.payload->>'playbook_validation','') <> 'true'
)
SELECT COUNT(*)::int AS total,
       COUNT(*) FILTER (WHERE state IN ('open','running','paused'))::int AS live,
       COUNT(*) FILTER (WHERE is_cve)::int AS cve_total,
       COUNT(*) FILTER (WHERE is_cve AND state IN ('open','running','paused'))::int AS cve_live,
       COUNT(*) FILTER (WHERE is_cve AND state='running')::int AS cve_running,
       COUNT(*) FILTER (WHERE is_cve AND is_claimable)::int AS cve_claimable,
       COUNT(*) FILTER (WHERE NOT is_cve AND state IN ('open','running','paused'))::int AS non_cve_live,
       COUNT(*) FILTER (WHERE NOT is_cve AND state='running')::int AS non_cve_running,
       COUNT(*) FILTER (WHERE NOT is_cve AND is_claimable)::int AS non_cve_claimable
FROM intents`, s.expID, cveIntentRegexPG).Scan(
		&out.Total, &out.Live,
		&out.CVETotal, &out.CVELive, &out.CVERunning, &out.CVEClaimable,
		&out.NonCVELive, &out.NonCVERunning, &out.NonCVEClaimable,
	)
	return out, err
}

// RouteDistribution aggregates every non-deleted intent using the same route
// key as dispatch (including asset and parent fallbacks). Counts come from the
// full graph, even when open_intents/recent_done_intents are truncated.
func (s *ExplorationStore) RouteDistribution(limit int) ([]RouteStat, error) {
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	rows, err := s.db.Query(`WITH parents AS (
  SELECT dst_id, MIN(src_id) AS parent_id FROM exploration_edges
  WHERE exploration_id=$1 AND rel='derived_from' GROUP BY dst_id
)
SELECT `+intentRouteSQL+` AS route,
  COUNT(*) AS intents,
  COUNT(*) FILTER (WHERE n.state IN ('open','paused','waiting')) AS open,
  COUNT(*) FILTER (WHERE n.state='running') AS running,
  COUNT(*) FILTER (WHERE n.state NOT IN ('open','running','paused','waiting','deleted')) AS done
FROM exploration_nodes n LEFT JOIN parents p ON p.dst_id=n.id
WHERE n.exploration_id=$1 AND n.kind='intent' AND n.state<>'deleted'
GROUP BY route
ORDER BY intents DESC, route
LIMIT $2`, s.expID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]RouteStat, 0, limit)
	for rows.Next() {
		var r RouteStat
		if err := rows.Scan(&r.Route, &r.Intents, &r.Open, &r.Running, &r.Done); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// HasOpenGoal reports whether this exploration still has any goal in state 'open'.
// false ⇒ 所有目标已 met/abandoned（或本任务无目标）⇒ 进入 goalless（人工直投）分支：
// planner 停跑，任务是否结束改由 frontier 是否抽干决定。met 与 abandoned 都算"已了结"。
func (s *ExplorationStore) HasOpenGoal() (bool, error) {
	var exists bool
	err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM exploration_nodes
WHERE exploration_id=$1 AND kind='goal' AND state='open')`, s.expID).Scan(&exists)
	return exists, err
}

// OpenGoalIDs returns this exploration's open goal ids in ascending order. It
// is used for actionable add_intent errors ("choose one of ...").
func (s *ExplorationStore) OpenGoalIDs() ([]int64, error) {
	rows, err := s.db.Query(`SELECT id FROM exploration_nodes
WHERE exploration_id=$1 AND kind='goal' AND state='open' ORDER BY id`, s.expID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// CountIntentStates 按 state 统计本探索的意图数。页面上的「待领/执行中/被拦」用它的
// 精确值——意图列表接口有 300 行上限，用 len(列表筛选) 会把窗口长度当总数。
func (s *ExplorationStore) CountIntentStates() (map[string]int, error) {
	return s.CountKindStates(KindIntent)
}

// CountKindStates 按 state 统计某一类节点的数量（COUNT + GROUP BY，只读索引/窄行，
// 不读 payload）。任务页/指标页的精确计数都走它，避免为了数几个状态把全表 JSONB 拉出来。
func (s *ExplorationStore) CountKindStates(kind string) (map[string]int, error) {
	rows, err := s.db.Query(`SELECT state, COUNT(*) FROM exploration_nodes
WHERE exploration_id=$1 AND kind=$2 GROUP BY state`, s.expID, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var state string
		var n int
		if err := rows.Scan(&state, &n); err != nil {
			return nil, err
		}
		out[state] = n
	}
	return out, rows.Err()
}

// NodeDigest is a one-line view of a node (id/state/summary) for the P14 resident
// context index: one query, no payload replay, no edges.
type NodeDigest struct {
	ID      int64
	State   string
	Summary string
	// Attempts 是这条意图被领取过几次（payload.attempts）；其它 kind 恒为 0。
	Attempts int
}

// ListNodeDigests returns nodes of one kind, newest first, capped — optionally
// filtered to a set of states (empty = all states). Used to re-inject a compact
// graph index into every model request (see agent.DomainCompactor), so it must
// stay cheap: single table, single query.
func (s *ExplorationStore) ListNodeDigests(kind string, states []string, limit int) ([]NodeDigest, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.Query(`SELECT id, COALESCE(state,''), COALESCE(payload->>'summary',''),
       CASE WHEN COALESCE(payload->>'attempts','') ~ '^[0-9]{1,6}$'
            THEN (payload->>'attempts')::int ELSE 0 END
FROM exploration_nodes
WHERE exploration_id=$1 AND kind=$2 AND (COALESCE(array_length($3::text[],1),0)=0 OR state = ANY($3::text[]))
ORDER BY id DESC LIMIT $4`, s.expID, kind, states, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []NodeDigest{}
	for rows.Next() {
		var d NodeDigest
		if err := rows.Scan(&d.ID, &d.State, &d.Summary, &d.Attempts); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// Stats returns node counts grouped by kind (for dashboard).
func (s *ExplorationStore) Stats() (map[string]int, error) {
	rows, err := s.db.Query(`SELECT kind, count(*) FROM exploration_nodes WHERE exploration_id=$1 GROUP BY kind`, s.expID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var k string
		var c int
		if err := rows.Scan(&k, &c); err != nil {
			return nil, err
		}
		out[k] = c
	}
	return out, rows.Err()
}

// GoalCounts is the goal summary for one exploration.
type GoalCounts struct{ Total, Met int }

// FindingSeverityCounts breaks a task's findings down by severity for the task
// list (severity 白名单外/为空的记录不计入任一档)。
type FindingSeverityCounts struct{ Critical, High, Medium, Low int }

// TaskListMetrics contains the aggregates rendered in task lists.
type TaskListMetrics struct {
	Tokens         TokenUsage
	LastActivity   int64
	Goals          GoalCounts
	RunningIntents int                   // kind='intent' 且 state='running' 的条数，即运行中 Worker 数
	Findings       FindingSeverityCounts // findings 表里该任务的漏洞数（按严重度分档）
}

// TaskListMetricsAll returns list aggregates for every live task in one query.
// The lateral lookups use the per-exploration indexes instead of grouping the
// complete activity history on every poll.
func (d *DB) TaskListMetricsAll() (map[int64]TaskListMetrics, error) {
	rows, err := d.Query(`
		SELECT task.exploration_id,
		       COALESCE(token_metrics.input_tokens,0),
		       COALESCE(token_metrics.output_tokens,0),
		       COALESCE(token_metrics.cache_read_tokens,0),
		       COALESCE(token_metrics.cache_write_tokens,0),
		       COALESCE(latest_activity.created_at,0),
		       COALESCE(goal_metrics.total,0),
		       COALESCE(goal_metrics.met,0),
		       COALESCE(intent_metrics.running,0),
		       COALESCE(finding_metrics.critical,0),
		       COALESCE(finding_metrics.high,0),
		       COALESCE(finding_metrics.medium,0),
		       COALESCE(finding_metrics.low,0)
		FROM tasks task
		LEFT JOIN LATERAL (
			SELECT SUM(input_tokens) AS input_tokens,
			       SUM(output_tokens) AS output_tokens,
			       SUM(cache_read_tokens) AS cache_read_tokens,
			       SUM(cache_write_tokens) AS cache_write_tokens
			FROM activity
			WHERE exploration_id=task.exploration_id AND kind='result'
		) token_metrics ON true
		LEFT JOIN LATERAL (
			SELECT EXTRACT(EPOCH FROM created_at)::bigint AS created_at
			FROM activity
			WHERE exploration_id=task.exploration_id
			ORDER BY created_at DESC
			LIMIT 1
		) latest_activity ON true
		LEFT JOIN LATERAL (
			SELECT COUNT(*) AS total,
			       COUNT(*) FILTER (WHERE state='met') AS met
			FROM exploration_nodes
			WHERE exploration_id=task.exploration_id AND kind='goal'
		) goal_metrics ON true
		LEFT JOIN LATERAL (
			SELECT COUNT(*) AS running
			FROM exploration_nodes
			WHERE exploration_id=task.exploration_id AND kind='intent' AND state='running'
		) intent_metrics ON true
		LEFT JOIN LATERAL (
			SELECT COUNT(*) FILTER (WHERE severity='critical') AS critical,
			       COUNT(*) FILTER (WHERE severity='high')     AS high,
			       COUNT(*) FILTER (WHERE severity='medium')   AS medium,
			       COUNT(*) FILTER (WHERE severity='low')      AS low
			FROM findings
			WHERE task_id=task.id AND COALESCE(status,'pending') IN ('pending','confirmed')
		) finding_metrics ON true
		WHERE task.deleted_at IS NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]TaskListMetrics{}
	for rows.Next() {
		var explorationID int64
		var metrics TaskListMetrics
		if err := rows.Scan(
			&explorationID,
			&metrics.Tokens.InputTokens,
			&metrics.Tokens.OutputTokens,
			&metrics.Tokens.CacheReadTokens,
			&metrics.Tokens.CacheWriteTokens,
			&metrics.LastActivity,
			&metrics.Goals.Total,
			&metrics.Goals.Met,
			&metrics.RunningIntents,
			&metrics.Findings.Critical,
			&metrics.Findings.High,
			&metrics.Findings.Medium,
			&metrics.Findings.Low,
		); err != nil {
			return nil, err
		}
		out[explorationID] = metrics
	}
	return out, rows.Err()
}

// TaskListMetricsFor is TaskListMetricsAll restricted to a set of explorations.
// 任务列表改为服务端分页后，每页只需要当页任务的指标；全量 LATERAL 聚合在任务
// 多时是列表轮询里最贵的查询。
func (d *DB) TaskListMetricsFor(explorationIDs []int64) (map[int64]TaskListMetrics, error) {
	return d.TaskListMetricsForContext(context.Background(), explorationIDs)
}

func (d *DB) TaskListMetricsForContext(ctx context.Context, explorationIDs []int64) (map[int64]TaskListMetrics, error) {
	out := map[int64]TaskListMetrics{}
	if len(explorationIDs) == 0 {
		return out, nil
	}
	rows, err := d.QueryContext(ctx, `
		SELECT task.exploration_id,
		       COALESCE(token_metrics.input_tokens,0),
		       COALESCE(token_metrics.output_tokens,0),
		       COALESCE(token_metrics.cache_read_tokens,0),
		       COALESCE(token_metrics.cache_write_tokens,0),
		       COALESCE(latest_activity.created_at,0),
		       COALESCE(goal_metrics.total,0),
		       COALESCE(goal_metrics.met,0),
		       COALESCE(intent_metrics.running,0),
		       COALESCE(finding_metrics.critical,0),
		       COALESCE(finding_metrics.high,0),
		       COALESCE(finding_metrics.medium,0),
		       COALESCE(finding_metrics.low,0)
		FROM tasks task
		LEFT JOIN LATERAL (
			SELECT SUM(input_tokens) AS input_tokens,
			       SUM(output_tokens) AS output_tokens,
			       SUM(cache_read_tokens) AS cache_read_tokens,
			       SUM(cache_write_tokens) AS cache_write_tokens
			FROM activity
			WHERE exploration_id=task.exploration_id AND kind='result'
		) token_metrics ON true
		LEFT JOIN LATERAL (
			SELECT EXTRACT(EPOCH FROM created_at)::bigint AS created_at
			FROM activity
			WHERE exploration_id=task.exploration_id
			ORDER BY created_at DESC
			LIMIT 1
		) latest_activity ON true
		LEFT JOIN LATERAL (
			SELECT COUNT(*) AS total,
			       COUNT(*) FILTER (WHERE state='met') AS met
			FROM exploration_nodes
			WHERE exploration_id=task.exploration_id AND kind='goal'
		) goal_metrics ON true
		LEFT JOIN LATERAL (
			SELECT COUNT(*) AS running
			FROM exploration_nodes
			WHERE exploration_id=task.exploration_id AND kind='intent' AND state='running'
		) intent_metrics ON true
		LEFT JOIN LATERAL (
			SELECT COUNT(*) FILTER (WHERE severity='critical') AS critical,
			       COUNT(*) FILTER (WHERE severity='high')     AS high,
			       COUNT(*) FILTER (WHERE severity='medium')   AS medium,
			       COUNT(*) FILTER (WHERE severity='low')      AS low
			FROM findings
			WHERE task_id=task.id AND COALESCE(status,'pending') IN ('pending','confirmed')
		) finding_metrics ON true
		WHERE task.deleted_at IS NULL AND task.exploration_id = ANY($1)`, explorationIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var explorationID int64
		var metrics TaskListMetrics
		if err := rows.Scan(
			&explorationID,
			&metrics.Tokens.InputTokens,
			&metrics.Tokens.OutputTokens,
			&metrics.Tokens.CacheReadTokens,
			&metrics.Tokens.CacheWriteTokens,
			&metrics.LastActivity,
			&metrics.Goals.Total,
			&metrics.Goals.Met,
			&metrics.RunningIntents,
			&metrics.Findings.Critical,
			&metrics.Findings.High,
			&metrics.Findings.Medium,
			&metrics.Findings.Low,
		); err != nil {
			return nil, err
		}
		out[explorationID] = metrics
	}
	return out, rows.Err()
}

// GoalCountsAll returns goal totals (total / met) per exploration id, one query
// for all tasks — used by listTasks so the task list shows progress for every task.
func (d *DB) GoalCountsAll() (map[int64]GoalCounts, error) {
	rows, err := d.Query(`
		SELECT exploration_id,
		       COUNT(*) AS total,
		       COUNT(*) FILTER (WHERE state = 'met') AS met
		FROM exploration_nodes
		WHERE kind = 'goal'
		GROUP BY exploration_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]GoalCounts{}
	for rows.Next() {
		var eid int64
		var gc GoalCounts
		if err := rows.Scan(&eid, &gc.Total, &gc.Met); err != nil {
			return nil, err
		}
		out[eid] = gc
	}
	return out, rows.Err()
}

// TokenStatsByWorker sums token usage per worker for this exploration (from the
// kind='result' records that carry usage). Used by the per-agent token display.
func (s *ExplorationStore) TokenStatsByWorker() ([]TokenUsage, error) {
	rows, err := s.db.Query(`SELECT COALESCE(worker,''),
		COALESCE(SUM(input_tokens),0), COALESCE(SUM(output_tokens),0),
		COALESCE(SUM(cache_read_tokens),0), COALESCE(SUM(cache_write_tokens),0)
	FROM activity WHERE exploration_id=$1 AND kind='result'
	GROUP BY worker ORDER BY worker`, s.expID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TokenUsage{}
	for rows.Next() {
		var u TokenUsage
		if err := rows.Scan(&u.Worker, &u.InputTokens, &u.OutputTokens, &u.CacheReadTokens, &u.CacheWriteTokens); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// TokenStatsBySession aggregates every persisted completed run, independent of
// activity-history pagination. Main/planner use fixed keys; Worker executions use
// their intent node id, even when a different work#N process handled a retry.
func (s *ExplorationStore) TokenStatsBySession() ([]SessionTokenUsage, error) {
	rows, err := s.db.Query(`SELECT
		CASE
			WHEN COALESCE(a.worker,'')='mainagent' THEN 'main:' || COALESCE(a.main_seg,0)::text
			WHEN COALESCE(a.worker,'')='planner' THEN 'plan'
			WHEN a.slot_no IS NOT NULL THEN 'slot:' || a.slot_no::text
			WHEN n.id IS NOT NULL THEN 'intent:' || n.id::text
			ELSE ''
		END AS session_key,
		COALESCE(SUM(a.input_tokens),0), COALESCE(SUM(a.output_tokens),0),
		COALESCE(SUM(a.cache_read_tokens),0), COALESCE(SUM(a.cache_write_tokens),0)
	FROM activity a
	LEFT JOIN exploration_nodes n
	  ON n.id=a.node_id AND n.exploration_id=a.exploration_id AND n.kind='intent'
	WHERE a.exploration_id=$1 AND a.kind='result'
	  AND (COALESCE(a.worker,'') IN ('mainagent','planner') OR a.slot_no IS NOT NULL OR n.id IS NOT NULL)
	GROUP BY session_key
	ORDER BY session_key`, s.expID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SessionTokenUsage{}
	for rows.Next() {
		var u SessionTokenUsage
		if err := rows.Scan(&u.Session, &u.InputTokens, &u.OutputTokens, &u.CacheReadTokens, &u.CacheWriteTokens); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// AssetIDsForNode 返回节点在本探索内的资产锚点（自动痕迹记到 payload.asset_ids，
// 清理意图才能挂到具体资产）。节点不存在/无锚点时返回空。
func (s *ExplorationStore) AssetIDsForNode(nodeID int64) ([]int64, error) {
	if nodeID <= 0 {
		return nil, nil
	}
	rows, err := s.db.Query(`SELECT ea.asset_id FROM exploration_anchors ea
JOIN exploration_nodes n ON n.id=ea.node_id AND n.exploration_id=$2
WHERE ea.node_id=$1`, nodeID, s.expID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// AssetRef is a compact exploration node (intent/fact/finding) that references an
// asset via an anchor — for the coverage graph's node drawer.
type AssetRef struct {
	ID           int64  `json:"id"`
	Kind         string `json:"kind"`
	State        string `json:"state"`
	Summary      string `json:"summary"`
	SourceTaskID int64  `json:"source_task_id,omitempty"`
	Inherited    bool   `json:"inherited,omitempty"`
}

// AssetRefs returns the intents / facts / findings in THIS exploration anchored to
// the given asset id (newest first) — what this task tested / concluded about it.
func (s *ExplorationStore) AssetRefs(assetID int64) ([]AssetRef, error) {
	if assetID <= 0 {
		return []AssetRef{}, nil
	}
	rows, err := s.db.Query(`
SELECT en.id, en.kind, en.state, en.payload
FROM exploration_anchors ea
JOIN exploration_nodes en ON en.id = ea.node_id
WHERE ea.asset_id = $1 AND en.exploration_id = $2 AND en.kind IN ('intent','fact','finding')
ORDER BY en.id DESC`, assetID, s.expID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AssetRef{}
	for rows.Next() {
		var r AssetRef
		var payload []byte
		if err := rows.Scan(&r.ID, &r.Kind, &r.State, &payload); err != nil {
			return nil, err
		}
		var p map[string]any
		_ = json.Unmarshal(payload, &p)
		for _, k := range []string{"summary", "text"} {
			if v, ok := p[k].(string); ok && strings.TrimSpace(v) != "" {
				r.Summary = v
				break
			}
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
