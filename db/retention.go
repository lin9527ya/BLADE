package db

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/lin9527ya/blade/safefs"
)

// 数据保留：按时间清理「只增不减」的表。
//
// 契约与 server/storage_cleanup.go 的文件清理**刻意同构**，不另发明一套：
//   - 保留天数为 0/未设 = **不清理**。装上平台不会因为你没配就自己删东西。
//   - 「过期」用行自己的时间戳（ts / created_at）判定，不是启发式猜测。
//   - **非终态任务的记录一律不删**：调用方把受保护的任务/探索 id 传进来，这里
//     只负责「不碰它们」，不去猜哪些任务在跑（那是 DB 里的事实，不是猜）。
//   - 删除**分批**执行，避免一条 DELETE 长时间持锁把在线写入堵住。
//
// 本文件只管「按给定条件删」，不读设置、不做策略判断——策略只在 server 层有一份。

// defaultRetentionBatch 是一次 DELETE 删除的行数上限。分批的理由是锁：一条删
// 百万行的 DELETE 会长时间持有行锁、撑大 WAL，期间在线写入（activity 是每个
// agent 步骤一行、llm_usage 是每次 LLM 调用一行）会被堵住。2000 是「删得动、
// 又不至于锁太久」的取值。
const defaultRetentionBatch = 2000

// RetentionTable 标识一张可清理的表。取值只来自本文件的常量——表名要拼进 SQL，
// 绝不能来自请求或设置。
type RetentionTable string

const (
	RetentionActivity   RetentionTable = "activity"
	RetentionLLMUsage   RetentionTable = "llm_usage"
	RetentionServerLogs RetentionTable = "server_logs"
	RetentionLLMRecords RetentionTable = "llm_records"
	// 以下两张此前**没有任何回收路径**：tool_executions 是长任务台账（每起一条
	// run_execution 一行，刻意在任务删除后保留作为审计），credential_attempts 每
	// 尝试一次凭据一行。两者都随使用线性增长，且页面上没有开关。
	// 归属任务的行按任务保护（非终态任务的执行/尝试不能删——它们还在被引用）。
	RetentionToolExecutions     RetentionTable = "tool_executions"
	RetentionCredentialAttempts RetentionTable = "credential_attempts"
	// 通知事件（投递行随事件级联删除）与对话活动流：同样是每发现/每步一行，
	// 此前没有回收路径。intercept_pending 也在列——审批记录同样只增不减。
	RetentionNotificationEvents   RetentionTable = "notification_events"
	RetentionConversationActivity RetentionTable = "conversation_activities"
	RetentionInterceptPending     RetentionTable = "intercept_pending"
	// 安全审计事件同样只增不减；默认保留天数 0 = 不清理，避免误删合规证据。
	RetentionAuditEvents RetentionTable = "audit_events"
	// 黑板变更事件、操作日志、超时过渡事件与幂等回执同样默认 0 = 不清理，
	// 仅在用户显式设置保留天数时分批回收，并保护非终态任务及其未消费记录。
	RetentionBlackboardEvents     RetentionTable = "blackboard_events"
	RetentionBlackboardOperations RetentionTable = "blackboard_operations"
	RetentionTaskTimeoutEvents    RetentionTable = "task_timeout_events"
	RetentionAggregateRequests    RetentionTable = "aggregate_deliverable_requests"
	RetentionSideQuestionSessions RetentionTable = "side_question_sessions"
	RetentionContentArtifacts     RetentionTable = "content_artifacts"
)

// RetentionStat 是一张表在一次体检里的计数与体积（试算：只读）。
type RetentionStat struct {
	Rows        int64 `json:"rows"`
	ExpiredRows int64 `json:"expired_rows"`
	// ExpiredRowsAll 是**不考虑保护**、单看时间就过期的行数。它与 ExpiredRows 的
	// 差额就是「被非终态任务挡下的行」——页面上「受保护」显示的就是这个，让人看得见
	// 「明明有一堆旧数据却删不掉」的原因，而不是一个说不清的数字。
	ExpiredRowsAll int64 `json:"expired_rows_all"`
	// Bytes 是整表磁盘占用（含索引与 TOAST），与文件分类的「占用」同口径。
	Bytes int64 `json:"bytes"`
	// ExpiredBytes 是过期行的**行载荷**之和，不含索引/TOAST 开销——所以它总小于
	// Bytes。索引空间要等 vacuum 才真正还回去，如实呈现这个差额，不虚报。
	ExpiredBytes int64 `json:"expired_bytes"`
}

// retentionFilter 返回一张表「过期且不受保护」的行条件与参数。
// 列名与条件都来自本文件的常量，不接受外部输入。
func retentionFilter(
	table RetentionTable, cutoff time.Time,
	protectedTasks []string, protectedExplorations []int64,
) (timeCol, where string, args []any, err error) {
	// nil 切片会被 pgx 当成 SQL NULL，而 `id = ANY(NULL)` 求值是 NULL（不是 false），
	// 于是 `NOT (...)` 也是 NULL，所有行都不匹配——清理会静默地什么都不做。
	// 统一归一成空数组：`= ANY('{}')` 才是 false，`NOT false` 才是 true。
	if protectedTasks == nil {
		protectedTasks = []string{}
	}
	if protectedExplorations == nil {
		protectedExplorations = []int64{}
	}
	switch table {
	case RetentionActivity:
		// activity 按 exploration_id 归属任务，受保护的是「非终态任务的探索」。
		return "created_at",
			"created_at < $1 AND NOT (exploration_id = ANY($2::bigint[]))",
			[]any{cutoff, protectedExplorations}, nil
	case RetentionLLMUsage, RetentionLLMRecords:
		// task_id 可空：空的是「不属于任何任务的调用」（旁路提问、非任务 agent）。
		// 它们没有任务可保护，应当可清——所以写成 `IS NULL OR NOT (...)`。
		// 漏掉前半句会让这些行**永远删不掉**（NULL 参与比较得到 NULL，不是 true）。
		return "ts",
			"ts < $1 AND (task_id IS NULL OR NOT (task_id = ANY($2::text[])))",
			[]any{cutoff, protectedTasks}, nil
	case RetentionServerLogs:
		// 服务端日志不归属任务，没有需要保护的集合。
		return "created_at", "created_at < $1", []any{cutoff}, nil
	case RetentionToolExecutions:
		// task_id 是 TEXT NOT NULL DEFAULT ''（不是 NULL），所以 `NOT (...)` 足够；
		// 不属于任何任务的行 task_id=''，空保护集里不含它，照常可清。
		// 只清**已落终态**的行：queued/running 的台账还在被 reaper 与收尾门引用。
		return "created_at",
			"created_at < $1 AND status NOT IN ('queued','running') AND NOT (task_id = ANY($2::text[]))",
			[]any{cutoff, protectedTasks}, nil
	case RetentionNotificationEvents:
		// 事件不直接归属任务（finding_id → findings，由 finding 的任务决定）。
		// 按时间清即可：投递历史随事件级联删除，符合"通知只是投递记录、不是审计"的定位。
		return "created_at", "created_at < $1", []any{cutoff}, nil
	case RetentionConversationActivity:
		// 对话活动流不归属任务（会话是独立的），按时间清。
		return "created_at", "created_at < $1", []any{cutoff}, nil
	case RetentionInterceptPending:
		// 审批记录：只清**已判定**的（pending 还在等人/等模型，删了就成悬案）。
		return "created_at", "created_at < $1 AND status <> 'pending'", []any{cutoff}, nil
	case RetentionAuditEvents:
		// 审计事件不归属任务；只按时间清理，默认策略 0 天即不清理。
		return "created_at", "created_at < $1", []any{cutoff}, nil
	case RetentionCredentialAttempts:
		// task_id 是 BIGINT NOT NULL；同样按任务保护（用任务 id 集合，不是探索 id）。
		return "at",
			"at < $1 AND NOT (task_id::text = ANY($2::text[]))",
			[]any{cutoff, protectedTasks}, nil
	case RetentionBlackboardEvents, RetentionBlackboardOperations, RetentionContentArtifacts:
		return "created_at",
			"created_at < $1 AND NOT (exploration_id = ANY($2::bigint[]))",
			[]any{cutoff, protectedExplorations}, nil
	case RetentionTaskTimeoutEvents:
		// 只清理已被触发器消费过的超时过渡事件，且不碰非终态任务。
		return "occurred_at",
			"occurred_at < $1 AND consumed_at IS NOT NULL AND NOT (task_id::text = ANY($2::text[]))",
			[]any{cutoff, protectedTasks}, nil
	case RetentionAggregateRequests:
		// 清理历史已解除关联或超期未交付的汇总幂等回执（保留仍关联有效交付物的记录）。
		return "created_at",
			"created_at < $1 AND deliverable_id IS NULL",
			[]any{cutoff}, nil
	case RetentionSideQuestionSessions:
		// 旁路会话快照：保护非终态任务及其关联探索，且跳过当前仍在回答中的会话（不用表名限定，兼容 RetentionStats 别名 x）。
		return "updated_at",
			"updated_at < $1 AND (task_id IS NULL OR NOT (task_id::text = ANY($2::text[]))) AND (exploration_id IS NULL OR NOT (exploration_id = ANY($3::bigint[]))) AND session_key NOT IN (SELECT r.session_key FROM side_question_requests r WHERE r.status='running')",
			[]any{cutoff, protectedTasks, protectedExplorations}, nil
	}
	return "", "", nil, fmt.Errorf("未知的清理目标表 %q", table)
}

func retentionKeyCol(table RetentionTable) string {
	switch table {
	case RetentionBlackboardEvents, RetentionAggregateRequests, RetentionContentArtifacts:
		// 复合主键表没有 id 列，使用 PostgreSQL 系统行标识 ctid 分批删除。
		return "ctid"
	case RetentionSideQuestionSessions:
		return "session_key"
	}
	return "id"
}

// RetentionStats 统计一张表的总行数/过期行数/占用/可回收载荷（试算，只读，不动数据）。
func (d *DB) RetentionStats(
	ctx context.Context, table RetentionTable, cutoff time.Time,
	protectedTasks []string, protectedExplorations []int64,
) (RetentionStat, error) {
	timeCol, where, args, err := retentionFilter(table, cutoff, protectedTasks, protectedExplorations)
	if err != nil {
		return RetentionStat{}, err
	}
	var st RetentionStat
	// 三个子查询共用同一段 where（$1/$2 复用）。过期行数走时间索引；
	// pg_column_size 只累加过期行的载荷，不扫全表。最后一个是"不考虑保护"的
	// 过期行数（只按时间列过滤），用来算出被保护挡下的行数。
	q := fmt.Sprintf(`
SELECT (SELECT count(*) FROM %[1]s),
       (SELECT count(*) FROM %[1]s WHERE %[2]s),
       (SELECT COALESCE(sum(pg_column_size(x.*)),0) FROM %[1]s x WHERE %[2]s),
       (SELECT count(*) FROM %[1]s WHERE %[3]s < $1)`,
		table, where, timeCol)
	if err := d.QueryRowContext(ctx, q, args...).Scan(
		&st.Rows, &st.ExpiredRows, &st.ExpiredBytes, &st.ExpiredRowsAll); err != nil {
		return RetentionStat{}, fmt.Errorf("统计 %s: %w", table, err)
	}
	// pg_total_relation_size 是 O(1) 的元数据查询，不扫表。
	if err := d.QueryRowContext(ctx, `SELECT pg_total_relation_size($1)`, string(table)).Scan(&st.Bytes); err != nil {
		return RetentionStat{}, fmt.Errorf("统计 %s 占用: %w", table, err)
	}
	return st, nil
}

// LLMRecordPayloadStats 是 llm_records **第一级回收**（清空载荷）自己的视图：
// 统计「仍带着四个大 TEXT 中任意一个」的行数与它们占的载荷字节，分过期/未过期。
//
// 与 RetentionStats 分开是因为两者口径不同：RetentionStats 看的是整表行数（第二级
// 整行删的依据），这里看的是「还有载荷可回收的行」——一行被清空载荷后仍然存在，
// 但不再计入这里。页面上两个数字各自独立，不互相减。
func (d *DB) LLMRecordPayloadStats(
	ctx context.Context, cutoff time.Time, protectedTasks []string,
) (RetentionStat, error) {
	if protectedTasks == nil {
		protectedTasks = []string{}
	}
	const hasBody = `(request_body IS NOT NULL OR response_body IS NOT NULL
           OR raw_request IS NOT NULL OR raw_response IS NOT NULL)`
	var st RetentionStat
	q := fmt.Sprintf(`
SELECT (SELECT count(*) FROM llm_records WHERE %[1]s),
       (SELECT count(*) FROM llm_records WHERE %[1]s AND ts < $1 AND (task_id IS NULL OR NOT (task_id = ANY($2::text[])))),
       (SELECT COALESCE(sum(pg_column_size(x.request_body) + pg_column_size(x.response_body)
                          + pg_column_size(x.raw_request) + pg_column_size(x.raw_response)),0)
          FROM llm_records x WHERE %[1]s AND ts < $1 AND (task_id IS NULL OR NOT (task_id = ANY($2::text[]))))`,
		hasBody)
	if err := d.QueryRowContext(ctx, q, cutoff, protectedTasks).Scan(
		&st.Rows, &st.ExpiredRows, &st.ExpiredBytes); err != nil {
		return RetentionStat{}, fmt.Errorf("统计 llm_records 载荷: %w", err)
	}
	st.ExpiredRowsAll = st.ExpiredRows
	return st, nil
}

// purgeBatched 反复执行「删一批」直到没有可删的行，返回删除总数。
// table/timeCol/keyCol/where 都来自本文件的常量；batch 是本文件的取值。
func (d *DB) purgeBatched(ctx context.Context, table, keyCol, timeCol, where string, args []any, batch int) (int64, error) {
	if batch <= 0 {
		batch = defaultRetentionBatch
	}
	if keyCol == "" {
		keyCol = "id"
	}
	var total int64
	for {
		// 按时间列排序取最旧的一批：与时间索引方向一致，避免每批都重新扫。
		q := fmt.Sprintf(
			`DELETE FROM %[1]s WHERE %[2]s IN (SELECT %[2]s FROM %[1]s WHERE %[3]s ORDER BY %[4]s LIMIT %[5]d)`,
			table, keyCol, where, timeCol, batch)
		res, err := d.ExecContext(ctx, q, args...)
		if err != nil {
			return total, fmt.Errorf("清理 %s: %w", table, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return total, fmt.Errorf("清理 %s: %w", table, err)
		}
		total += n
		if n < int64(batch) {
			return total, nil
		}
	}
}

func (d *DB) PurgeTableBefore(
	ctx context.Context, table RetentionTable, cutoff time.Time,
	protectedTasks []string, protectedExplorations []int64, batch int,
) (int64, error) {
	if table == RetentionContentArtifacts {
		return d.purgeContentArtifactsBefore(ctx, cutoff, protectedExplorations, batch)
	}
	timeCol, where, args, err := retentionFilter(table, cutoff, protectedTasks, protectedExplorations)
	if err != nil {
		return 0, err
	}
	return d.purgeBatched(ctx, string(table), retentionKeyCol(table), timeCol, where, args, batch)
}

// purgeContentArtifactsBefore deletes expired content_artifacts rows in batches
// and safely removes backing .out files via safefs when no remaining row points
// to the same path.
func (d *DB) purgeContentArtifactsBefore(ctx context.Context, cutoff time.Time, protectedExplorations []int64, batch int) (int64, error) {
	if batch <= 0 {
		batch = defaultRetentionBatch
	}
	if protectedExplorations == nil {
		protectedExplorations = []int64{}
	}
	var total int64
	for {
		rows, err := d.QueryContext(ctx, fmt.Sprintf(`DELETE FROM content_artifacts
WHERE ctid IN (
  SELECT ctid FROM content_artifacts
  WHERE created_at < $1 AND NOT (exploration_id = ANY($2::bigint[]))
  ORDER BY created_at LIMIT %d
)
RETURNING path`, batch), cutoff, protectedExplorations)
		if err != nil {
			return total, fmt.Errorf("清理 content_artifacts: %w", err)
		}
		var paths []string
		for rows.Next() {
			var p string
			if err := rows.Scan(&p); err != nil {
				rows.Close()
				return total, err
			}
			paths = append(paths, p)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return total, err
		}
		rows.Close()
		total += int64(len(paths))
		for _, p := range paths {
			p = strings.TrimSpace(p)
			if p == "" {
				continue
			}
			var stillRef bool
			if qerr := d.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM content_artifacts WHERE path=$1)`, p).Scan(&stillRef); qerr == nil && !stillRef {
				_ = safefs.Remove(p)
			}
		}
		if len(paths) < batch {
			return total, nil
		}
	}
}

func (d *DB) PurgeActivityBefore(
	ctx context.Context, cutoff time.Time, protectedExplorations []int64, batch int,
) (int64, error) {
	timeCol, where, args, err := retentionFilter(RetentionActivity, cutoff, nil, protectedExplorations)
	if err != nil {
		return 0, err
	}
	return d.purgeBatched(ctx, string(RetentionActivity), "id", timeCol, where, args, batch)
}

// PurgeLLMUsageBefore 删除早于 cutoff、且不属于受保护任务的 llm_usage 行。
func (d *DB) PurgeLLMUsageBefore(
	ctx context.Context, cutoff time.Time, protectedTasks []string, batch int,
) (int64, error) {
	timeCol, where, args, err := retentionFilter(RetentionLLMUsage, cutoff, protectedTasks, nil)
	if err != nil {
		return 0, err
	}
	return d.purgeBatched(ctx, string(RetentionLLMUsage), "id", timeCol, where, args, batch)
}

// PurgeServerLogsBefore 删除早于 cutoff 的 server_logs 行（不归属任务）。
func (d *DB) PurgeServerLogsBefore(ctx context.Context, cutoff time.Time, batch int) (int64, error) {
	timeCol, where, args, err := retentionFilter(RetentionServerLogs, cutoff, nil, nil)
	if err != nil {
		return 0, err
	}
	return d.purgeBatched(ctx, string(RetentionServerLogs), "id", timeCol, where, args, batch)
}

// PurgeLLMRecordsBefore 删除早于 cutoff、且不属于受保护任务的 llm_records 行。
func (d *DB) PurgeLLMRecordsBefore(
	ctx context.Context, cutoff time.Time, protectedTasks []string, batch int,
) (int64, error) {
	timeCol, where, args, err := retentionFilter(RetentionLLMRecords, cutoff, protectedTasks, nil)
	if err != nil {
		return 0, err
	}
	return d.purgeBatched(ctx, string(RetentionLLMRecords), "id", timeCol, where, args, batch)
}

// StripLLMRecordBodiesBefore 把早于 cutoff 的 llm_records 行的四个大 TEXT 字段置空，
// **保留元数据行**（模型/延迟/token/状态仍可用于统计与选择器），只回收载荷。
//
// 这是 llm_records 的第一级回收：那张表的价值主要在元数据，request_body /
// response_body / raw_request / raw_response 是排查用的重载荷，往往是行体积的绝大部分。
// 比它更早的行再由 PurgeLLMRecordsBefore 整行删掉（第二级）。
func (d *DB) StripLLMRecordBodiesBefore(
	ctx context.Context, cutoff time.Time, protectedTasks []string, batch int,
) (int64, error) {
	if batch <= 0 {
		batch = defaultRetentionBatch
	}
	_, where, args, err := retentionFilter(RetentionLLMRecords, cutoff, protectedTasks, nil)
	if err != nil {
		return 0, err
	}
	var total int64
	for {
		// 「至少还有一个大字段非空」这个条件不能省：UPDATE 即使把值写成相同的值
		// 也算影响行数，没有它就会一直匹配同一批已清空的行，循环永不结束。
		q := fmt.Sprintf(`
UPDATE llm_records SET request_body=NULL, response_body=NULL, raw_request=NULL, raw_response=NULL
WHERE id IN (
    SELECT id FROM llm_records
    WHERE %[1]s
      AND (request_body IS NOT NULL OR response_body IS NOT NULL
           OR raw_request IS NOT NULL OR raw_response IS NOT NULL)
    ORDER BY ts LIMIT %[2]d
)`, where, batch)
		res, err := d.ExecContext(ctx, q, args...)
		if err != nil {
			return total, fmt.Errorf("清空 llm_records 载荷: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return total, fmt.Errorf("清空 llm_records 载荷: %w", err)
		}
		total += n
		if n < int64(batch) {
			return total, nil
		}
	}
}

// OrphanBlackboardPurgeResult reports rows reclaimed across un-FK'd blackboard
// tables whose exploration no longer exists in explorations.
type OrphanBlackboardPurgeResult struct {
	Events     int64 `json:"events"`
	Operations int64 `json:"operations"`
	Outbox     int64 `json:"outbox"`
	Versions   int64 `json:"versions"`
	Watermarks int64 `json:"watermarks"`
	Artifacts  int64 `json:"artifacts"`
}

func (r OrphanBlackboardPurgeResult) Total() int64 {
	return r.Events + r.Operations + r.Outbox + r.Versions + r.Watermarks + r.Artifacts
}

// findOrphanBlackboardEventExps uses an index skip-scan over blackboard_events_pkey
// (exploration_id, seq) to collect up to limit distinct exploration_ids that no
// longer exist in explorations, avoiding full heap scans on multi-million-row tables.
func (d *DB) findOrphanBlackboardEventExps(ctx context.Context, limit int) ([]int64, error) {
	if limit <= 0 {
		limit = 200
	}
	rows, err := d.QueryContext(ctx, `WITH RECURSIVE distinct_exps(id) AS (
  (SELECT exploration_id FROM blackboard_events ORDER BY exploration_id ASC LIMIT 1)
  UNION ALL
  SELECT (
    SELECT exploration_id FROM blackboard_events
    WHERE exploration_id > d.id
    ORDER BY exploration_id ASC LIMIT 1
  )
  FROM distinct_exps d
  WHERE d.id IS NOT NULL
)
SELECT d.id
FROM distinct_exps d
WHERE d.id IS NOT NULL
  AND NOT EXISTS (SELECT 1 FROM explorations x WHERE x.id = d.id)
LIMIT $1`, limit)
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

// CountOrphanBlackboardEvents returns how many rows in blackboard_events belong
// to explorations that no longer exist.
func (d *DB) CountOrphanBlackboardEvents(ctx context.Context) (int64, error) {
	if d == nil {
		return 0, nil
	}
	ids, err := d.findOrphanBlackboardEventExps(ctx, 10000)
	if err != nil || len(ids) == 0 {
		return 0, err
	}
	var n int64
	err = d.QueryRowContext(ctx, `SELECT COUNT(*) FROM blackboard_events WHERE exploration_id = ANY($1::bigint[])`, ids).Scan(&n)
	return n, err
}

// PurgeOrphanBlackboardState deletes historical orphan rows from un-FK'd
// blackboard tables whose parent exploration has already been deleted.
// Live and retained terminal explorations are never touched.
func (d *DB) PurgeOrphanBlackboardState(ctx context.Context, batch int) (OrphanBlackboardPurgeResult, error) {
	var out OrphanBlackboardPurgeResult
	if d == nil {
		return out, nil
	}
	if batch <= 0 {
		batch = defaultRetentionBatch
	}
	purgeTable := func(table, keyCol string) (int64, error) {
		var total int64
		for {
			if err := ctx.Err(); err != nil {
				return total, err
			}
			q := fmt.Sprintf(`DELETE FROM %s WHERE %s IN (
  SELECT t.%s FROM %s t
  WHERE NOT EXISTS (SELECT 1 FROM explorations x WHERE x.id = t.exploration_id)
  LIMIT %d
)`, table, keyCol, keyCol, table, batch)
			res, err := d.ExecContext(ctx, q)
			if err != nil {
				return total, fmt.Errorf("清理孤儿 %s: %w", table, err)
			}
			n, err := res.RowsAffected()
			if err != nil {
				return total, err
			}
			total += n
			if n < int64(batch) {
				return total, nil
			}
		}
	}
	purgeEventsByIndex := func() (int64, error) {
		var total int64
		for {
			if err := ctx.Err(); err != nil {
				return total, err
			}
			orphanExps, err := d.findOrphanBlackboardEventExps(ctx, 200)
			if err != nil {
				return total, fmt.Errorf("扫描孤儿 blackboard_events: %w", err)
			}
			if len(orphanExps) == 0 {
				return total, nil
			}
			for {
				if err := ctx.Err(); err != nil {
					return total, err
				}
				res, err := d.ExecContext(ctx, fmt.Sprintf(`DELETE FROM blackboard_events WHERE ctid IN (
  SELECT ctid FROM blackboard_events WHERE exploration_id = ANY($1::bigint[]) LIMIT %d
)`, batch), orphanExps)
				if err != nil {
					return total, fmt.Errorf("清理孤儿 blackboard_events: %w", err)
				}
				n, err := res.RowsAffected()
				if err != nil {
					return total, err
				}
				total += n
				if n < int64(batch) {
					break
				}
			}
		}
	}
	var err error
	if out.Outbox, err = purgeTable("blackboard_outbox", "id"); err != nil {
		return out, err
	}
	if out.Events, err = purgeEventsByIndex(); err != nil {
		return out, err
	}
	if out.Operations, err = purgeTable("blackboard_operations", "id"); err != nil {
		return out, err
	}
	if out.Versions, err = purgeTable("blackboard_versions", "exploration_id"); err != nil {
		return out, err
	}
	if out.Watermarks, err = purgeTable("observer_watermarks", "ctid"); err != nil {
		return out, err
	}
	var reg *string
	if rerr := d.QueryRowContext(ctx, `SELECT to_regclass('content_artifacts')::text`).Scan(&reg); rerr == nil && reg != nil && *reg != "" {
		if out.Artifacts, err = purgeTable("content_artifacts", "ctid"); err != nil {
			return out, err
		}
	}
	return out, nil
}
