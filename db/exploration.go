package db

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// ErrIntentStateConflict marks a failed compare-and-set transition. Callers use
// it to distinguish an expected control race (HTTP 409) from a storage failure.
var ErrIntentStateConflict = errors.New("intent state changed concurrently")

// ErrInvalidMainSessionDelete marks an attempt to delete the implicit base
// main-agent session (seq <= 0), which is always retained for each task.
var ErrInvalidMainSessionDelete = errors.New("base main session cannot be deleted")

// utf8Clean makes a string safe for a PostgreSQL text column. It (1) replaces
// invalid UTF-8 byte sequences with U+FFFD and (2) strips NUL (0x00) bytes.
// Tool output (nmap/curl/… stdout) can carry raw/truncated bytes that PostgreSQL's
// UTF8 encoding rejects ("invalid byte sequence for encoding UTF8"); without this
// the INSERT fails and the activity record is silently lost. NUL is *valid* UTF-8
// (U+0000) so ToValidUTF8 leaves it in place, yet PostgreSQL text still rejects it
// (SQLSTATE 22021) — so it must be removed separately. JSONB columns need the
// separate jsonbClean below: json.Marshal encodes a NUL as the escape backslash-u-0000,
// which the text-type json accepts but jsonb rejects (SQLSTATE 22P05).
func utf8Clean(s string) string {
	if strings.IndexByte(s, 0) >= 0 {
		s = strings.ReplaceAll(s, "\x00", "")
	}
	return strings.ToValidUTF8(s, "�")
}

// jsonbClean makes marshaled JSON safe for a PostgreSQL jsonb column. json.Marshal
// faithfully encodes a NUL byte (U+0000) as the 6-byte escape sequence \u0000; the
// json type stores it, but jsonb rejects it with "unsupported Unicode escape
// sequence" (SQLSTATE 22P05). Captured HTTP/tool bytes can carry NULs, so drop the
// escape — this also covers NULs nested inside json.RawMessage fields, which are
// copied verbatim into the output. Only a *real* escape is stripped: a \u0000 is
// genuine when preceded by an even number of backslashes, so an escaped-backslash
// run such as \\u0000 (the literal text u0000) is left intact.
func jsonbClean(b []byte) []byte {
	if !bytes.Contains(b, []byte("\\u0000")) {
		return b
	}
	out := make([]byte, 0, len(b))
	bs := 0 // consecutive backslashes already emitted before position i
	for i := 0; i < len(b); i++ {
		if b[i] == '\\' && bs%2 == 0 && i+5 < len(b) &&
			b[i+1] == 'u' && b[i+2] == '0' && b[i+3] == '0' && b[i+4] == '0' && b[i+5] == '0' {
			i += 5 // skip the whole \u0000
			bs = 0
			continue
		}
		if b[i] == '\\' {
			bs++
		} else {
			bs = 0
		}
		out = append(out, b[i])
	}
	return out
}

// Node is a typed reasoning node (= old task_nodes). kind ∈ goal|intent|finding|hint.
type Node struct {
	Schedule            *IntentScheduleExplanation `json:"schedule,omitempty"` // transient candidate explanation; not a stored column
	EvidenceState       *EvidenceState             `json:"evidence_state,omitempty"`
	RequiresMissing     []map[string]any           `json:"requires_missing,omitempty"`
	LogicalSessionID    string                     `json:"logical_session_id,omitempty"`
	ExecutionGeneration int64                      `json:"execution_generation,omitempty"`
	ContentVersion      int64                      `json:"content_version"`
	FindingID           int64                      `json:"finding_id,omitempty"` // populated by finding-aware reads; never inferred from ID
	FindingNodeID       int64                      `json:"finding_node_id,omitempty"`
	TrafficCount        int                        `json:"traffic_count,omitempty"`
	ID                  int64                      `json:"id"`
	Kind                string                     `json:"kind"`
	Payload             json.RawMessage            `json:"payload"`
	Priority            int                        `json:"priority"`
	State               string                     `json:"state"`
	Origin              string                     `json:"origin,omitempty"`
	Owner               string                     `json:"owner,omitempty"`
	BlockedReason       string                     `json:"blocked_reason,omitempty"`
	DeleteReason        string                     `json:"delete_reason,omitempty"` // 仅意图假删除(state='deleted')时非空
	SemanticOutcome     string                     `json:"semantic_outcome,omitempty"`
	SemanticNote        string                     `json:"semantic_note,omitempty"`
	IsRefuted           bool                       `json:"is_refuted,omitempty"`
	UnlockHint          string                     `json:"unlock_hint,omitempty"`
	FoldedSummary       string                     `json:"folded_summary,omitempty"`
	BranchRootID        int64                      `json:"branch_root_id,omitempty"`
	IsStale             bool                       `json:"is_stale,omitempty"`
	StaleReason         string                     `json:"stale_reason,omitempty"`
	Anchors             []int64                    `json:"anchors,omitempty"`
	// FindingStatus 是 findings.status 的只读投影（仅 kind=finding 且由
	// populateFindingStatuses 填充）。节点自身 state 只有 confirmed/dismissed/
	// ruled_out/open_proof_gap 四态，无法区分 report_finding 产生的 pending 与真正
	// 人工确认；播报板和探索链路要按这个字段决定是否把一条 finding 当漏洞展示。
	FindingStatus string    `json:"finding_status,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
	SourceTaskID  int64     `json:"source_task_id,omitempty"`
	Inherited     bool      `json:"inherited,omitempty"`
}

// Activity is one worker execution step (= old task_activity).
type Activity struct {
	ID        int64           `json:"id"`
	NodeID    *int64          `json:"node_id,omitempty"`
	Worker    string          `json:"worker,omitempty"`
	Kind      string          `json:"kind,omitempty"`
	Tool      string          `json:"tool,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	IsError   bool            `json:"is_error"`
	Summary   string          `json:"summary,omitempty"`
	Detail    string          `json:"-"` // full blob; lazy-loaded, omitted from list payloads
	Metadata  json.RawMessage `json:"metadata,omitempty"`
	CreatedAt time.Time       `json:"created_at"`
	// Token usage — set only on the terminal kind='result' record; nil elsewhere.
	InputTokens      *int  `json:"input_tokens,omitempty"`
	OutputTokens     *int  `json:"output_tokens,omitempty"`
	CacheReadTokens  *int  `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens *int  `json:"cache_write_tokens,omitempty"`
	SourceTaskID     int64 `json:"source_task_id,omitempty"`
	Inherited        bool  `json:"inherited,omitempty"`
	// MainSeg is the main-agent conversation segment (nil for non-mainagent rows;
	// nil/0 == the original session). Lets the UI route a mainagent row to its segment.
	MainSeg *int `json:"main_seg,omitempty"`
	// SlotNo is the worker slot (work#N) that produced this row. nil = legacy row
	// before slot attribution existed. Set for user/chat rows too, which is why it
	// cannot be derived from Worker alone.
	SlotNo *int `json:"slot_no,omitempty"`
}

// TokenUsage is a per-worker token aggregate (TokenStatsByWorker).
type TokenUsage struct {
	Worker           string `json:"worker"`
	InputTokens      int    `json:"input_tokens"`
	OutputTokens     int    `json:"output_tokens"`
	CacheReadTokens  int    `json:"cache_read_tokens"`
	CacheWriteTokens int    `json:"cache_write_tokens"`
}

// SessionTokenUsage is the authoritative completed-run total for one task UI
// session. Worker sessions are keyed by intent rather than the reusable work#N
// executor name, so retries and reassignment remain attached to the same row.
type SessionTokenUsage struct {
	Session          string `json:"session"`
	InputTokens      int    `json:"input_tokens"`
	OutputTokens     int    `json:"output_tokens"`
	CacheReadTokens  int    `json:"cache_read_tokens"`
	CacheWriteTokens int    `json:"cache_write_tokens"`
}

// DailyTokenBucket is one day's global token aggregate across all tasks.
type DailyTokenBucket struct {
	Day             string `json:"day"` // "YYYY-MM-DD"
	InputTokens     int    `json:"input_tokens"`
	OutputTokens    int    `json:"output_tokens"`
	CacheReadTokens int    `json:"cache_read_tokens"`
}

// TokenDailyAll aggregates token consumption by calendar day (UTC) for the
// past `days` days across all explorations. Only kind='result' rows carry token
// counts (the terminal per-run summary), so there is no double-counting.
func (d *DB) TokenDailyAll(days int) ([]DailyTokenBucket, error) {
	if days <= 0 {
		days = 30
	}
	rows, err := d.Query(`
		SELECT TO_CHAR(DATE_TRUNC('day', created_at AT TIME ZONE 'UTC'), 'YYYY-MM-DD') AS day,
		       COALESCE(SUM(input_tokens), 0),
		       COALESCE(SUM(output_tokens), 0),
		       COALESCE(SUM(cache_read_tokens), 0)
		FROM activity
		WHERE kind = 'result'
		  AND created_at >= NOW() - ($1 * INTERVAL '1 day')
		GROUP BY day
		ORDER BY day`, days)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DailyTokenBucket
	for rows.Next() {
		var b DailyTokenBucket
		if err := rows.Scan(&b.Day, &b.InputTokens, &b.OutputTokens, &b.CacheReadTokens); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// ExplorationStore is a handle onto one exploration's reasoning graph + activity.
type ExplorationStore struct {
	db    *DB
	expID int64
}

// CreateExploration creates a new exploration root and returns its id.
func (d *DB) CreateExploration(description, goal string) (int64, error) {
	var id int64
	err := d.QueryRow(`INSERT INTO explorations(description, goal) VALUES ($1, $2) RETURNING id`, description, goal).Scan(&id)
	return id, err
}

// Exploration returns a handle bound to an exploration id.
func (d *DB) Exploration(id int64) *ExplorationStore { return &ExplorationStore{db: d, expID: id} }

func (s *ExplorationStore) ID() int64 { return s.expID }

// Root returns the exploration's description and goal.
func (s *ExplorationStore) Root() (description, goal string, err error) {
	var d sql.NullString
	err = s.db.QueryRow(`SELECT description, goal FROM explorations WHERE id=$1`, s.expID).Scan(&d, &goal)
	return d.String, goal, err
}

// AddNode writes a typed reasoning node with optional anchors to asset ids.
func (s *ExplorationStore) AddNode(kind string, payload map[string]any, priority int, state, origin string, anchors []int64) (int64, error) {
	raw, err := marshalNodePayload(kind, payload)
	if err != nil {
		return 0, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var id int64
	if err := tx.QueryRow(`
INSERT INTO exploration_nodes(exploration_id, kind, payload, priority, state, origin)
VALUES ($1, $2, $3, $4, $5, $6) RETURNING id`,
		s.expID, kind, string(raw), priority, state, origin).Scan(&id); err != nil {
		return 0, err
	}
	for _, a := range anchors {
		if _, err := tx.Exec(`INSERT INTO exploration_anchors(node_id, asset_id) VALUES ($1,$2) ON CONFLICT DO NOTHING`, id, a); err != nil {
			return 0, err
		}
	}
	return id, tx.Commit()
}

// AddIntent is a convenience: an open intent.
func (s *ExplorationStore) AddIntent(payload map[string]any, priority int, anchors []int64, origin string) (int64, error) {
	if err := s.validateStoredRequires(payload); err != nil {
		return 0, err
	}
	if origin == "" {
		origin = "planner"
	}
	if goalID, err := intentPayloadGoalID(payload); err != nil {
		return 0, err
	} else if goalID > 0 {
		// A payload goal_id without an edge would be an unlinked "goal" claim.
		return s.AddIntentGraph(payload, priority, anchors, origin, nil)
	}
	ensureIntentGoalDisposition(payload, origin)
	// requires 未满足的意图直接以 waiting 落库：让它以 open 创建再等下一轮
	// 收回，会给 frontier 一个可领取的窗口（见 HoloCell 休眠孢子）。
	state, err := s.initialIntentState(payload)
	if err != nil {
		return 0, err
	}
	if state == StateIntentWaiting {
		return s.addWaitingNode(payload, priority, origin, anchors)
	}
	return s.AddNode("intent", payload, priority, state, origin, anchors)
}

// addWaitingNode creates a waiting intent with a real time stamp in one
// transaction (AddNode cannot express payload mutation, and writing a boolean
// placeholder for waiting_since would make every downstream age calculation
// read nonsense).
func (s *ExplorationStore) addWaitingNode(payload map[string]any, priority int, origin string, anchors []int64) (int64, error) {
	raw, err := marshalNodePayload(KindIntent, payload)
	if err != nil {
		return 0, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var id int64
	if err := tx.QueryRow(`INSERT INTO exploration_nodes(exploration_id, kind, payload, priority, state, origin)
VALUES ($1,'intent', jsonb_set($2::jsonb,'{waiting_since}',to_jsonb(now())), $3,$4,$5) RETURNING id`,
		s.expID, string(raw), priority, StateIntentWaiting, origin).Scan(&id); err != nil {
		return 0, err
	}
	for _, a := range anchors {
		if _, err := tx.Exec(`INSERT INTO exploration_anchors(node_id, asset_id) VALUES ($1,$2) ON CONFLICT DO NOTHING`, id, a); err != nil {
			return 0, err
		}
	}
	return id, tx.Commit()
}

// initialIntentState 在事务外判定新意图的初始状态（AddIntent 的无 goal 分支用）。
func (s *ExplorationStore) initialIntentState(payload map[string]any) (string, error) {
	if _, ok := payload["requires"]; !ok {
		return "open", nil
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	ready, err := s.intentReady(raw)
	if err != nil {
		return "", err
	}
	if ready {
		return "open", nil
	}
	return StateIntentWaiting, nil
}

// IntentEdge is one lineage edge written atomically with a new intent. A zero
// From or To refers to the intent being created (the id does not exist yet).
// `from=0` means "new intent -> To" (e.g. uses/depends_on); `to=0` means
// "From -> new intent" (e.g. derived_from/spawns).
type IntentEdge struct {
	From int64
	Rel  string
	To   int64
}

// ensureIntentGoalDisposition labels internal no-goal intents so drift
// diagnostics can distinguish silent drift from deliberate exploration. The
// planner tool enforces the same distinction for its own writes.
func ensureIntentGoalDisposition(payload map[string]any, origin string) {
	if payload == nil {
		return
	}
	if _, ok := payload["goal_id"]; ok {
		return
	}
	if _, ok := payload["goal_unlinked_reason"]; ok {
		return
	}
	switch origin {
	case "seed":
		payload["goal_unlinked_reason"] = "seed"
	case "human":
		payload["goal_unlinked_reason"] = "human_direct"
	}
}

// intentPayloadGoalID parses the payload goal id without silently accepting a
// malformed value (pid() elsewhere treats "goal-5" as 0). nil/absent = no goal.
func intentPayloadGoalID(payload map[string]any) (int64, error) {
	if payload == nil {
		return 0, nil
	}
	value, ok := payload["goal_id"]
	if !ok || value == nil {
		return 0, nil
	}
	var id int64
	switch v := value.(type) {
	case int64:
		id = v
	case int:
		id = int64(v)
	case float64:
		if math.Trunc(v) != v {
			return 0, fmt.Errorf("goal_id 必须是整数")
		}
		id = int64(v)
	case json.Number:
		n, err := v.Int64()
		if err != nil {
			return 0, fmt.Errorf("goal_id 必须是整数: %w", err)
		}
		id = n
	case string:
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		if err != nil {
			return 0, fmt.Errorf("goal_id 必须是正整数")
		}
		id = n
	default:
		return 0, fmt.Errorf("goal_id 必须是整数")
	}
	if id <= 0 {
		return 0, fmt.Errorf("goal_id 必须是正整数")
	}
	return id, nil
}

// linkIntentToGoalTx validates that goalID is this exploration's open goal and
// writes goal --spawns--> intent in the caller's transaction. It locks the goal
// FOR SHARE so a concurrent prove_goal cannot flip it to met between validation
// and edge insert.
func (s *ExplorationStore) linkIntentToGoalTx(tx *sql.Tx, goalID, intentID int64) error {
	if goalID <= 0 || intentID <= 0 {
		return fmt.Errorf("goal_id 和 intent_id 必须为正")
	}
	var state string
	err := tx.QueryRow(`SELECT state FROM exploration_nodes
WHERE id=$1 AND exploration_id=$2 AND kind='goal' FOR SHARE`, goalID, s.expID).Scan(&state)
	if err == sql.ErrNoRows {
		return fmt.Errorf("goal %d 不是本任务的目标", goalID)
	}
	if err != nil {
		return err
	}
	if state != "open" {
		return fmt.Errorf("目标 %d 当前状态是 %q：新意图只能服务未达成(open)的目标", goalID, state)
	}
	var exists bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM exploration_nodes
WHERE id=$1 AND exploration_id=$2 AND kind='intent')`, intentID, s.expID).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("意图 %d 不存在于本任务", intentID)
	}
	_, err = tx.Exec(`INSERT INTO exploration_edges(exploration_id,src_id,rel,dst_id)
VALUES($1,$2,$3,$4) ON CONFLICT (exploration_id,src_id,rel,dst_id) DO NOTHING`, s.expID, goalID, RelSpawns, intentID)
	return err
}

// AddIntentGraph creates an intent node, its asset anchors and every lineage edge
// in one transaction. Creating the node first and then best-effort linking left a
// window where a worker could claim an open intent before its goal/parent/dependency
// edges existed — the frontier then saw an unblocked intent that was supposed to
// wait, and the graph silently missed lineage when a later Link failed.
func (s *ExplorationStore) AddIntentGraph(payload map[string]any, priority int, anchors []int64, origin string, edges []IntentEdge) (int64, error) {
	if err := s.validateStoredRequires(payload); err != nil {
		return 0, err
	}
	if origin == "" {
		origin = "planner"
	}
	goalID, err := intentPayloadGoalID(payload)
	if err != nil {
		return 0, err
	}
	ensureIntentGoalDisposition(payload, origin)

	if err := validateIntentSpawnsEdges(goalID, edges); err != nil {
		return 0, err
	}

	raw, err := marshalNodePayload(KindIntent, payload)
	if err != nil {
		return 0, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	id, err := s.insertIntentGraphTx(tx, payload, string(raw), priority, goalID, anchors, origin, edges)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return id, nil
}

func (s *ExplorationStore) insertIntentGraphTx(tx *sql.Tx, payload map[string]any, raw string, priority int, goalID int64, anchors []int64, origin string, edges []IntentEdge) (int64, error) {
	var id int64
	// 初始状态由权威谓词在 SQL 里判定：requires 全部满足=open，否则=waiting。
	// 与 AddIntent 的无 goal 分支共用同一 predicate，避免两处口径漂移。
	if err := tx.QueryRow(`
INSERT INTO exploration_nodes(exploration_id, kind, payload, priority, state, origin)
SELECT $1,'intent',
       CASE WHEN ready THEN $2::jsonb
            ELSE jsonb_set($2::jsonb,'{waiting_since}',to_jsonb(now())) END,
       $3,
       CASE WHEN ready THEN 'open' ELSE 'waiting' END,
       $4
FROM (SELECT blackboard_intent_ready($2::jsonb,$1) AS ready) r
RETURNING id`,
		s.expID, raw, priority, origin).Scan(&id); err != nil {
		return 0, err
	}
	for _, a := range anchors {
		if _, err := tx.Exec(`INSERT INTO exploration_anchors(node_id, asset_id) VALUES ($1,$2) ON CONFLICT DO NOTHING`, id, a); err != nil {
			return 0, err
		}
	}
	if goalID > 0 {
		if err := s.linkIntentToGoalTx(tx, goalID, id); err != nil {
			return 0, err
		}
	}
	for _, e := range edges {
		if e.Rel == RelSpawns && e.To == 0 {
			continue // handled above and validated against goal_id
		}
		from, to := e.From, e.To
		if from == 0 {
			from = id
		}
		if to == 0 {
			to = id
		}
		if from <= 0 || to <= 0 || strings.TrimSpace(e.Rel) == "" {
			return 0, fmt.Errorf("invalid intent edge %+v", e)
		}
		if _, err := tx.Exec(`INSERT INTO exploration_edges(exploration_id, src_id, rel, dst_id)
VALUES ($1,$2,$3,$4) ON CONFLICT (exploration_id, src_id, rel, dst_id) DO NOTHING`,
			s.expID, from, e.Rel, to); err != nil {
			return 0, err
		}
	}
	if err := s.linkIntentLeadsTx(tx, id, optionalLeadIDs(payload)); err != nil {
		return 0, err
	}
	return id, nil
}

// AddGoal writes a goal node (state open).
func (s *ExplorationStore) AddGoal(payload map[string]any, origin string) (int64, error) {
	return s.AddNode("goal", payload, 0, "open", origin, nil)
}

// OriginFactID returns this exploration's root fact id — the KindFact node with
// state='origin' seeded at task creation (the task root). Every intent traces
// back to it. Returns 0 (no error) when none exists (legacy explorations created
// under the old 'begin' root, or none yet).
func (s *ExplorationStore) OriginFactID() (int64, error) {
	var id int64
	err := s.db.QueryRow(`SELECT id FROM exploration_nodes WHERE exploration_id=$1 AND kind='fact' AND state='origin' ORDER BY id LIMIT 1`, s.expID).Scan(&id)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	return id, err
}

// Anchor records a node→asset reference edge (many-to-many): it captures which
// global assets an exploration node touched, as lineage/provenance. The asset
// graph itself is global and shared — anchoring no longer gates visibility (any
// task may read any asset via search); it only preserves the reasoning trail.
// Idempotent.
func (s *ExplorationStore) Anchor(nodeID, assetID int64) error {
	if nodeID <= 0 || assetID <= 0 {
		return nil
	}
	_, err := s.db.Exec(`INSERT INTO exploration_anchors(node_id, asset_id) VALUES ($1,$2) ON CONFLICT DO NOTHING`, nodeID, assetID)
	return err
}

// NodeAnchors returns the sorted asset IDs anchored to nodeID.
func (s *ExplorationStore) NodeAnchors(nodeID int64) ([]int64, error) {
	if s == nil || s.db == nil || nodeID <= 0 {
		return nil, nil
	}
	rows, err := s.db.Query(`SELECT asset_id FROM exploration_anchors WHERE node_id=$1 ORDER BY asset_id`, nodeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// HasFactWithPayloadKey reports whether this exploration already contains a fact
// whose payload[key] equals value (used for idempotent 0-Token knowledge sources).
func (s *ExplorationStore) HasFactWithPayloadKey(key, value string) (bool, error) {
	if s == nil || s.db == nil || strings.TrimSpace(key) == "" || strings.TrimSpace(value) == "" {
		return false, nil
	}
	var exists bool
	err := s.db.QueryRow(`SELECT EXISTS(
  SELECT 1 FROM exploration_nodes
  WHERE exploration_id=$1 AND kind='fact' AND payload->>$2 = $3
)`, s.expID, key, value).Scan(&exists)
	return exists, err
}

// CountFactsByOrigin returns how many fact nodes in this exploration were
// written by the given origin (used to enforce per-task knowledge source caps).
func (s *ExplorationStore) CountFactsByOrigin(origin string) (int, error) {
	if s == nil || s.db == nil || strings.TrimSpace(origin) == "" {
		return 0, nil
	}
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM exploration_nodes
WHERE exploration_id=$1 AND kind='fact' AND origin=$2`, s.expID, origin).Scan(&n)
	return n, err
}

// Link adds a typed exploration edge (idempotent).
func (s *ExplorationStore) Link(from int64, rel string, to int64) error {
	if rel == RelContradicts || rel == RelSupersedes {
		return s.LinkEvidenceRelation(from, rel, to)
	}
	_, err := s.db.Exec(`
INSERT INTO exploration_edges(exploration_id, src_id, rel, dst_id) VALUES ($1,$2,$3,$4)
ON CONFLICT (exploration_id, src_id, rel, dst_id) DO NOTHING`, s.expID, from, rel, to)
	return err
}

// Unlink 删除一条边（不存在时不算错误）。
func (s *ExplorationStore) Unlink(from int64, rel string, to int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := GraphOperationTx(tx, s.expID, "unlink", fmt.Sprintf("%d --%s--> %d", from, rel, to)); err != nil {
		return err
	}
	var provedGoals []int64
	if rel == RelProves {
		var err error
		provedGoals, err = GoalsProvedByTx(tx, s.expID, []int64{from})
		if err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`DELETE FROM exploration_edges WHERE exploration_id=$1 AND src_id=$2 AND rel=$3 AND dst_id=$4`, s.expID, from, rel, to); err != nil {
		return err
	}
	if rel == RelProves && len(provedGoals) > 0 {
		if _, err := RecomputeGoalIDsProofTx(tx, s.expID, provedGoals, []int64{from}, "proves_unlinked"); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// LinkIntentSource 给一条**已存在**的意图补「派生自哪条来源节点」的血缘边（对齐 add_intent：
// 支持 fact/finding/foothold/credential/ad_object/cloud_object，含直接关联上游任务继承的节点）。
//
// 为什么需要它：add_intent 的 parent_ids 是可选参数，模型漏传时意图会落到「兜底连任务
// 起点」的分支——图上看起来连着，实际丢掉了真实因果链，后续 planner 读到的 parents 只有
// origin，就以为这条方向是从起点凭空派生的。这个入口让漏传的血缘可以补回来，而不是只能
// 重派一条意图（重派会丢掉已经跑出来的产出）。
//
// 当来源是据点(foothold)/凭据(credential)时，与 add_intent 一致同时补一条 uses 边；
// 补上真实来源后会删掉 origin 兜底边：同时连起点和真实来源，图上反而更乱，也让
// 「这条方向从哪来」重新变得不可读。
func (s *ExplorationStore) LinkIntentSource(intentID, sourceID int64) (bool, error) {
	if intentID <= 0 || sourceID <= 0 {
		return false, nil
	}
	var kind string
	if err := s.db.QueryRow(`SELECT kind FROM exploration_nodes
WHERE id=$1 AND exploration_id=$2`, intentID, s.expID).Scan(&kind); err != nil {
		if err == sql.ErrNoRows {
			return false, fmt.Errorf("意图 %d 不存在于本任务", intentID)
		}
		return false, err
	}
	if kind != KindIntent {
		return false, fmt.Errorf("节点 %d 是 %q，不是意图", intentID, kind)
	}
	srcNode, err := s.GetNodeWithSources(sourceID)
	if err != nil {
		return false, err
	}
	if srcNode == nil {
		return false, fmt.Errorf("来源 %d 不存在于本任务或直接关联任务", sourceID)
	}
	switch srcNode.Kind {
	case KindFact, KindFinding, KindFoothold, KindCredential, KindADObject, KindCloudObject:
	default:
		return false, fmt.Errorf("来源 %d 是 %q 节点：意图只能锚在事实(fact)/漏洞(finding)/据点(foothold)/凭据(credential)/AD对象(ad_object)/云对象(cloud_object)上", sourceID, srcNode.Kind)
	}
	res, err := s.db.Exec(`INSERT INTO exploration_edges(exploration_id, src_id, rel, dst_id)
VALUES ($1,$2,$3,$4) ON CONFLICT DO NOTHING`, s.expID, sourceID, RelDerivedFrom, intentID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if srcNode.Kind == KindFoothold || srcNode.Kind == KindCredential {
		ures, uerr := s.db.Exec(`INSERT INTO exploration_edges(exploration_id, src_id, rel, dst_id)
VALUES ($1,$2,$3,$4) ON CONFLICT DO NOTHING`, s.expID, intentID, RelUses, sourceID)
		if uerr != nil {
			return false, uerr
		}
		if un, uerr := ures.RowsAffected(); uerr == nil && un > 0 {
			n += un
		}
	}
	if origin, oerr := s.OriginFactID(); oerr == nil && origin > 0 && origin != sourceID {
		_ = s.Unlink(origin, RelDerivedFrom, intentID)
	}
	if err := s.LinkIntentLeads(intentID, nil); err != nil {
		return n > 0, err
	}
	return n > 0, nil
}

// LinkAttrs 与 Link 是同一条幂等边，额外带 attrs（目前只有 AD 的 can 边用：{"rights":[…]}"）。
//
// 已存在则**覆盖** attrs：多条权限合并成一条边时的并集在 Go 侧算好（见 server/ad_import.go），
// 这里不做 SQL 里的 jsonb 数组并集——那种表达式没人能在 review 时一眼看懂。
func (s *ExplorationStore) LinkAttrs(from int64, rel string, to int64, attrs map[string]any) error {
	if rel == RelContradicts || rel == RelSupersedes {
		return s.LinkEvidenceRelation(from, rel, to)
	}
	raw, _ := json.Marshal(attrs)
	_, err := s.db.Exec(`
INSERT INTO exploration_edges(exploration_id, src_id, rel, dst_id, attrs) VALUES ($1,$2,$3,$4,$5)
ON CONFLICT (exploration_id, src_id, rel, dst_id) DO UPDATE SET attrs=EXCLUDED.attrs`, s.expID, from, rel, to, string(raw))
	return err
}

// FindNodeByPayload 在本探索内按 payload 里某一个键的值找一条节点（找不到返回 0，不是错误）。
//
// AD 用 payload.sid、云上用 payload.key——身份键的**键名**不同，机制是一回事：身份是
// 跨枚举稳定、可查回来的东西，导入的「同一条对象复用节点」就靠它。打在 payload 上而不是
// 名字上：名字会变（改名、换写法），身份不会。
//
// field 只允许字母数字下划线：它拼进 SQL 的 -> 路径里，参数化不了（那是标识符不是值）。
// 调用方传的都是代码里的常量，这里再挡一道，免得将来有人把用户输入接进来。
func (s *ExplorationStore) FindNodeByPayload(kind, field, value string) (int64, error) {
	if value == "" || field == "" {
		return 0, nil
	}
	for _, r := range field {
		if !(r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')) {
			return 0, fmt.Errorf("非法的 payload 字段名 %q", field)
		}
	}
	var id int64
	err := s.db.QueryRow(`SELECT id FROM exploration_nodes
WHERE exploration_id=$1 AND kind=$2 AND payload->>$3=$4 ORDER BY id LIMIT 1`,
		s.expID, kind, field, value).Scan(&id)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	return id, err
}

// FindADNodeBySID 在本探索内按 payload.sid 找一条 AD 对象节点（FindNodeByPayload 的特例）。
func (s *ExplorationStore) FindADNodeBySID(sid string) (int64, error) {
	return s.FindNodeByPayload(KindADObject, "sid", sid)
}

// SetNodePayload 覆盖一条节点的 payload（限定 kind，避免误写别的类型）。AD 重导入用它把
// 对象的最新属性刷上去——节点的身份是 SID，属性是会变的（改名、启用/禁用、换了所属组）。
func (s *ExplorationStore) SetNodePayload(id int64, kind string, payload map[string]any) error {
	raw, _ := json.Marshal(payload)
	_, err := s.db.Exec(`UPDATE exploration_nodes SET payload=$1 WHERE id=$2 AND exploration_id=$3 AND kind=$4`,
		string(raw), id, s.expID, kind)
	return err
}

// SetIntentValidatedAssets 记录一条 verify 意图实际验证过哪些资产。
//
// verify 意图可以绑定多个资产，但一次运行往往只验证了其中一部分：收尾时把真实
// 验证过的资产集合写进 payload，覆盖矩阵据此只给这些资产记「已测」——
// 否则一条意图绑 5 个资产、只测了 1 个，矩阵会把 5 个都算成该风险类已覆盖。
func (s *ExplorationStore) SetIntentValidatedAssets(id int64, assets []int64) error {
	if id <= 0 {
		return fmt.Errorf("invalid intent id")
	}
	var raw []byte
	if err := s.db.QueryRow(`SELECT payload FROM exploration_nodes
WHERE id=$1 AND exploration_id=$2 AND kind='intent'`, id, s.expID).Scan(&raw); err != nil {
		return err
	}
	payload := map[string]any{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &payload); err != nil {
			return fmt.Errorf("decode intent payload: %w", err)
		}
	}
	payload["validated_asset_ids"] = assets
	return s.SetNodePayload(id, KindIntent, payload)
}

// SingleOpenGoal returns the task's only open goal id, or 0 when there are zero
// or several. Callers use it to auto-attach a new intent to the obvious goal, and
// to stay silent (no guessing) when the choice is ambiguous.
func (s *ExplorationStore) SingleOpenGoal() (int64, error) {
	rows, err := s.db.Query(`SELECT id FROM exploration_nodes
WHERE exploration_id=$1 AND kind='goal' AND state='open' ORDER BY id LIMIT 2`, s.expID)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return 0, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(ids) == 1 {
		return ids[0], nil
	}
	return 0, nil
}

// LinkIntentToGoal writes goal --spawns--> intent — the 目标分解 axis of the
// lineage (which goal this direction serves). It is deliberately separate from
// the knowledge axis (fact/finding --derived_from--> intent): both coexist.
// Validates that the goal is this task's open goal in the same transaction that
// writes the edge. Returns false (no error) when either id is 0.
func (s *ExplorationStore) LinkIntentToGoal(goalID, intentID int64) (bool, error) {
	if goalID <= 0 || intentID <= 0 {
		return false, nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if err := s.linkIntentToGoalTx(tx, goalID, intentID); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// SetNodeState updates any node's state (never deletes). content_version bumps
// so a folded member's state flip invalidates its digest's cached body (§5.3).
func (s *ExplorationStore) SetNodeState(id int64, state string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE exploration_nodes SET state=$1, blocked_reason=NULL, content_version=content_version+1 WHERE id=$2 AND exploration_id=$3`, state, id, s.expID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		// 据点/凭据掉线、事实被推翻时，依赖它的证明必须同事务复验；
		// 状态变回可用时复验也会保留原证明（无事发生）。
		if _, err := RecomputeGoalProofTx(tx, s.expID, []int64{id}, "node_state_"+state); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// UpdateGoalPayload rewrites a goal node's payload text (and optional vulnclass);
// scoped to kind='goal' so it can never mutate an intent/fact by id. Editing a
// met goal reopens it to 'open' and bumps content_version so planners/projections
// re-evaluate it. Returns an error if no such goal exists in this exploration.
func (s *ExplorationStore) UpdateGoalPayload(id int64, text, vulnclass string) error {
	payload := map[string]any{"text": text}
	if vulnclass != "" {
		payload["vulnclass"] = vulnclass
	}
	raw, _ := json.Marshal(payload)
	res, err := s.db.Exec(`UPDATE exploration_nodes SET payload=$1, state=CASE WHEN state='met' THEN 'open' ELSE state END, content_version=content_version+1 WHERE id=$2 AND exploration_id=$3 AND kind='goal'`, string(raw), id, s.expID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("目标不存在")
	}
	return nil
}

// DeleteGoal hard-deletes a goal node; scoped to kind='goal' so it can never drop
// an intent/fact by id. The edges (spawns) and anchors reference it with ON DELETE
// CASCADE, so they go with it; activity.node_id is ON DELETE SET NULL. Returns an
// error if no such goal exists in this exploration.
func (s *ExplorationStore) DeleteGoal(id int64) error {
	res, err := s.db.Exec(`DELETE FROM exploration_nodes WHERE id=$1 AND exploration_id=$2 AND kind='goal'`, id, s.expID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("目标不存在")
	}
	return nil
}

// ConsumeHint marks one ACTIVE hint as consumed, optionally recording why it was
// adopted (note → payload.consume_note). Scoped to kind/state in SQL so a stale or
// cross-kind id can never flip an intent/fact; returns changed=false (no error) when
// there was nothing to consume — callers treat that as an idempotent skip.
func (s *ExplorationStore) ConsumeHint(id int64, note string) (bool, error) {
	note = utf8Clean(strings.TrimSpace(note))
	res, err := s.db.Exec(`UPDATE exploration_nodes
SET state=$1, content_version=content_version+1,
    payload = CASE WHEN $4 = '' THEN payload
                   ELSE payload || jsonb_build_object('consume_note', $4::text) END
WHERE id=$2 AND exploration_id=$3 AND kind='hint' AND state=$5`, StateHintConsumed, id, s.expID, note, StateHintActive)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// DeleteHint hard-deletes a hint node; scoped to kind='hint' so an id collision can
// never drop an intent/fact. Edges/anchors cascade as with goals.
func (s *ExplorationStore) DeleteHint(id int64) error {
	res, err := s.db.Exec(`DELETE FROM exploration_nodes WHERE id=$1 AND exploration_id=$2 AND kind='hint'`, id, s.expID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("提示不存在")
	}
	return nil
}

// UpdateHintText rewrites an ACTIVE hint's text while keeping its other payload
// fields (asset anchors / traffic refs) intact. A consumed hint must be restored
// first: its text is the record of what was adopted.
func (s *ExplorationStore) UpdateHintText(id int64, text string) (bool, error) {
	text = utf8Clean(strings.TrimSpace(text))
	res, err := s.db.Exec(`UPDATE exploration_nodes
SET payload = payload || jsonb_build_object('text', $4::text),
    content_version = content_version + 1
WHERE id=$1 AND exploration_id=$2 AND kind='hint' AND state=$3`, id, s.expID, StateHintActive, text)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// RestoreHint puts a consumed hint back into the active window (undo adoption) and
// drops its consume note: the note described an adoption that no longer holds.
func (s *ExplorationStore) RestoreHint(id int64) (bool, error) {
	res, err := s.db.Exec(`UPDATE exploration_nodes
SET state=$1, payload = payload - 'consume_note', content_version = content_version + 1
WHERE id=$2 AND exploration_id=$3 AND kind='hint' AND state=$4`, StateHintActive, id, s.expID, StateHintConsumed)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// MarkArtifactCleared records that an artifact was really removed: state → removed,
// cleanup evidence lands in the payload (the same rule as mark_artifact_cleared —
// no evidence, no claim). active and unknown are both eligible: unknown means
// "we never checked", and clearing it later is exactly how that gets resolved.
func (s *ExplorationStore) MarkArtifactCleared(id int64, evidence, note string) (bool, error) {
	evidence = utf8Clean(strings.TrimSpace(evidence))
	note = utf8Clean(strings.TrimSpace(note))
	if evidence == "" {
		return false, fmt.Errorf("清理证据不能为空")
	}
	res, err := s.db.Exec(`UPDATE exploration_nodes
SET state=$1, content_version=content_version+1,
    payload = (payload || jsonb_build_object('removed_evidence', $4::text))
              || CASE WHEN $5 = '' THEN '{}'::jsonb ELSE jsonb_build_object('removed_note', $5::text) END
WHERE id=$2 AND exploration_id=$3 AND kind='artifact' AND state IN ($6,$7)`,
		StateArtifactRemoved, id, s.expID, evidence, note, StateArtifactActive, StateArtifactUnknown)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// SetIntentState updates an intent node's state.
// ResetRunningIntents returns any intent left in 'running' back to 'open' so it
// is re-claimed. Called on startup: a 'running' intent with no live worker (a
// backend restart or crashed worker goroutine left it stuck) would otherwise spin
// forever in the UI. Workers resume from their transcript, so reopening is safe.
func (s *ExplorationStore) ResetRunningIntents() (int64, error) {
	// Mark the interrupted intents so the first claim after restart prefers them and
	// can resume the slot transcript that was active before shutdown. Owner is kept
	// (existing affinity); resume_slot lets a changed worker pool still find it.
	res, err := s.db.Exec(`UPDATE exploration_nodes SET state='open', completed_at=NULL, blocked_reason=NULL, lease_expires_at=NULL,
content_version=content_version+1,
payload = (COALESCE(payload,'{}'::jsonb) || jsonb_build_object('resume_after_restart', true)) ||
          CASE WHEN owner ~ '^work#[0-9]+$'
               THEN jsonb_build_object('resume_slot', substring(owner from 'work#([0-9]+)')::int)
               ELSE '{}'::jsonb END
WHERE exploration_id=$1 AND kind='intent' AND state='running'`, s.expID)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// ReopenIntent flips ONE not-successfully-finished intent (blocked/exhausted/stopped)
// back to 'open' so a worker re-claims it (graph writes it already produced stay).
// The worker resumes from its prior LLM transcript instead of restarting from scratch.
// done/open/running are left untouched. Returns whether a row changed. Used by "重跑".
func (s *ExplorationStore) ReopenIntent(id int64) (bool, error) {
	res, err := s.db.Exec(`UPDATE exploration_nodes
SET state='open', completed_at=NULL, blocked_reason=NULL, content_version=content_version+1
WHERE id=$1 AND exploration_id=$2 AND kind='intent'
  AND state IN ('blocked','exhausted','stopped','no_output')`, id, s.expID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// SetIntentDependencyMode updates one local open/paused intent's dependency mode.
// The mode is stored in payload.depends_on_mode so Frontier/CountClaimable see it
// without a schema migration. Running intents are rejected: changing the gate while
// a worker is already executing would make the UI disagree with the actual run.
func (s *ExplorationStore) SetIntentDependencyMode(id int64, mode, reason string) (bool, error) {
	if mode != DependencyModeAdvisory && mode != DependencyModeStrict {
		return false, fmt.Errorf("invalid dependency mode %q", mode)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if _, err := GraphOperationTx(tx, s.expID, "set_dependency_mode", reason); err != nil {
		return false, err
	}
	res, err := tx.Exec(`UPDATE exploration_nodes
SET payload = jsonb_set(COALESCE(payload,'{}'::jsonb), '{depends_on_mode}', to_jsonb($3::text), true),
    content_version = content_version+1
WHERE id=$1 AND exploration_id=$2 AND kind='intent' AND state IN ('open','paused')`, id, s.expID, mode)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return false, nil
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// DropIntentDependency removes one depends_on edge and the matching payload
// depends_on entry atomically. Leaving the payload entry behind would make the
// intent detail and blocked-intent list show a dependency the frontier no longer
// honors. Only open/paused source intents are editable.
func (s *ExplorationStore) DropIntentDependency(id, prerequisiteID int64, reason string) (bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	// ClaimNode locks this same source row. Check its current state before any
	// edge side effect, not against the tool's earlier unlocked read.
	var state string
	var raw []byte
	if err := tx.QueryRow(`SELECT state,payload FROM exploration_nodes
WHERE id=$1 AND exploration_id=$2 AND kind='intent' FOR UPDATE`, id, s.expID).Scan(&state, &raw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	if state != "open" && state != "paused" {
		return false, fmt.Errorf("%w: intent %d is %s, dependency was not removed", ErrIntentStateConflict, id, state)
	}

	raw, payloadChanged, err := filterDependsOnJSON(raw, map[int64]bool{prerequisiteID: true})
	if err != nil {
		return false, err
	}
	if _, err := GraphOperationTx(tx, s.expID, "drop_dependency", reason); err != nil {
		return false, err
	}
	res, err := tx.Exec(`DELETE FROM exploration_edges
WHERE exploration_id=$1 AND src_id=$2 AND dst_id=$3 AND rel='depends_on'`, s.expID, id, prerequisiteID)
	if err != nil {
		return false, err
	}
	edgeDeleted, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if edgeDeleted == 0 && !payloadChanged {
		return false, nil
	}
	res, err = tx.Exec(`UPDATE exploration_nodes
SET payload=$3, content_version=content_version+1
WHERE id=$1 AND exploration_id=$2 AND kind='intent' AND state IN ('open','paused')`, id, s.expID, string(raw))
	if err != nil {
		return false, err
	}
	updated, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if updated != 1 {
		return false, ErrIntentStateConflict
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

func parseDependencyID(raw json.RawMessage) (int64, bool) {
	var n int64
	if json.Unmarshal(raw, &n) == nil && n > 0 {
		return n, true
	}
	var text string
	if json.Unmarshal(raw, &text) != nil {
		return 0, false
	}
	n, err := strconv.ParseInt(strings.TrimSpace(text), 10, 64)
	return n, err == nil && n > 0
}

func filterDependsOnJSON(raw []byte, removed map[int64]bool) ([]byte, bool, error) {
	if len(removed) == 0 || len(raw) == 0 {
		return raw, false, nil
	}
	// RawMessage preserves unrelated integer values and payload fields. Legacy
	// dependency arrays may contain string ids/nulls; do not cast every entry
	// to bigint in SQL and fail the whole repair on one malformed entry.
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, false, err
	}
	var deps []json.RawMessage
	if err := json.Unmarshal(payload["depends_on"], &deps); err != nil || len(deps) == 0 {
		return raw, false, nil
	}
	remaining := make([]json.RawMessage, 0, len(deps))
	changed := false
	for _, dep := range deps {
		if n, ok := parseDependencyID(dep); ok && removed[n] {
			changed = true
			continue
		}
		remaining = append(remaining, dep)
	}
	if !changed {
		return raw, false, nil
	}
	marshaledDeps, err := json.Marshal(remaining)
	if err != nil {
		return nil, false, err
	}
	payload["depends_on"] = marshaledDeps
	updated, err := json.Marshal(payload)
	if err != nil {
		return nil, false, err
	}
	return updated, true, nil
}

func scanInt64Rows(rows *sql.Rows) ([]int64, error) {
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

// stripDependsOnPayloadTx removes deleted/cancelled prerequisite IDs from surviving
// dependents' payload.depends_on inside the same transaction so graph edges and
// JSON metadata never drift apart.
func stripDependsOnPayloadTx(tx *sql.Tx, expID int64, targetIDs, removedIDs []int64) error {
	if len(targetIDs) == 0 || len(removedIDs) == 0 {
		return nil
	}
	removed := make(map[int64]bool, len(removedIDs))
	for _, id := range removedIDs {
		if id > 0 {
			removed[id] = true
		}
	}
	if len(removed) == 0 {
		return nil
	}
	seen := make(map[int64]bool, len(targetIDs))
	uniqTargets := make([]int64, 0, len(targetIDs))
	for _, id := range targetIDs {
		if id > 0 && !seen[id] {
			seen[id] = true
			uniqTargets = append(uniqTargets, id)
		}
	}
	if len(uniqTargets) == 0 {
		return nil
	}
	rows, err := tx.Query(`SELECT id, payload FROM exploration_nodes
WHERE exploration_id=$1 AND kind='intent' AND id=ANY($2::bigint[]) ORDER BY id FOR UPDATE`, expID, uniqTargets)
	if err != nil {
		return err
	}
	type pendingUpdate struct {
		id  int64
		raw string
	}
	var updates []pendingUpdate
	for rows.Next() {
		var id int64
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			rows.Close()
			return err
		}
		updated, changed, err := filterDependsOnJSON(raw, removed)
		if err != nil {
			rows.Close()
			return err
		}
		if changed {
			updates = append(updates, pendingUpdate{id: id, raw: string(updated)})
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, upd := range updates {
		if _, err := tx.Exec(`UPDATE exploration_nodes
SET payload=$3, content_version=content_version+1
WHERE exploration_id=$1 AND id=$2`, expID, upd.id, upd.raw); err != nil {
			return err
		}
	}
	return nil
}

// ReopenBlockedIntents flips EVERY 'blocked' intent in this exploration back to 'open'
// (batch rerun after e.g. an LLM/network outage that blocked many at once). Returns the
// number reopened. Workers resume from their transcripts; kept graph writes remain.
func (s *ExplorationStore) ReopenBlockedIntents() (int64, error) {
	res, err := s.db.Exec(`UPDATE exploration_nodes SET state='open', completed_at=NULL, blocked_reason=NULL, content_version=content_version+1
WHERE exploration_id=$1 AND kind='intent' AND state='blocked'`, s.expID)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// SetIntentState 无条件设置一条意图的状态。
//
// **生产路径不要用它**——它是唯一一个不带状态谓词的意图写入点。并发下它会覆盖掉
// worker 的收尾结论（"重跑回滚把刚跑完的意图改回 blocked"这类问题不报错，只让状态
// 看起来莫名其妙）。生产代码一律用 CompareAndSetIntentState。
//
// 保留它是因为测试与播种需要"直接摆一个状态"的捷径：那些调用点没有并发，也都在
// 断言自己刚构造的场景。db 包里有一条断言盯着它只在测试里出现（见
// intent_state_guard_test.go）。
func (s *ExplorationStore) SetIntentState(id int64, state string) error {
	// terminal states stamp completed_at; reopening (back to open/running) clears it.
	terminal := IntentStateTerminal(state)
	_, err := s.db.Exec(`UPDATE exploration_nodes
SET state=$1, blocked_reason=NULL, content_version=content_version+1,
    semantic_outcome = CASE WHEN $4 THEN semantic_outcome ELSE '' END,
    semantic_note    = CASE WHEN $4 THEN semantic_note    ELSE '' END,
    completed_at = CASE WHEN $4 THEN now() ELSE NULL END
WHERE id=$2 AND exploration_id=$3 AND kind='intent'`, state, id, s.expID, terminal)
	return err
}

// CompareAndSetIntentState transitions one local intent only when its current
// state still matches expected. It is the state boundary used by pause/resume and
// worker settlement, so a stale API read cannot overwrite a concurrent finish.
func (s *ExplorationStore) CompareAndSetIntentState(id int64, expected, state string) (bool, error) {
	terminal := IntentStateTerminal(state)
	res, err := s.db.Exec(`UPDATE exploration_nodes
SET state=$1, blocked_reason=NULL, content_version=content_version+1, lease_expires_at=NULL,
    semantic_outcome = CASE WHEN $5 THEN semantic_outcome ELSE '' END,
    semantic_note    = CASE WHEN $5 THEN semantic_note    ELSE '' END,
    completed_at = CASE WHEN $5 THEN now() ELSE NULL END,
    payload = CASE WHEN $5
        THEN jsonb_set(payload, '{last_outcome}', to_jsonb($1::text), true)
        ELSE payload END
WHERE id=$2 AND exploration_id=$3 AND kind='intent' AND state=$4`, state, id, s.expID, expected, terminal)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// ParkIntentForRestart returns ONE running intent to 'open' while stamping the
// restart-resume marker. Graceful shutdown cancels in-flight runs and waits for
// them to settle, so those intents are already open by the time the next process
// boots — ResetRunningIntents (the crash path) never sees them. Without this
// marker the re-claim can land on a different worker slot and lose the prior slot
// transcript. slot<=0 omits resume_slot (no slot affinity to preserve).
func (s *ExplorationStore) ParkIntentForRestart(id int64, slot int) (bool, error) {
	res, err := s.db.Exec(`UPDATE exploration_nodes
SET state='open', blocked_reason=NULL, content_version=content_version+1, lease_expires_at=NULL,
    payload = (COALESCE(payload,'{}'::jsonb) || jsonb_build_object('resume_after_restart', true)) ||
              CASE WHEN $3::int > 0 THEN jsonb_build_object('resume_slot', $3::int) ELSE '{}'::jsonb END
WHERE id=$1 AND exploration_id=$2 AND kind='intent' AND state='running'`, id, s.expID, slot)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// SetIntentSemanticOutcome records a worker's semantic conclusion on a RUNNING
// intent (negative = 探针确实发出且回包明确否定该假设 / out-of-scope = 超出授权范围 /
// blocked = 平台或外部因素导致本意图无法执行)。
// The engine promotes it to the final state at settlement; a line that ends
// blocked/exhausted keeps those states — 没测成永远不覆盖成语义结论。
func (s *ExplorationStore) SetIntentSemanticOutcome(id int64, outcome, note string) error {
	_, err := s.db.Exec(`UPDATE exploration_nodes
SET semantic_outcome=$1, semantic_note=$2, content_version=content_version+1
WHERE id=$3 AND exploration_id=$4 AND kind='intent' AND state='running'`, outcome, note, id, s.expID)
	return err
}

// GetIntentSemanticOutcome reads the semantic conclusion of one intent (” when
// the worker declared none).
func (s *ExplorationStore) GetIntentSemanticOutcome(id int64) (string, error) {
	var outcome string
	err := s.db.QueryRow(`SELECT semantic_outcome FROM exploration_nodes
WHERE id=$1 AND exploration_id=$2 AND kind='intent'`, id, s.expID).Scan(&outcome)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return outcome, err
}

// AddStandaloneFinding writes a finding to the standalone findings table, which
// persists across task deletion (task_id / node_id become NULL when the task or
// exploration node is deleted). taskID and nodeID may be 0 (stored as NULL).
func (s *ExplorationStore) AddStandaloneFinding(taskID, nodeID int64, vulnclass, name, severity, summary, evidence, worker string, assetIDs []int64) (int64, error) {
	return s.db.AddFinding(taskID, nodeID, vulnclass, name, severity, summary, evidence, worker, assetIDs)
}

// SetNodePinned toggles payload.pinned on a node in this exploration. Pinned
// nodes are exempt from cold-digest folding and prioritized during projection
// budget trimming (HITL Pin).
func (s *ExplorationStore) SetNodePinned(id int64, pinned bool) error {
	if s == nil || s.db == nil || id <= 0 {
		return fmt.Errorf("invalid node id")
	}
	var res sql.Result
	var err error
	if pinned {
		res, err = s.db.Exec(`UPDATE exploration_nodes
SET payload = payload || '{"pinned":true}'::jsonb, content_version=content_version+1
WHERE id=$1 AND exploration_id=$2`, id, s.expID)
	} else {
		res, err = s.db.Exec(`UPDATE exploration_nodes
SET payload = payload - 'pinned', content_version=content_version+1
WHERE id=$1 AND exploration_id=$2`, id, s.expID)
	}
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// VetoNode performs a human-in-the-loop falsification (Veto) on a fact or
// hypothesis node:
//   - hypothesis -> state='refuted' with veto metadata.
//   - fact       -> state='dismissed' with veto metadata, plus same-transaction
//     RecomputeGoalProofTx and cascadeInvalidatedIntentsTx so downstream goals
//     reopen, dependent open intents park, and running workers can be steered.
func (s *ExplorationStore) VetoNode(id int64, reason string) (FactWriteCascade, error) {
	var out FactWriteCascade
	out.FactID = id
	if s == nil || s.db == nil || id <= 0 {
		return out, fmt.Errorf("invalid node id")
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "operator_veto"
	}
	tx, err := s.db.Begin()
	if err != nil {
		return out, err
	}
	defer tx.Rollback()

	var kind string
	if err := tx.QueryRow(`SELECT kind FROM exploration_nodes WHERE id=$1 AND exploration_id=$2 FOR UPDATE`, id, s.expID).Scan(&kind); err != nil {
		return out, err
	}
	switch kind {
	case KindHypothesis:
		meta, _ := json.Marshal(map[string]any{
			"vetoed":      true,
			"veto_reason": reason,
			"vetoed_by":   "human",
			"state_note":  reason,
		})
		if _, err := tx.Exec(`UPDATE exploration_nodes
SET state='refuted', payload = payload || $1::jsonb, content_version=content_version+1
WHERE id=$2 AND exploration_id=$3`, string(meta), id, s.expID); err != nil {
			return out, err
		}
	case KindFact:
		meta, _ := json.Marshal(map[string]any{
			"vetoed":      true,
			"veto_reason": reason,
			"vetoed_by":   "human",
		})
		if _, err := tx.Exec(`UPDATE exploration_nodes
SET state='dismissed', payload = payload || $1::jsonb, content_version=content_version+1
WHERE id=$2 AND exploration_id=$3`, string(meta), id, s.expID); err != nil {
			return out, err
		}
		taintedIDs, parked, impacted, err := s.propagateTaintTx(tx, []int64{id}, "premise_vetoed", 8)
		if err != nil {
			return out, err
		}
		out.ParkedIntents = parked
		out.ImpactedRunning = impacted
		reopened, err := RecomputeGoalProofTx(tx, s.expID, taintedIDs, "human_veto")
		if err != nil {
			return out, err
		}
		out.ReopenedGoals = reopened
	default:
		return out, fmt.Errorf("Veto 仅支持 fact 或 hypothesis 节点（当前为 %s）", kind)
	}
	if _, err := GraphOperationTx(tx, s.expID, "human_veto", fmt.Sprintf("人工 Veto 节点 #%d (%s): %s", id, kind, reason)); err != nil {
		return out, err
	}
	if err := tx.Commit(); err != nil {
		return out, err
	}
	return out, nil
}
