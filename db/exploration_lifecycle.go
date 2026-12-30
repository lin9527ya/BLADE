package db

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

// IntentCleanup summarizes the blackboard records removed when a user cancels
// one worker intent. Global assets and traffic are deliberately not part of this
// operation; exploration anchors disappear only because their owning nodes do.
type IntentCleanup struct {
	Intents     int64 `json:"intents"`
	Facts       int64 `json:"facts"`
	Findings    int64 `json:"findings"`
	Footholds   int64 `json:"footholds"`
	Credentials int64 `json:"credentials"`
	Detections  int64 `json:"detections"`
	Artifacts   int64 `json:"artifacts"`
	Footprints  int64 `json:"footprints"`
	Activities  int64 `json:"activities"`
}

// SoftDeleteIntent 假删除一个待领/运行中/已暂停的意图:置 state='deleted' 并把用户填写的
// 删除原因记入 delete_reason 字段,保留意图节点及其全部产出/血缘(不再像旧实现那样在图上
// 另挂一条 fact)。返回删除前意图的 summary,供 planner 通知使用。副会话随删除态一并清理。
// 调用方须先停掉运行中的 worker,避免其后续写入。
func (s *ExplorationStore) SoftDeleteIntent(id int64, reason string) (string, []int64, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return "", nil, err
	}
	defer tx.Rollback()

	var state string
	var rawPayload []byte
	if err := tx.QueryRow(`SELECT state, payload FROM exploration_nodes
		WHERE id=$1 AND exploration_id=$2 AND kind='intent' FOR UPDATE`, id, s.expID).Scan(&state, &rawPayload); err != nil {
		if err == sql.ErrNoRows {
			return "", nil, fmt.Errorf("intent not found")
		}
		return "", nil, err
	}
	if state != "running" && state != "paused" && state != "open" && state != "waiting" {
		return "", nil, fmt.Errorf("%w: intent state %s cannot be deleted", ErrIntentStateConflict, state)
	}
	dependents, err := s.softDeleteIntentsTx(tx, []int64{id}, reason)
	if err != nil {
		return "", nil, err
	}
	var summary string
	var p map[string]any
	if json.Unmarshal(rawPayload, &p) == nil {
		if sm, ok := p["summary"].(string); ok {
			summary = sm
		}
	}
	if err := tx.Commit(); err != nil {
		return "", nil, err
	}
	return summary, dependents, nil
}

// softDeletePendingNonCleanupIntentsTx 假删除本探索图里所有尚未领取(open)或已暂停(paused)的非清理类意图。
// 用于目标达成落定 done 时与任务状态原子提交，避免遗留方向在后续补充目标/单派意图或
// 痕迹清理恢复任务时再次被 worker 领取或单独恢复回流。痕迹清理意图(cleanup=true)由操作者
// 显式提交，不在此自动清理范围内。
func (s *ExplorationStore) softDeletePendingNonCleanupIntentsTx(tx *sql.Tx, reason string) ([]int64, error) {
	rows, err := tx.Query(`SELECT id FROM exploration_nodes
WHERE exploration_id=$1 AND kind='intent' AND state IN ('open','paused','waiting')
  AND COALESCE(payload->>'cleanup','') <> 'true'
ORDER BY id FOR UPDATE`, s.expID)
	if err != nil {
		return nil, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	if len(ids) == 0 {
		return nil, nil
	}
	if _, err := s.softDeleteIntentsTx(tx, ids, reason); err != nil {
		return nil, err
	}
	return ids, nil
}

// softDeleteIntentsTx applies the soft-delete transition inside tx for locked
// intent IDs: marks state='deleted', cleans side-question sessions, and drops
// incoming depends_on edges targeting any deleted intent.
func (s *ExplorationStore) softDeleteIntentsTx(tx *sql.Tx, ids []int64, reason string) ([]int64, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	if _, err := GraphOperationTx(tx, s.expID, "delete_intent", reason); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`UPDATE exploration_nodes
		SET state='deleted', delete_reason=$3, blocked_reason=NULL,
		    content_version=content_version+1, completed_at=now()
		WHERE exploration_id=$1 AND kind='intent' AND id=ANY($2::bigint[])`, s.expID, ids, reason); err != nil {
		return nil, err
	}
	// 主意图审计轨迹保留,但副问答会话随删除态原子清理(延迟快照会拒绝它)。
	if _, err := tx.Exec(`DELETE FROM side_question_sessions WHERE intent_id=ANY($1::bigint[])`, ids); err != nil {
		return nil, err
	}
	// 前置被删掉后，下游仍会因为 strict 依赖而等不到活跃前置——同一事务里拆掉依赖入边，
	// 并把受影响的下游返回给调用方重新规划。虽然死前置已 fail-open，但删除一条排队中的
	// 前置仍然意味着"依赖关系本身已无意义"，拆边比留下悬空依赖更干净。
	drows, derr := tx.Query(`DELETE FROM exploration_edges
WHERE exploration_id=$1 AND dst_id=ANY($2::bigint[]) AND rel=$3 RETURNING src_id`, s.expID, ids, RelDependsOn)
	if derr != nil {
		return nil, derr
	}
	dependents, derr := scanInt64Rows(drows)
	if derr != nil {
		return nil, derr
	}
	if err := stripDependsOnPayloadTx(tx, s.expID, dependents, ids); err != nil {
		return nil, derr
	}
	return dependents, nil
}

// CancelIntent 物理删除一个意图,以及"仅由该意图支撑"的全部独占子孙节点——从该意图沿
// yields/derived_from 向下可达、且所有父节点(所有指向它的边的源)都落在删除集内的节点。
// goal 与 origin fact 永不删除;还被删除集之外的意图/digest 引用的共享节点也保留,以免破坏
// 其它分支、产生断链。被删的每个 intent 先做 token rollup(保留不可逆计量)并清理其 activity
// 与副会话;被删的 finding 先删 findings 表行(node_id FK 为 ON DELETE SET NULL,否则留孤儿)。
// 边随节点 CASCADE 清理,整个清理保持在一个事务内。调用方须先停掉运行中的 worker 防止其后续写入。
func (s *ExplorationStore) CancelIntent(id int64) (IntentCleanup, error) {
	var out IntentCleanup
	tx, err := s.db.Begin()
	if err != nil {
		return out, err
	}
	defer tx.Rollback()

	if err := s.lockActivityOrder(tx); err != nil {
		return out, err
	}

	// 锁定意图行确认存在(幂等:已删则 not found)。状态不校验——真删除对任何状态成立,
	// running 的 worker 由调用方先停。
	if err := tx.QueryRow(`SELECT 1 FROM exploration_nodes
		WHERE id=$1 AND exploration_id=$2 AND kind='intent' FOR UPDATE`, id, s.expID).Scan(new(int)); err != nil {
		if err == sql.ErrNoRows {
			return out, fmt.Errorf("intent not found")
		}
		return out, err
	}

	// 载入全图节点(判 protected)与边(算向下可达 + 父集)。图规模对真实任务很小。
	kind := map[int64]string{}
	protected := map[int64]bool{}
	nrows, err := tx.Query(`SELECT id, kind, state FROM exploration_nodes WHERE exploration_id=$1`, s.expID)
	if err != nil {
		return out, err
	}
	for nrows.Next() {
		var nid int64
		var k, st string
		if err := nrows.Scan(&nid, &k, &st); err != nil {
			nrows.Close()
			return out, err
		}
		kind[nid] = k
		if k == KindGoal || (k == KindFact && st == StateOrigin) {
			protected[nid] = true // 目标与任务根事实永不随意图删除
		}
		// 战果与证据永不随意图删除：删掉一条意图不该把「已经拿到的据点/凭据」
		// 或「留在目标上的痕迹台账」一起抹掉——那是交付物与清理依据，不是这条
		// 意图的私有产出。宁可留一条失去直接来路的战果，也不能丢战果本身。
		switch k {
		case KindFoothold, KindCredential, KindDetection, KindArtifact, KindFootprint:
			protected[nid] = true
		}
	}
	nrows.Close()
	if err := nrows.Err(); err != nil {
		return out, err
	}

	parentsOf := map[int64][]int64{} // dst -> 所有指向它的边的 src(任意 rel,含 covers:被 digest 覆盖的成员因此有 digest 父而被保留)
	downOf := map[int64][]int64{}    // src -> 沿 yields/derived_from 的向下邻居
	erows, err := tx.Query(`SELECT src_id, rel, dst_id FROM exploration_edges WHERE exploration_id=$1`, s.expID)
	if err != nil {
		return out, err
	}
	for erows.Next() {
		var src, dst int64
		var rel string
		if err := erows.Scan(&src, &rel, &dst); err != nil {
			erows.Close()
			return out, err
		}
		parentsOf[dst] = append(parentsOf[dst], src)
		if rel == RelYields || rel == RelDerivedFrom {
			downOf[src] = append(downOf[src], dst)
		}
	}
	erows.Close()
	if err := erows.Err(); err != nil {
		return out, err
	}

	// 独占级联:从意图向下扩展,一个节点入删除集当且仅当它未被保护、且它的每个父都已在集内
	// (即除了经过被删节点外再无来路)。迭代到不动点。
	del := map[int64]bool{id: true}
	for changed := true; changed; {
		changed = false
		for src := range del {
			for _, dst := range downOf[src] {
				if del[dst] || protected[dst] {
					continue
				}
				exclusive := true
				for _, p := range parentsOf[dst] {
					if !del[p] {
						exclusive = false
						break
					}
				}
				if exclusive {
					del[dst] = true
					changed = true
				}
			}
		}
	}

	// 按类型分桶。
	var ids, intentIDs, findingIDs []int64
	for nid := range del {
		ids = append(ids, nid)
		switch kind[nid] {
		case KindIntent:
			intentIDs = append(intentIDs, nid)
			out.Intents++
		case KindFact:
			out.Facts++
		case KindFinding:
			findingIDs = append(findingIDs, nid)
			out.Findings++
		case KindFoothold:
			out.Footholds++
		case KindCredential:
			out.Credentials++
		case KindDetection:
			out.Detections++
		case KindArtifact:
			out.Artifacts++
		case KindFootprint:
			out.Footprints++
		}
	}

	// 删除会级联掉 proves/yields/derived_from 边。先记下“正被这些节点支撑”和
	// “分支可达性依赖这些意图”的目标；删完再复验，唯一证据消失的目标重开。
	provedGoals := []int64{}
	if len(ids) > 0 {
		var err error
		provedGoals, err = GoalsProvedByTx(tx, s.expID, ids)
		if err != nil {
			return out, err
		}
	}
	if len(intentIDs) > 0 {
		impacted, err := GoalsImpactedByNodeRemovalTx(tx, s.expID, intentIDs)
		if err != nil {
			return out, err
		}
		seen := map[int64]bool{}
		for _, gid := range provedGoals {
			seen[gid] = true
		}
		for _, gid := range impacted {
			if !seen[gid] {
				provedGoals = append(provedGoals, gid)
				seen[gid] = true
			}
		}
	}

	// 每个被删意图:token rollup(保留不可逆计量)后清 activity。rollup 行 node_id 为 NULL,
	// 不会被下面按 node_id 的删除命中。
	for _, iid := range intentIDs {
		tokenBuckets, err := intentTokenRollup(tx, s.expID, iid)
		if err != nil {
			return out, err
		}
		res, err := tx.Exec(`DELETE FROM activity WHERE exploration_id=$1 AND node_id=$2`, s.expID, iid)
		if err != nil {
			return out, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			out.Activities += n
		}
		if err := insertTokenLedgerTx(tx, s.expID, fmt.Sprintf("已取消意图 #%d 的 Token 计量", iid), "cancelled_intent_id", iid, tokenBuckets); err != nil {
			return out, err
		}
		if _, err := tx.Exec(`DELETE FROM side_question_sessions WHERE intent_id=$1`, iid); err != nil {
			return out, err
		}
	}

	// finding 节点删除前先删 findings 表行(否则留 node_id=NULL 的孤儿)。
	if len(findingIDs) > 0 {
		if _, err := tx.Exec(`DELETE FROM findings WHERE node_id=ANY($1::bigint[])`, findingIDs); err != nil {
			return out, err
		}
	}

	var dependents []int64
	if len(intentIDs) > 0 {
		drows, derr := tx.Query(`SELECT DISTINCT src_id FROM exploration_edges
WHERE exploration_id=$1 AND rel=$2 AND dst_id=ANY($3::bigint[]) AND NOT (src_id=ANY($4::bigint[]))`,
			s.expID, RelDependsOn, intentIDs, ids)
		if derr != nil {
			return out, derr
		}
		dependents, derr = scanInt64Rows(drows)
		if derr != nil {
			return out, derr
		}
	}

	// 批量删节点(边随 CASCADE 清理)并核对行数,防并发改动。
	res, err := tx.Exec(`DELETE FROM exploration_nodes WHERE exploration_id=$1 AND id=ANY($2::bigint[])`, s.expID, ids)
	if err != nil {
		return out, err
	}
	removed, _ := res.RowsAffected()
	if removed != int64(len(ids)) {
		return out, fmt.Errorf("intent cleanup changed concurrently")
	}
	if err := stripDependsOnPayloadTx(tx, s.expID, dependents, intentIDs); err != nil {
		return out, err
	}
	if len(provedGoals) > 0 {
		if _, err := RecomputeGoalIDsProofTx(tx, s.expID, provedGoals, ids, "intent_deleted"); err != nil {
			return out, err
		}
	}
	return out, tx.Commit()
}

type tokenUsageBucket struct {
	Day   time.Time
	Usage TokenUsage
}

// intentTokenRollup returns exactly-once usage grouped by its original UTC day.
// Each result terminates one run. A result carrying usage is authoritative; an
// older error/cancel result without usage falls back to the latest cumulative
// usage frame since the previous result. A trailing frame represents a run that
// was interrupted before its terminal result could be persisted.
func intentTokenRollup(tx *sql.Tx, explorationID, intentID int64) ([]tokenUsageBucket, error) {
	rows, err := tx.Query(`SELECT kind, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, created_at
		FROM activity
		WHERE exploration_id=$1 AND node_id=$2 AND kind IN ('usage','result')
		ORDER BY id`, explorationID, intentID)
	if err != nil {
		return nil, err
	}
	return rollupActivityTokenRows(rows)
}

// rollupActivityTokenRows folds an id-ordered ('usage','result') stream into
// exact-once UTC daily token buckets so deleted streams keep task cost totals.
func rollupActivityTokenRows(rows *sql.Rows) ([]tokenUsageBucket, error) {
	defer rows.Close()

	byDay := make(map[time.Time]TokenUsage)
	add := func(at time.Time, usage TokenUsage) {
		if usage.InputTokens == 0 && usage.OutputTokens == 0 &&
			usage.CacheReadTokens == 0 && usage.CacheWriteTokens == 0 {
			return
		}
		utc := at.UTC()
		day := time.Date(utc.Year(), utc.Month(), utc.Day(), 0, 0, 0, 0, time.UTC)
		total := byDay[day]
		total.add(usage)
		byDay[day] = total
	}

	var pending TokenUsage
	var pendingAt time.Time
	hasPending := false
	for rows.Next() {
		var kind string
		var input, output, read, write sql.NullInt64
		var createdAt time.Time
		if err := rows.Scan(&kind, &input, &output, &read, &write, &createdAt); err != nil {
			return nil, err
		}
		current := TokenUsage{
			InputTokens:      int(input.Int64),
			OutputTokens:     int(output.Int64),
			CacheReadTokens:  int(read.Int64),
			CacheWriteTokens: int(write.Int64),
		}
		hasCurrent := input.Valid || output.Valid || read.Valid || write.Valid
		if kind == "usage" {
			if hasCurrent {
				pending, pendingAt, hasPending = current, createdAt, true
			}
			continue
		}

		if hasCurrent {
			// Preserve a partially populated legacy terminal row by filling only its
			// missing dimensions from the latest cumulative usage frame.
			if hasPending {
				if !input.Valid {
					current.InputTokens = pending.InputTokens
				}
				if !output.Valid {
					current.OutputTokens = pending.OutputTokens
				}
				if !read.Valid {
					current.CacheReadTokens = pending.CacheReadTokens
				}
				if !write.Valid {
					current.CacheWriteTokens = pending.CacheWriteTokens
				}
			}
			add(createdAt, current)
		} else if hasPending {
			add(createdAt, pending)
		}
		pending, pendingAt, hasPending = TokenUsage{}, time.Time{}, false
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if hasPending {
		add(pendingAt, pending)
	}

	buckets := make([]tokenUsageBucket, 0, len(byDay))
	for day, usage := range byDay {
		buckets = append(buckets, tokenUsageBucket{Day: day, Usage: usage})
	}
	sort.Slice(buckets, func(i, j int) bool { return buckets[i].Day.Before(buckets[j].Day) })
	return buckets, nil
}

// insertTokenLedgerTx records rolled-up UTC daily token totals before the source
// activity stream is deleted.
func insertTokenLedgerTx(tx *sql.Tx, explorationID int64, summary, metaKey string, metaVal int64, buckets []tokenUsageBucket) error {
	for _, bucket := range buckets {
		metadata, _ := json.Marshal(map[string]any{
			metaKey:        metaVal,
			"token_day":    bucket.Day.Format(time.DateOnly),
			"token_rollup": true,
		})
		if _, err := tx.Exec(`INSERT INTO activity(
			exploration_id, worker, kind, summary, metadata,
			input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, created_at)
			VALUES ($1,'token-ledger','result',$2,$3,$4,$5,$6,$7,$8)`,
			explorationID, summary, metadata,
			bucket.Usage.InputTokens, bucket.Usage.OutputTokens,
			bucket.Usage.CacheReadTokens, bucket.Usage.CacheWriteTokens, bucket.Day); err != nil {
			return err
		}
	}
	return nil
}

func (u *TokenUsage) add(other TokenUsage) {
	u.InputTokens += other.InputTokens
	u.OutputTokens += other.OutputTokens
	u.CacheReadTokens += other.CacheReadTokens
	u.CacheWriteTokens += other.CacheWriteTokens
}

// MarkFootprintCleaned 把一条痕迹标成已清理（证据必填）。只允许 open/unknown → cleaned；
// 重复清理返回 0，由调用方转成 409。与 HTTP/Agent 两个入口共用同一条状态门。
func (s *ExplorationStore) MarkFootprintCleaned(id int64, evidence, note string) (int64, error) {
	evidence = strings.TrimSpace(evidence)
	if evidence == "" {
		return 0, fmt.Errorf("清理证据必填：清理命令 + 关键输出——没有它，「清掉了」只是个说法")
	}
	res, err := s.db.Exec(`UPDATE exploration_nodes SET
  state='cleaned', content_version=content_version+1,
  payload = payload || jsonb_build_object('removed_evidence',$2::text)
    || CASE WHEN $3::text <> '' THEN jsonb_build_object('removed_note',$3::text) ELSE '{}'::jsonb END,
  updated_at=now()
WHERE id=$1 AND exploration_id=$4 AND kind='footprint' AND state IN ('open','unknown','accepted')`,
		id, evidence, strings.TrimSpace(note), s.expID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// AcceptFootprintRisk 把一条痕迹标成接受风险（理由必填）。只允许 open/unknown。
func (s *ExplorationStore) AcceptFootprintRisk(id int64, reason string) (int64, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return 0, fmt.Errorf("接受风险必须写理由：为什么这条痕迹不清理")
	}
	res, err := s.db.Exec(`UPDATE exploration_nodes SET
  state='accepted', content_version=content_version+1,
  payload = payload || jsonb_build_object('accepted_reason',$2::text),
  updated_at=now()
WHERE id=$1 AND exploration_id=$3 AND kind='footprint' AND state IN ('open','unknown')`,
		id, reason, s.expID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// MarkFootprintNotFound 把一条痕迹标成“核实后不存在”（证据必填）。预测项经现场核实
// 不存在时用它闭环，避免被迫写成 cleaned（过度宣称）或永久 unknown。
func (s *ExplorationStore) MarkFootprintNotFound(id int64, evidence, note string) (int64, error) {
	evidence = strings.TrimSpace(evidence)
	if evidence == "" {
		return 0, fmt.Errorf("核实证据必填：在哪查了、看到了什么")
	}
	res, err := s.db.Exec(`UPDATE exploration_nodes SET
  state='not_found', content_version=content_version+1,
  payload = payload || jsonb_build_object('not_found_evidence',$2::text)
    || CASE WHEN $3::text <> '' THEN jsonb_build_object('not_found_note',$3::text) ELSE '{}'::jsonb END,
  updated_at=now()
WHERE id=$1 AND exploration_id=$4 AND kind='footprint' AND state IN ('open','unknown','accepted')`,
		id, evidence, strings.TrimSpace(note), s.expID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// HasActiveCleanupIntent 报告任务是否还有未收束的人工清理意图（open/running/paused）。
// 任务已完成时 revive 的清理意图会让所有 goal 保持 met；planner 必须据此暂缓再次收官，
// 否则 worker 会在清理跑完前被 cancelExec 杀掉。
func (s *ExplorationStore) HasActiveCleanupIntent() (bool, error) {
	var exists bool
	err := s.db.QueryRow(`SELECT EXISTS(
SELECT 1 FROM exploration_nodes
WHERE exploration_id=$1 AND kind='intent' AND state IN ('open','running','paused','waiting')
  AND payload->>'cleanup' = 'true')`, s.expID).Scan(&exists)
	return exists, err
}

// FindActiveFootprintByNote 找本任务里某个 opsec note 仍在 open/unknown 的痕迹。
func (s *ExplorationStore) FindActiveFootprintByNote(noteID string) (*Node, error) {
	return s.findFootprintByNote(noteID, "AND state IN ('open','unknown')")
}

// FindLatestFootprintByNote 找本任务里某个 opsec note 最近的一条痕迹（任意状态）。
func (s *ExplorationStore) FindLatestFootprintByNote(noteID string) (*Node, error) {
	return s.findFootprintByNote(noteID, "")
}

func (s *ExplorationStore) findFootprintByNote(noteID, stateCond string) (*Node, error) {
	if strings.TrimSpace(noteID) == "" {
		return nil, nil
	}
	row := s.db.QueryRow(`SELECT `+nodeCols+` FROM exploration_nodes
WHERE exploration_id=$1 AND kind='footprint' AND payload->>'opsec_note_id'=$2 `+stateCond+`
ORDER BY id DESC LIMIT 1`, s.expID, noteID)
	n, err := scanNode(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return n, err
}

// FootprintSources 返回每条痕迹「由谁留下」：痕迹 id → 来源节点 id 列表。
// 只读 leaves 边；老数据没有这条边时返回空（前端就不画线，不做猜测）。
func (s *ExplorationStore) FootprintSources() (map[int64][]int64, error) {
	rows, err := s.db.Query(`SELECT dst_id, src_id FROM exploration_edges
WHERE exploration_id=$1 AND rel=$2 ORDER BY dst_id, src_id`, s.expID, RelLeaves)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64][]int64{}
	for rows.Next() {
		var dst, src int64
		if err := rows.Scan(&dst, &src); err != nil {
			return nil, err
		}
		out[dst] = append(out[dst], src)
	}
	return out, rows.Err()
}

// LinkFootprintSource 记一条「来源 → 痕迹」边（幂等）。source 必须存在且属于本探索；
// 痕迹必须存在且 kind=footprint。返回是否新写入。
func (s *ExplorationStore) LinkFootprintSource(sourceID, footprintID int64) (bool, error) {
	if sourceID <= 0 || footprintID <= 0 {
		return false, nil
	}
	var ok bool
	if err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM exploration_nodes
WHERE id=$1 AND exploration_id=$2 AND kind='footprint')`, footprintID, s.expID).Scan(&ok); err != nil {
		return false, err
	}
	if !ok {
		return false, fmt.Errorf("痕迹 %d 不存在于本任务", footprintID)
	}
	if err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM exploration_nodes
WHERE id=$1 AND exploration_id=$2)`, sourceID, s.expID).Scan(&ok); err != nil {
		return false, err
	}
	if !ok {
		return false, fmt.Errorf("来源节点 %d 不存在于本任务", sourceID)
	}
	res, err := s.db.Exec(`INSERT INTO exploration_edges(exploration_id, src_id, rel, dst_id)
VALUES ($1,$2,$3,$4) ON CONFLICT DO NOTHING`, s.expID, sourceID, RelLeaves, footprintID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// CommandActivitySources 返回「某条痕迹 id 可能来自哪些意图」所需的原始映射：
// activity id → 意图 id。它把活动归属与痕迹 payload 的 activity_ids 分开读，
// 这样痕迹里不必再存一份意图 id（意图可能被删除，痕迹要留）。
func (s *ExplorationStore) CommandActivitySources(activityIDs []int64) (map[int64]int64, error) {
	return s.IntentIDsForActivityIDs(activityIDs)
}

// FootprintSourceNodes 返回每条痕迹的来源节点本身（id/kind/state/summary），
// 供「痕迹」页签直接展示「这条痕迹来自哪条意图/事实/漏洞」而不必再拉全图。
// 来源节点可能已被删除（痕迹要留得住），所以缺失的 id 直接跳过，不做占位。
func (s *ExplorationStore) FootprintSourceNodes() (map[int64][]*Node, error) {
	rows, err := s.db.Query(`SELECT e.dst_id, n.id, n.kind, n.state, n.payload
FROM exploration_edges e
JOIN exploration_nodes n ON n.id=e.src_id AND n.exploration_id=e.exploration_id
WHERE e.exploration_id=$1 AND e.rel=$2
ORDER BY e.dst_id, e.src_id`, s.expID, RelLeaves)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64][]*Node{}
	for rows.Next() {
		var dst int64
		var n Node
		var payload []byte
		if err := rows.Scan(&dst, &n.ID, &n.Kind, &n.State, &payload); err != nil {
			return nil, err
		}
		n.Payload = payload
		out[dst] = append(out[dst], &n)
	}
	return out, rows.Err()
}

// HasDerivableKnowledge 报告本探索是否已经有「可作为意图来源」的结论：非 origin 的
// 事实，或任意漏洞。
//
// add_intent 用它决定漏填 parent_ids 时该怎么办：图上一条结论都没有（真正的开局）才
// 兜底连任务起点；已经有一堆事实时再连起点，就是把"这条方向从哪来"这条信息抹掉——
// 图上看起来所有意图都从起点长出来，后续轮次读 parents 也读不出因果。
func (s *ExplorationStore) HasDerivableKnowledge() (bool, error) {
	var ok bool
	err := s.db.QueryRow(`SELECT EXISTS(
SELECT 1 FROM exploration_nodes
WHERE exploration_id=$1 AND (
  (kind=$2 AND state <> $3) OR kind=$4
))`, s.expID, KindFact, StateOrigin, KindFinding).Scan(&ok)
	return ok, err
}

// AbandonGoal marks an open goal as abandoned with a mandatory reason.
//
// 为什么需要它：目标只有 open/met 两种可写状态（prove_goal 写 met），没有"放弃"的
// 出口。一个不可达的目标会让任务永远无法收官——planner 只能反复派边缘意图，任务
// 一直跑下去。abandoned 早已在 schema/前端类型里定义，但从来没有写入点；这里补上。
//
// 只允许 open→abandoned：已经 met 的目标不能被"放弃"回头覆盖；理由必填，因为它会
// 进入交付语境（报告/链路图），后来人要能看出"为什么这条路不成立"。
func (s *ExplorationStore) AbandonGoal(id int64, reason string) (int64, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return 0, fmt.Errorf("放弃目标必须写理由：为什么这个目标不可达/不再适用")
	}
	res, err := s.db.Exec(`UPDATE exploration_nodes SET
  state='abandoned', content_version=content_version+1,
  payload = payload || jsonb_build_object('abandoned_reason',$2::text, 'abandoned_at', to_jsonb(now())),
  updated_at=now()
WHERE id=$1 AND exploration_id=$3 AND kind='goal' AND state='open'`,
		id, reason, s.expID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// FoldedDigestByNode maps node id → the live digest that currently covers it
// (kind='digest' --covers--> member). 折叠 ≠ 删除：list_facts 用它给折叠事实打标，
// 让模型知道"摘要没出现在 recent_facts"不等于这件事没发生过。
func (s *ExplorationStore) FoldedDigestByNode(ids []int64) (map[int64]int64, error) {
	out := make(map[int64]int64)
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(`
SELECT e.dst_id, e.src_id
FROM exploration_edges e
JOIN exploration_nodes d ON d.id=e.src_id AND d.exploration_id=e.exploration_id
WHERE e.exploration_id=$1 AND e.rel='covers' AND d.kind='digest'
  AND e.dst_id = ANY($2::bigint[])`, s.expID, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var member, digest int64
		if err := rows.Scan(&member, &digest); err != nil {
			return nil, err
		}
		out[member] = digest
	}
	return out, rows.Err()
}

// SetIntentCheckpoint stores a compact structured checkpoint in the intent
// payload so a resumed/continued worker can pick up without rereading the whole
// transcript. It never changes the intent state or graph semantics.
func (s *ExplorationStore) SetIntentCheckpoint(id int64, checkpoint map[string]any) error {
	raw, err := json.Marshal(checkpoint)
	if err != nil {
		return err
	}
	res, err := s.db.Exec(`UPDATE exploration_nodes
SET payload=payload||jsonb_build_object('checkpoint',$1::jsonb), content_version=content_version+1
WHERE id=$2 AND exploration_id=$3 AND kind='intent'`, string(raw), id, s.expID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("intent %d not found", id)
	}
	return nil
}

// SetIntentResult stores a structured final result on an intent payload
// (summary/status/evidence ids/artifacts/open questions). It is a structured
// handoff record, not a fact/finding and does not itself change intent state.
func (s *ExplorationStore) SetIntentResult(id int64, result map[string]any) error {
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	res, err := s.db.Exec(`UPDATE exploration_nodes
SET payload=payload||jsonb_build_object('result',$1::jsonb), content_version=content_version+1
WHERE id=$2 AND exploration_id=$3 AND kind='intent'`, string(raw), id, s.expID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("intent %d not found", id)
	}
	return nil
}
