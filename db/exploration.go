package db

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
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

const nodeCols = `id, kind, payload, priority, state, COALESCE(origin,''), COALESCE(owner,''), COALESCE(blocked_reason,''), COALESCE(delete_reason,''), COALESCE(semantic_outcome,''), COALESCE(semantic_note,''), created_at, logical_session_id, execution_generation, content_version`

func scanNode(sc interface{ Scan(...any) error }) (*Node, error) {
	var n Node
	var payload []byte
	if err := sc.Scan(&n.ID, &n.Kind, &payload, &n.Priority, &n.State, &n.Origin, &n.Owner, &n.BlockedReason, &n.DeleteReason, &n.SemanticOutcome, &n.SemanticNote, &n.CreatedAt, &n.LogicalSessionID, &n.ExecutionGeneration, &n.ContentVersion); err != nil {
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
	cveIntentRegexGo = `(?i)(^cve[-_:/ ]|\bcve-\d{4}-\d+|\b(cnvd|cnnvd)-\d{4}-\d+|\bghsa-[0-9a-z-]{8,}|\blookup_cves\b|\bcve_exploit\b|known[-_ ]?cve|cms[-_ ]?cve|已知漏洞|已知\s*cve|历史\s*(cve|漏洞)|公开\s*(cve|漏洞|poc|exp)|组件\s*cve|版本\s*(cve|已知漏洞)|nuclei.*(cve|模板|template))`
	// cveIntentRegexPG uses PostgreSQL ARE word boundaries (\y); in PostgreSQL
	// regex syntax \b matches backspace (0x08), NOT a word boundary.
	cveIntentRegexPG = `(?i)(^cve[-_:/ ]|\ycve-\d{4}-\d+|\y(cnvd|cnnvd)-\d{4}-\d+|\yghsa-[0-9a-z-]{8,}|\ylookup_cves\y|\ycve_exploit\y|known[-_ ]?cve|cms[-_ ]?cve|已知漏洞|已知\s*cve|历史\s*(cve|漏洞)|公开\s*(cve|漏洞|poc|exp)|组件\s*cve|版本\s*(cve|已知漏洞)|nuclei.*(cve|模板|template))`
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

// Frontier returns open intents ordered by priority desc then id (FIFO tiebreak).
func (s *ExplorationStore) Frontier(limit int) ([]*Node, error) {
	return s.frontierFiltered(limit, false)
}

// frontierFiltered 是 Frontier 的内部实现；excludeValidation=true 时排除自动
// 打法验证意图，供验证并发配额已满的派发器继续在探索意图里选活，避免大量
// 验证意图占满候选窗口把普通探索饿死。
func (s *ExplorationStore) frontierFiltered(limit int, excludeValidation bool) ([]*Node, error) {
	if limit <= 0 {
		limit = 50
	}
	// ARTEX parity: all open intents are dispatchable. depends_on is advisory by
	// default; only an intent explicitly marked strict waits for a live prerequisite
	// (open/running/paused). Dead prerequisites fail open so a failed upstream step
	// can never permanently starve the downstream chain.
	excludeSQL := ""
	if excludeValidation {
		excludeSQL = " AND COALESCE(n.payload->>'intent_kind','') <> '" + IntentKindPlaybookValidation + "'"
	}
	rows, err := s.db.Query(`SELECT `+nodeCols+` FROM exploration_nodes n
WHERE n.exploration_id=$1 AND n.kind='intent' AND n.state='open'
  AND `+intentClaimableSQL+excludeSQL+`
ORDER BY (COALESCE(n.payload->>'resume_after_restart','false')='true') DESC, n.priority DESC, n.id ASC LIMIT $2`, s.expID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanNodes(rows)
}

// FrontierForSlot and ScheduleReport share the same candidate window, scores
// and comparator. The explanation is not a second approximation of dispatch.
func (s *ExplorationStore) FrontierForSlot(slot string, pool []string, limit int) ([]*Node, error) {
	return s.FrontierForConcurrency(limit, 0)
}

// FrontierForConcurrency ranks open claimable intents and, when workers >= 3 and
// a dominant route already occupies maxPerRoute slots while other qualifying routes
// are ready, reserves breadth capacity by promoting the best divergent candidate first.
func (s *ExplorationStore) FrontierForConcurrency(limit, workers int) ([]*Node, error) {
	return s.frontierForConcurrency(limit, workers, false)
}

// FrontierForConcurrencyExcludingValidation 与 FrontierForConcurrency 同排序，
// 但候选窗口排除 playbook_validation：自动验证并发配额已满时，worker 派发器
// 用它继续挑选普通探索意图，保证自主探索不被验证队列饿死。
func (s *ExplorationStore) FrontierForConcurrencyExcludingValidation(limit, workers int) ([]*Node, error) {
	return s.frontierForConcurrency(limit, workers, true)
}

func (s *ExplorationStore) frontierForConcurrency(limit, workers int, excludeValidation bool) ([]*Node, error) {
	if limit <= 0 {
		limit = DispatchBatchSize
	}
	ranked, routes, signals, err := s.rankedFrontierWithSignalsFiltered(limit, time.Now(), excludeValidation)
	if err != nil {
		return nil, err
	}
	ranked = applyBreadthSlotReservation(ranked, routes, signals, workers)
	if len(ranked) > limit {
		ranked = ranked[:limit]
	}
	return ranked, nil
}

// frontierDivergentTail fetches up to limit claimable intents not already present
// in existing, prioritizing at least one earliest high-priority item per uncovered
// route so high-volume queues on one chain cannot hide unrelated exploration routes.
func (s *ExplorationStore) frontierDivergentTail(existing []*Node, limit int, excludeValidation bool) ([]*Node, error) {
	if limit <= 0 {
		return nil, nil
	}
	exclude := make([]int64, 0, len(existing))
	for _, n := range existing {
		if n != nil {
			exclude = append(exclude, n.ID)
		}
	}
	excludeSQL := ""
	if excludeValidation {
		excludeSQL = " AND COALESCE(n.payload->>'intent_kind','') <> '" + IntentKindPlaybookValidation + "'"
	}
	rows, err := s.db.Query(`WITH parents AS (
  SELECT dst_id, MIN(src_id) AS parent_id FROM exploration_edges
  WHERE exploration_id=$1 AND rel='derived_from'
  GROUP BY dst_id
),
tail AS (
  SELECT n.id, n.kind, n.payload, n.priority, n.state,
         COALESCE(n.origin,'') AS origin,
         COALESCE(n.owner,'') AS owner,
         COALESCE(n.blocked_reason,'') AS blocked_reason,
         COALESCE(n.delete_reason,'') AS delete_reason,
         COALESCE(n.semantic_outcome,'') AS semantic_outcome,
         COALESCE(n.semantic_note,'') AS semantic_note,
         n.created_at, n.logical_session_id, n.execution_generation, n.content_version,
         ROW_NUMBER() OVER (PARTITION BY LOWER(`+intentRouteSQL+`) ORDER BY n.priority DESC, n.id ASC) AS route_rn
  FROM exploration_nodes n
  LEFT JOIN parents p ON p.dst_id=n.id
  WHERE n.exploration_id=$1 AND n.kind='intent' AND n.state='open'
    AND `+intentClaimableSQL+excludeSQL+`
    AND NOT (n.id = ANY($2::bigint[]))
)
SELECT id, kind, payload, priority, state, origin, owner, blocked_reason, delete_reason, semantic_outcome, semantic_note, created_at, logical_session_id, execution_generation, content_version
FROM tail
ORDER BY (route_rn = 1) DESC, priority DESC, id ASC LIMIT $3`, s.expID, exclude, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanNodes(rows)
}

// ActiveSlotIntents returns the newest non-terminal intent per slot owner in pool
// (running first within a slot). Used by the task's fixed worker-slot list.
func (s *ExplorationStore) ActiveSlotIntents(pool []string) ([]*Node, error) {
	if len(pool) == 0 {
		return nil, nil
	}
	args := []any{s.expID}
	ph := make([]string, len(pool))
	for i, name := range pool {
		ph[i] = fmt.Sprintf("$%d", len(args)+1)
		args = append(args, name)
	}
	rows, err := s.db.Query(`SELECT DISTINCT ON (owner) `+nodeCols+`
FROM exploration_nodes
WHERE exploration_id=$1 AND kind='intent' AND owner IN (`+strings.Join(ph, ",")+`)
  AND state IN ('running','paused','open')
ORDER BY owner, (state='running') DESC, id DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanNodes(rows)
}

// LastActivityBySlot returns the newest activity timestamp per fixed slot.
func (s *ExplorationStore) LastActivityBySlot(slots []int) (map[int]time.Time, error) {
	out := map[int]time.Time{}
	if len(slots) == 0 {
		return out, nil
	}
	args := []any{s.expID}
	ph := make([]string, len(slots))
	for i, n := range slots {
		ph[i] = fmt.Sprintf("$%d", len(args)+1)
		args = append(args, n)
	}
	rows, err := s.db.Query(`SELECT slot_no, max(created_at) FROM activity
WHERE exploration_id=$1 AND slot_no IN (`+strings.Join(ph, ",")+`) GROUP BY slot_no`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var slot int
		var ts time.Time
		if err := rows.Scan(&slot, &ts); err != nil {
			return nil, err
		}
		out[slot] = ts
	}
	return out, rows.Err()
}

// ClaimIntentForSlot claims an open intent only if it is unowned, owned by this
// slot, or owned by a slot outside the current pool; writes this slot as owner.
func (s *ExplorationStore) ClaimIntentForSlot(id int64, slot string, ttl time.Duration, pool []string) (bool, error) {
	n, err := s.ClaimNode(context.Background(), id, slot, "open", ttl, pool, true)
	return n != nil, err
}

// ClaimPausedIntent atomically resumes a paused/interrupted intent into a slot:
// state + owner + lease move together, so the pool can never see it as open.
func (s *ExplorationStore) ClaimPausedIntent(id int64, fromState, slot string, ttl time.Duration) (bool, error) {
	n, err := s.ClaimNode(context.Background(), id, slot, fromState, ttl, nil, false)
	return n != nil, err
}

// HasActiveIntent reports whether this exploration has any intent still in play
// (state open, running, or waiting). waiting counts: an intent waiting on unmet
// prerequisites is not finished — treating it as drained would let the task be
// declared done while a scheduled branch has yet to wake. It is a liveness check,
// not the first-round kick signal: with strict dependencies, "open" can exist
// while nothing is claimable. Use HasDispatchableIntent for "worker has something
// to do"; this method remains the fallback when the dispatch snapshot cannot be read.
func (s *ExplorationStore) HasActiveIntent() (bool, error) {
	var exists bool
	err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM exploration_nodes
WHERE exploration_id=$1 AND kind='intent' AND state IN ('open','running','waiting'))`, s.expID).Scan(&exists)
	return exists, err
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

// IntentLeaseTTL is the intent lease window: a running intent whose last heartbeat is
// older than this is treated as a zombie (its worker hung or died) and reclaimed by the
// task coordinator's watchdog. It must exceed the longest legitimate silent stretch of a
// run — one LLM call with no tool activity — with margin; renewals happen on every
// activity, throttled to TTL/3 (see the engine's runIntent).
const IntentLeaseTTL = 15 * time.Minute

// ClaimIntent atomically moves an open intent to running, stamping the claimer, the
// heartbeat and a fresh lease expiry. Returns true if claimed.
func (s *ExplorationStore) ClaimIntent(id int64, owner string, ttl time.Duration) (bool, error) {
	n, err := s.ClaimNode(context.Background(), id, owner, "open", ttl, nil, false)
	return n != nil, err
}

// TouchIntentLease renews the lease on a running intent still owned by owner (heartbeat
// stamp + expiry extension). Returns false when the lease is no longer ours (the intent
// moved on, or another owner took over) — the caller's work is then no longer
// authoritative and its final state write will lose the CAS anyway.
func (s *ExplorationStore) TouchIntentLease(id int64, owner string, ttl time.Duration) (bool, error) {
	res, err := s.db.Exec(`UPDATE exploration_nodes SET heartbeat_at=now(), lease_expires_at=now()+($4 * interval '1 second')
WHERE id=$1 AND exploration_id=$2 AND kind='intent' AND state='running' AND COALESCE(owner,'')=$3`, id, s.expID, owner, int64(ttl/time.Second))
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// ExpiredLease is one running intent whose lease lapsed — the watchdog's reap list.
type ExpiredLease struct {
	Generation int64
	IntentID   int64
	Owner      string
	LastSeen   *time.Time // heartbeat_at, nil when never stamped
}

// ExpiredIntentLeases lists running intents whose lease lapsed. Intents without a lease
// (paused, or never claimed through ClaimIntent) are not listed: no lease, no watchdog
// jurisdiction.
func (s *ExplorationStore) ExpiredIntentLeases() ([]ExpiredLease, error) {
	rows, err := s.db.Query(`SELECT id, COALESCE(owner,''), heartbeat_at,execution_generation FROM exploration_nodes
WHERE exploration_id=$1 AND kind='intent' AND state='running'
  AND lease_expires_at IS NOT NULL AND lease_expires_at < now()
ORDER BY lease_expires_at`, s.expID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ExpiredLease
	for rows.Next() {
		var l ExpiredLease
		if err := rows.Scan(&l.IntentID, &l.Owner, &l.LastSeen, &l.Generation); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// ReopenExpiredIntent reclaims ONE lapsed lease: running -> open, owner cleared, so the
// pool re-claims it (the worker resumes from its transcript; graph writes already made
// stay). Guarded on the same owner AND a still-lapsed lease, so a worker that renewed or
// settled between the watchdog's scan and its reap wins the race harmlessly (false).
func (s *ExplorationStore) ReopenExpiredIntent(id int64, owner string, generation ...int64) (bool, error) {
	gen := int64(-1)
	if len(generation) > 0 {
		gen = generation[0]
	}
	res, err := s.db.Exec(`UPDATE exploration_nodes
SET state='open', completed_at=NULL, blocked_reason=NULL, lease_expires_at=NULL
WHERE id=$1 AND exploration_id=$2 AND kind='intent' AND state='running'
  AND COALESCE(owner,'')=$3 AND lease_expires_at IS NOT NULL AND lease_expires_at < now() AND ($4::bigint<0 OR execution_generation=$4)`, id, s.expID, owner, gen)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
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

// ToolUseSample is one recorded tool call (name + raw input) from the activity log.
type ToolUseSample struct {
	Tool  string `json:"tool"`
	Input string `json:"input"`
}

// RecentToolUseInputs returns the most recent tool calls of this exploration,
// newest first. The activity log records EVERY call (matched rules or not), so it
// is the honest sample behind "这条约束编译出的规则会命中什么"（P18 编译预览）。
func (s *ExplorationStore) RecentToolUseInputs(limit int) ([]ToolUseSample, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	rows, err := s.db.Query(`SELECT COALESCE(tool,''), COALESCE(detail,'') FROM activity
WHERE exploration_id=$1 AND kind='tool_use' AND COALESCE(tool,'') <> '' ORDER BY id DESC LIMIT $2`, s.expID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ToolUseSample{}
	for rows.Next() {
		var sm ToolUseSample
		if err := rows.Scan(&sm.Tool, &sm.Input); err != nil {
			return nil, err
		}
		out = append(out, sm)
	}
	return out, rows.Err()
}

// CountNodeToolActivity counts the node's recorded tool calls (tool_use /
// tool_result activities). It is the P13 negative-evidence gate's second source:
// a claim of "探针实证否定" must be backed by at least one real tool call on the
// intent (or one托管执行记录).
func (s *ExplorationStore) CountNodeToolActivity(nodeID int64) (int64, error) {
	var n int64
	err := s.db.QueryRow(`SELECT count(*) FROM activity
WHERE exploration_id=$1 AND node_id=$2 AND kind IN ('tool_use','tool_result')`, s.expID, nodeID).Scan(&n)
	return n, err
}

// LatestIntentToolActivityID returns the most recent tool_result activity id
// recorded for an intent in this exploration (0 when none exists). Used by
// record_fact to auto-anchor real tool-backed worker observations without
// forcing workers to memorize database activity IDs.
func (s *ExplorationStore) LatestIntentToolActivityID(nodeID int64) int64 {
	if s == nil || nodeID <= 0 {
		return 0
	}
	var id int64
	if err := s.db.QueryRow(`SELECT id FROM activity
WHERE exploration_id=$1 AND node_id=$2 AND kind='tool_result'
ORDER BY id DESC LIMIT 1`, s.expID, nodeID).Scan(&id); err != nil {
		return 0
	}
	return id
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

// --- activity (poll by global id cursor) ---

// 同一探索的 ID 必须按提交顺序分配，否则 MAX(id) 不是可靠的重放水位。
// 所有活动写路径在取得序列 ID 前获取同一个事务锁；不同探索不互相阻塞。
const activityOrderLockSQL = `SELECT pg_advisory_xact_lock(hashtextextended('blade.activity:' || $1::bigint::text, 0))`

func (s *ExplorationStore) lockActivityOrder(tx *sql.Tx) error {
	_, err := tx.Exec(activityOrderLockSQL, s.expID)
	return err
}

// AppendActivity records one worker step and returns its id.
func (s *ExplorationStore) AppendActivity(a Activity) (int64, error) {
	metadata := a.Metadata
	if len(metadata) == 0 {
		metadata = json.RawMessage(`{}`)
	}
	var id int64
	err := s.db.QueryRow(`
WITH activity_order AS MATERIALIZED (`+activityOrderLockSQL+`)
INSERT INTO activity(exploration_id, node_id, worker, kind, tool, tool_use_id, is_error, summary, detail, metadata, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, main_seg, slot_no)
SELECT $1,$2,NULLIF($3,''),NULLIF($4,''),NULLIF($5,''),NULLIF($6,''),$7,NULLIF($8,''),NULLIF($9,''),$10,$11,$12,$13,$14,$15,$16 FROM activity_order
RETURNING id`, s.expID, a.NodeID, utf8Clean(a.Worker), utf8Clean(a.Kind), utf8Clean(a.Tool), utf8Clean(a.ToolUseID), a.IsError, utf8Clean(a.Summary), utf8Clean(a.Detail),
		metadata, a.InputTokens, a.OutputTokens, a.CacheReadTokens, a.CacheWriteTokens, a.MainSeg, a.SlotNo).Scan(&id)
	return id, err
}

// ExplorationDiag probes, at the moment of an activity FK violation (23503), why the
// parent row is unreachable. It reports whether the exploration row still exists, how
// many task rows reference it (a live task should keep exactly 1 — and RESTRICT on
// tasks.exploration_id means the exploration CANNOT be deleted while that row lives),
// and the current MAX(explorations.id). Together these tell apart the failure modes:
//   - expExists=false, taskRefs=0 → the whole row set is gone (DB reset / wrong DB).
//   - expExists=false, taskRefs=1 → impossible under RESTRICT; would mean a broken FK.
//   - expExists=true              → the write's expID is NOT this exploration (stale/
//     wrong id in the in-memory store); compare against Store.ID().
func (d *DB) ExplorationDiag(expID int64) (expExists bool, taskRefs int, maxExpID int64, err error) {
	err = d.QueryRow(`SELECT
		EXISTS(SELECT 1 FROM explorations WHERE id=$1),
		(SELECT COUNT(*) FROM tasks WHERE exploration_id=$1),
		COALESCE((SELECT MAX(id) FROM explorations),0)`, expID).Scan(&expExists, &taskRefs, &maxExpID)
	return
}

// TokenTotal sums token usage across ALL workers for this exploration (whole-task
// total). Same source as TokenStatsByWorker (kind='result' rows), just ungrouped.
func (s *ExplorationStore) TokenTotal() (TokenUsage, error) {
	var u TokenUsage
	err := s.db.QueryRow(`SELECT
		COALESCE(SUM(input_tokens),0), COALESCE(SUM(output_tokens),0),
		COALESCE(SUM(cache_read_tokens),0), COALESCE(SUM(cache_write_tokens),0)
	FROM activity WHERE exploration_id=$1 AND kind='result'`, s.expID).
		Scan(&u.InputTokens, &u.OutputTokens, &u.CacheReadTokens, &u.CacheWriteTokens)
	return u, err
}

// TokenTotalsAll returns the whole-task token total for every exploration in one
// query (exploration_id → total), so the task list can show per-task consumption
// without a query per row.
func (d *DB) TokenTotalsAll() (map[int64]TokenUsage, error) {
	rows, err := d.Query(`SELECT exploration_id,
		COALESCE(SUM(input_tokens),0), COALESCE(SUM(output_tokens),0),
		COALESCE(SUM(cache_read_tokens),0), COALESCE(SUM(cache_write_tokens),0)
	FROM activity WHERE kind='result' GROUP BY exploration_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]TokenUsage{}
	for rows.Next() {
		var eid int64
		var u TokenUsage
		if err := rows.Scan(&eid, &u.InputTokens, &u.OutputTokens, &u.CacheReadTokens, &u.CacheWriteTokens); err != nil {
			return nil, err
		}
		out[eid] = u
	}
	return out, rows.Err()
}

// LastActivityAll returns the unix time of the most recent activity per
// exploration (exploration_id → max created_at epoch), one query for all tasks.
// Persisted (unlike Engine.LastActivity's in-memory map), so it survives restarts
// and gives终态任务 a stable "ran until" time for computing run duration.
func (d *DB) LastActivityAll() (map[int64]int64, error) {
	return d.LastActivityAllContext(context.Background())
}

func (d *DB) LastActivityAllContext(ctx context.Context) (map[int64]int64, error) {
	rows, err := d.QueryContext(ctx, `SELECT exploration_id, EXTRACT(EPOCH FROM MAX(created_at))::bigint FROM activity GROUP BY exploration_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int64{}
	for rows.Next() {
		var eid, ts int64
		if err := rows.Scan(&eid, &ts); err != nil {
			return nil, err
		}
		out[eid] = ts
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

// ActivityList returns steps after sinceID (exclusive), optionally filtered by node.
// Returns items and the new cursor (max id seen).

func (s *ExplorationStore) ActivityList(nodeID *int64, sinceID int64, limit int) ([]Activity, int64, error) {
	if limit <= 0 {
		limit = 300
	}
	var rows RowSet
	var err error
	const cols = `id, node_id, COALESCE(worker,''), COALESCE(kind,''), COALESCE(tool,''), COALESCE(tool_use_id,''), is_error, COALESCE(summary,''), metadata, created_at, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, main_seg, slot_no`
	if nodeID != nil {
		rows, err = s.db.Query(`SELECT `+cols+`
FROM activity WHERE exploration_id=$1 AND node_id=$2 AND id>$3 ORDER BY id LIMIT $4`, s.expID, *nodeID, sinceID, limit)
	} else {
		rows, err = s.db.Query(`SELECT `+cols+`
FROM activity WHERE exploration_id=$1 AND id>$2 ORDER BY id LIMIT $3`, s.expID, sinceID, limit)
	}
	if err != nil {
		return nil, sinceID, err
	}
	defer rows.Close()
	out := []Activity{}
	cursor := sinceID
	for rows.Next() {
		var a Activity
		if err := rows.Scan(&a.ID, &a.NodeID, &a.Worker, &a.Kind, &a.Tool, &a.ToolUseID, &a.IsError, &a.Summary, &a.Metadata, &a.CreatedAt,
			&a.InputTokens, &a.OutputTokens, &a.CacheReadTokens, &a.CacheWriteTokens, &a.MainSeg, &a.SlotNo); err != nil {
			return nil, sinceID, err
		}
		if a.ID > cursor {
			cursor = a.ID
		}
		out = append(out, a)
	}
	return out, cursor, rows.Err()
}

// ActivityListTail 取某节点（nil = 全任务）**最近**的 limit 条活动，按 id 升序返回。
//
// 刻意新增而不是改 ActivityList：后者是 UI 的增量游标（id > sinceID 升序），语义不能动。
// 但「这条 work 做到哪了」要的是尾部——超过一千步的意图，用升序前 N 条看到的永远是开头
// 那几步，恰恰错过「卡在哪」和最终结论（get_worker_output 正是这么用的）。
// ActivityListSystem returns the latest system/LLM audit activity for the
// synthetic "system" session in one bounded query. Previously the UI scanned up
// to twenty full activity pages just to recover sparse audit rows.
func (s *ExplorationStore) ActivityListSystem(limit int) ([]Activity, int64, error) {
	if limit <= 0 {
		limit = 500
	}
	if limit > 500 {
		limit = 500
	}
	const cols = `id, node_id, COALESCE(worker,''), COALESCE(kind,''), COALESCE(tool,''), COALESCE(tool_use_id,''), is_error, COALESCE(summary,''), metadata, created_at, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, main_seg, slot_no`
	rows, err := s.db.Query(`SELECT `+cols+` FROM activity
WHERE exploration_id=$1 AND (worker='system' OR kind IN ('llm_switch','llm_failover'))
ORDER BY id DESC LIMIT $2`, s.expID, limit)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []Activity{}
	for rows.Next() {
		var a Activity
		if err := rows.Scan(&a.ID, &a.NodeID, &a.Worker, &a.Kind, &a.Tool, &a.ToolUseID, &a.IsError, &a.Summary, &a.Metadata, &a.CreatedAt,
			&a.InputTokens, &a.OutputTokens, &a.CacheReadTokens, &a.CacheWriteTokens, &a.MainSeg, &a.SlotNo); err != nil {
			return nil, 0, err
		}
		out = append(out, a)
	}
	reverseActivities(out)
	var cursor int64
	if len(out) > 0 {
		cursor = out[len(out)-1].ID
	}
	return out, cursor, rows.Err()
}

func (s *ExplorationStore) ActivityListTail(nodeID *int64, limit int) ([]Activity, error) {
	if limit <= 0 {
		limit = 300
	}
	const cols = `id, node_id, COALESCE(worker,''), COALESCE(kind,''), COALESCE(tool,''), COALESCE(tool_use_id,''), is_error, COALESCE(summary,''), metadata, created_at, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, main_seg, slot_no`
	var rows RowSet
	var err error
	if nodeID != nil {
		rows, err = s.db.Query(`SELECT `+cols+`
FROM activity WHERE exploration_id=$1 AND node_id=$2 ORDER BY id DESC LIMIT $3`, s.expID, *nodeID, limit)
	} else {
		rows, err = s.db.Query(`SELECT `+cols+`
FROM activity WHERE exploration_id=$1 ORDER BY id DESC LIMIT $2`, s.expID, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Activity{}
	for rows.Next() {
		var a Activity
		if err := rows.Scan(&a.ID, &a.NodeID, &a.Worker, &a.Kind, &a.Tool, &a.ToolUseID, &a.IsError, &a.Summary, &a.Metadata, &a.CreatedAt,
			&a.InputTokens, &a.OutputTokens, &a.CacheReadTokens, &a.CacheWriteTokens, &a.MainSeg, &a.SlotNo); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	reverseActivities(out)
	return out, rows.Err()
}

// CountActivity 统计本探索的全部 activity 行（时间线报「步骤总数」用：
// activity 的取数有 limit，把窗口长度当总数会少报）。
func (s *ExplorationStore) CountActivity() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM activity WHERE exploration_id=$1`, s.expID).Scan(&n)
	return n, err
}

// CountActivityKinds 统计指定 kind 的 activity 行数。
func (s *ExplorationStore) CountActivityKinds(kinds []string) (int, error) {
	if len(kinds) == 0 {
		return 0, nil
	}
	args := make([]any, 0, len(kinds)+1)
	args = append(args, s.expID)
	ph := make([]string, 0, len(kinds))
	for i, k := range kinds {
		ph = append(ph, fmt.Sprintf("$%d", i+2))
		args = append(args, k)
	}
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM activity WHERE exploration_id=$1 AND kind IN (`+strings.Join(ph, ",")+`)`, args...).Scan(&n)
	return n, err
}

// ActivityListTailForTerminalIntent 是继承任务用的尾部读取：同样受源意图终态门约束，
// 且不继承模型思考与计费行。
func (s *ExplorationStore) ActivityListTailForTerminalIntent(nodeID int64, limit int) ([]Activity, error) {
	if limit <= 0 {
		limit = 300
	}
	rows, err := s.db.Query(`SELECT a.id, a.node_id, COALESCE(a.worker,''), COALESCE(a.kind,''),
		COALESCE(a.tool,''), COALESCE(a.tool_use_id,''), a.is_error, COALESCE(a.summary,''),
		a.created_at, a.input_tokens, a.output_tokens, a.cache_read_tokens, a.cache_write_tokens
	FROM activity a
	JOIN exploration_nodes n ON n.id=a.node_id AND n.exploration_id=a.exploration_id
	WHERE a.exploration_id=$1 AND a.node_id=$2
	  AND n.kind='intent' AND n.state IN `+IntentTerminalStatesSQL+`
	  AND a.kind NOT IN ('thinking','usage')
	ORDER BY a.id DESC LIMIT $3`, s.expID, nodeID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Activity{}
	for rows.Next() {
		var a Activity
		if err := rows.Scan(&a.ID, &a.NodeID, &a.Worker, &a.Kind, &a.Tool, &a.ToolUseID, &a.IsError, &a.Summary, &a.CreatedAt,
			&a.InputTokens, &a.OutputTokens, &a.CacheReadTokens, &a.CacheWriteTokens); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	reverseActivities(out)
	return out, rows.Err()
}

func reverseActivities(a []Activity) {
	for i, j := 0, len(a)-1; i < j; i, j = i+1, j-1 {
		a[i], a[j] = a[j], a[i]
	}
}

// ActivityListForTerminalIntent is the inherited, incremental-read boundary.
// The intent state check and activity read happen in one statement so a source
// intent reopened between API-level checks cannot expose its new in-flight trace.
// Model reasoning and accounting rows are never inherited.
func (s *ExplorationStore) ActivityListForTerminalIntent(nodeID, sinceID int64, limit int) ([]Activity, int64, error) {
	if limit <= 0 {
		limit = 300
	}
	rows, err := s.db.Query(`SELECT a.id, a.node_id, COALESCE(a.worker,''), COALESCE(a.kind,''),
		COALESCE(a.tool,''), COALESCE(a.tool_use_id,''), a.is_error, COALESCE(a.summary,''),
		a.created_at, a.input_tokens, a.output_tokens, a.cache_read_tokens, a.cache_write_tokens
	FROM activity a
	JOIN exploration_nodes n ON n.id=a.node_id AND n.exploration_id=a.exploration_id
	WHERE a.exploration_id=$1 AND a.node_id=$2 AND a.id>$3
	  AND n.kind='intent' AND n.state IN `+IntentTerminalStatesSQL+`
	  AND a.kind NOT IN ('thinking','usage')
	ORDER BY a.id LIMIT $4`, s.expID, nodeID, sinceID, limit)
	if err != nil {
		return nil, sinceID, err
	}
	defer rows.Close()
	out := []Activity{}
	cursor := sinceID
	for rows.Next() {
		var a Activity
		if err := rows.Scan(&a.ID, &a.NodeID, &a.Worker, &a.Kind, &a.Tool, &a.ToolUseID, &a.IsError, &a.Summary, &a.CreatedAt,
			&a.InputTokens, &a.OutputTokens, &a.CacheReadTokens, &a.CacheWriteTokens); err != nil {
			return nil, sinceID, err
		}
		if a.ID > cursor {
			cursor = a.ID
		}
		out = append(out, a)
	}
	return out, cursor, rows.Err()
}

// ActivitySessionFilter selects one UI "session" within a task's activity stream.
// Exactly one field is meaningful:
//   - Main == true  → the main-agent session (worker="mainagent") for one segment
//     (MainSeg; nil/0 = the original segment, which also matches legacy NULL rows).
//   - Worker != ""  → filter by worker name (Plan = "planner").
//     Goal Agent 的第 0 轮拆解也以 worker="planner" 落库，故 Plan 会话完整覆盖 Goal+Planner。
//   - NodeID != nil → a Worker session, filtered by node_id (= intent id).
//
// A zero value (all empty) matches the whole task (no session filter).
type ActivitySessionFilter struct {
	Worker  string
	NodeID  *int64
	Slot    *int // worker slot (work#N) — slot session
	Main    bool // main-agent session
	MainSeg *int // segment for the main session (nil == current, resolved by caller; 0 == original)
}

func (f ActivitySessionFilter) cond(argStart int) (string, []any) {
	switch {
	case f.Slot != nil:
		return fmt.Sprintf(" AND slot_no=$%d", argStart), []any{*f.Slot}
	case f.NodeID != nil:
		return fmt.Sprintf(" AND node_id=$%d", argStart), []any{*f.NodeID}
	case f.Main:
		seg := 0
		if f.MainSeg != nil {
			seg = *f.MainSeg
		}
		if seg == 0 { // original segment also owns legacy rows with NULL main_seg
			return " AND worker='mainagent' AND COALESCE(main_seg,0)=0", nil
		}
		return fmt.Sprintf(" AND worker='mainagent' AND main_seg=$%d", argStart), []any{seg}
	case f.Worker != "":
		return fmt.Sprintf(" AND worker=$%d", argStart), []any{f.Worker}
	default:
		return "", nil
	}
}

// ActivityPage returns one page for reverse (newest-first) pagination of a session:
// up to `limit` steps ending before id `before` (exclusive; before<=0 = the latest
// page), returned in ASCENDING id order for direct display. hasMore reports whether
// still-older steps exist before the returned window (so the client can stop loading
// on scroll-up). Summary-only columns — detail is lazy-loaded via ActivityDetail.
func (s *ExplorationStore) ActivityPage(f ActivitySessionFilter, before int64, limit int) ([]Activity, bool, error) {
	if limit <= 0 {
		limit = 200
	}
	const cols = `id, node_id, COALESCE(worker,''), COALESCE(kind,''), COALESCE(tool,''), COALESCE(tool_use_id,''), is_error, COALESCE(summary,''), metadata, created_at, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, main_seg, slot_no`
	args := []any{s.expID}
	cond, cargs := f.cond(len(args) + 1)
	args = append(args, cargs...)
	beforeArg := len(args) + 1
	args = append(args, before)
	limitArg := len(args) + 1
	args = append(args, limit+1) // one extra row to detect older history
	q := fmt.Sprintf(`SELECT `+cols+`
FROM activity WHERE exploration_id=$1%s AND ($%d <= 0 OR id < $%d)
ORDER BY id DESC LIMIT $%d`, cond, beforeArg, beforeArg, limitArg)
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	desc := []Activity{}
	for rows.Next() {
		var a Activity
		if err := rows.Scan(&a.ID, &a.NodeID, &a.Worker, &a.Kind, &a.Tool, &a.ToolUseID, &a.IsError, &a.Summary, &a.Metadata, &a.CreatedAt,
			&a.InputTokens, &a.OutputTokens, &a.CacheReadTokens, &a.CacheWriteTokens, &a.MainSeg, &a.SlotNo); err != nil {
			return nil, false, err
		}
		desc = append(desc, a)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	hasMore := len(desc) > limit
	if hasMore {
		desc = desc[:limit]
	}
	// reverse the newest-first window into ascending id order for display.
	out := make([]Activity, len(desc))
	for i, a := range desc {
		out[len(desc)-1-i] = a
	}
	return out, hasMore, nil
}

// ActivityPageForTerminalIntent is the inherited session-history boundary. It
// combines ownership, terminal-state and row-kind checks in one query, closing
// the race where a previously completed source intent is reopened before paging.
func (s *ExplorationStore) ActivityPageForTerminalIntent(nodeID, before int64, limit int) ([]Activity, bool, error) {
	if limit <= 0 {
		limit = 200
	}
	rows, err := s.db.Query(`SELECT a.id, a.node_id, COALESCE(a.worker,''), COALESCE(a.kind,''),
		COALESCE(a.tool,''), COALESCE(a.tool_use_id,''), a.is_error, COALESCE(a.summary,''),
		a.created_at, a.input_tokens, a.output_tokens, a.cache_read_tokens, a.cache_write_tokens
	FROM activity a
	JOIN exploration_nodes n ON n.id=a.node_id AND n.exploration_id=a.exploration_id
	WHERE a.exploration_id=$1 AND a.node_id=$2
	  AND n.kind='intent' AND n.state IN `+IntentTerminalStatesSQL+`
	  AND a.kind NOT IN ('thinking','usage')
	  AND ($3 <= 0 OR a.id < $3)
	ORDER BY a.id DESC LIMIT $4`, s.expID, nodeID, before, limit+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	desc := []Activity{}
	for rows.Next() {
		var a Activity
		if err := rows.Scan(&a.ID, &a.NodeID, &a.Worker, &a.Kind, &a.Tool, &a.ToolUseID, &a.IsError, &a.Summary, &a.CreatedAt,
			&a.InputTokens, &a.OutputTokens, &a.CacheReadTokens, &a.CacheWriteTokens); err != nil {
			return nil, false, err
		}
		desc = append(desc, a)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	hasMore := len(desc) > limit
	if hasMore {
		desc = desc[:limit]
	}
	out := make([]Activity, len(desc))
	for i, a := range desc {
		out[len(desc)-1-i] = a
	}
	return out, hasMore, nil
}

// ActivityFirstAt returns the timestamp of the session's earliest visible row.
//
// 会话页的「运行时长（首步 → 末步）」按已加载窗口算会在历史分页后失真：
// 只加载了最近 N 步时，min(ts) 是窗口的首步而不是会话首步。这里按与
// ActivityPage 相同的过滤规则取真正最早的一行，前端用它的时间戳作为下界。
// 无可见行时返回零值。
func (s *ExplorationStore) ActivityFirstAt(f ActivitySessionFilter) (time.Time, error) {
	cond, cargs := f.cond(2)
	args := append([]any{s.expID}, cargs...)
	var ts time.Time
	err := s.db.QueryRow(fmt.Sprintf(`SELECT created_at FROM activity
WHERE exploration_id=$1%s ORDER BY id ASC LIMIT 1`, cond), args...).Scan(&ts)
	if err == sql.ErrNoRows {
		return time.Time{}, nil
	}
	return ts, err
}

// ActivityFirstAtForTerminalIntent is ActivityFirstAt for inherited (source-task)
// sessions: same visibility rules as ActivityPageForTerminalIntent.
func (s *ExplorationStore) ActivityFirstAtForTerminalIntent(nodeID int64) (time.Time, error) {
	var ts time.Time
	err := s.db.QueryRow(`SELECT a.created_at FROM activity a
JOIN exploration_nodes n ON n.id=a.node_id AND n.exploration_id=a.exploration_id
WHERE a.exploration_id=$1 AND a.node_id=$2
  AND n.kind='intent' AND n.state IN `+IntentTerminalStatesSQL+`
  AND a.kind NOT IN ('thinking','usage')
ORDER BY a.id ASC LIMIT 1`, s.expID, nodeID).Scan(&ts)
	if err == sql.ErrNoRows {
		return time.Time{}, nil
	}
	return ts, err
}

// CommandActivity 是一条执行类工具的调用记录（用于自动归纳目标侧痕迹）。
type CommandActivity struct {
	ID      int64
	NodeID  *int64
	Tool    string
	Detail  string
	Result  string
	IsError bool
}

// ListCommandActivities 返回本探索最近 limit 条 tool_use 活动（含完整输入）。
// 调用方按工具名与 input.command 过滤；这里不做工具白名单，避免把策略散到 SQL。
func (s *ExplorationStore) ListCommandActivities(limit int) ([]CommandActivity, error) {
	if limit <= 0 || limit > 5000 {
		limit = 2000
	}
	rows, err := s.db.Query(`SELECT u.id, u.node_id, COALESCE(u.tool,''), COALESCE(u.detail,''),
       COALESCE(r.detail,''), COALESCE(r.is_error,false)
FROM activity u
LEFT JOIN activity r ON r.exploration_id=u.exploration_id AND r.tool_use_id=u.tool_use_id AND r.kind='tool_result'
WHERE u.exploration_id=$1 AND u.kind='tool_use'
ORDER BY u.id DESC LIMIT $2`, s.expID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]CommandActivity, 0, limit)
	for rows.Next() {
		var a CommandActivity
		if err := rows.Scan(&a.ID, &a.NodeID, &a.Tool, &a.Detail, &a.Result, &a.IsError); err != nil {
			return nil, err
		}
		out = append(out, a)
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

// IntentPriorOutput reports whether an intent already produced output in an
// earlier run (before this one was interrupted / requeued / paused-resumed).
//
// Why: the settler only sees WriteCounts of the CURRENT run. A resumed run that
// has nothing new to register (everything was already written by the prior run)
// used to settle as no_output, which makes the planner think the direction was
// never explored. Assets anchored to the intent count as "any output"; only
// graph yields of validation-grade kinds count as "validation output".
func (s *ExplorationStore) IntentPriorOutput(id int64) (anyOut, validation bool, err error) {
	if id <= 0 {
		return false, false, nil
	}
	err = s.db.QueryRow(`
SELECT
  EXISTS(
    SELECT 1 FROM exploration_edges e
    WHERE e.exploration_id=$1 AND e.src_id=$2 AND e.rel IN ('yields','leaves'))
  OR EXISTS(
    SELECT 1 FROM exploration_anchors a WHERE a.node_id=$2),
  EXISTS(
    SELECT 1 FROM exploration_edges e
    JOIN exploration_nodes d ON d.id=e.dst_id AND d.exploration_id=e.exploration_id
    WHERE e.exploration_id=$1 AND e.src_id=$2 AND e.rel='yields'
      AND d.kind IN ('fact','finding','foothold','credential','detection','artifact'))`,
		s.expID, id).Scan(&anyOut, &validation)
	return anyOut, validation, err
}

// HasIntentStartActivity reports whether the UI boundary row for this intent has
// already been written. Slot sessions can resume an intent, so the engine must not
// append a second boundary bubble on every run.
func (s *ExplorationStore) HasIntentStartActivity(nodeID int64) (bool, error) {
	var exists bool
	err := s.db.QueryRow(`SELECT EXISTS(
SELECT 1 FROM activity WHERE exploration_id=$1 AND node_id=$2 AND kind='intent' LIMIT 1)`,
		s.expID, nodeID).Scan(&exists)
	return exists, err
}

// ActivityMaxID returns the task's current maximum activity id (0 when empty). It is
// the task-level snapshot cursor handed to the SSE stream so history (id<=cursor) and
// the live tail (id>cursor) meet with no gap — deliberately task-level, not per
// session, since one SSE covers the whole task.
func (s *ExplorationStore) ActivityMaxID() (int64, error) {
	var max sql.NullInt64
	err := s.db.QueryRow(`SELECT MAX(id) FROM activity WHERE exploration_id=$1`, s.expID).Scan(&max)
	if err != nil {
		return 0, err
	}
	return max.Int64, nil
}

// MainSession is one resettable main-agent conversation segment of a task. Segment 0
// is the original session (implicit, never stored); further segments are created by
// "新建会话" to start the main agent on a clean transcript while the task's graph,
// assets and goal stay shared.
type MainSession struct {
	Seq       int       `json:"seq"`
	CreatedAt time.Time `json:"created_at"`
}

// CurrentMainSeg returns the highest main-session segment (0 when none created yet).
func (s *ExplorationStore) CurrentMainSeg() (int, error) {
	var seg int
	err := s.db.QueryRow(`SELECT COALESCE(MAX(seq),0) FROM main_sessions WHERE exploration_id=$1`, s.expID).Scan(&seg)
	return seg, err
}

// ListMainSessions returns every main-session segment newest-first, always including
// the implicit original segment 0. Segment 0 carries no stored timestamp.
func (s *ExplorationStore) ListMainSessions() ([]MainSession, error) {
	rows, err := s.db.Query(`SELECT seq, created_at FROM main_sessions WHERE exploration_id=$1 ORDER BY seq DESC`, s.expID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MainSession{}
	for rows.Next() {
		var m MainSession
		if err := rows.Scan(&m.Seq, &m.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out = append(out, MainSession{Seq: 0}) // implicit original session (oldest)
	return out, nil
}

// NewMainSession creates the next main-session segment (seq = current+1) and returns
// it. It touches only main_sessions — the task's exploration graph/assets/goal are
// untouched, so the new session starts with a clean transcript over the same task.
func (s *ExplorationStore) NewMainSession() (MainSession, error) {
	var m MainSession
	err := s.db.QueryRow(`
INSERT INTO main_sessions(exploration_id, seq)
VALUES ($1, COALESCE((SELECT MAX(seq) FROM main_sessions WHERE exploration_id=$1),0)+1)
RETURNING seq, created_at`, s.expID).Scan(&m.Seq, &m.CreatedAt)
	return m, err
}

// MainSessionExists reports whether seq is a valid main-agent segment (implicit
// base segment 0 or an existing seq > 0 row in main_sessions).
func (s *ExplorationStore) MainSessionExists(seq int) (bool, error) {
	if seq == 0 {
		return true, nil
	}
	if seq < 0 {
		return false, nil
	}
	var exists bool
	err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM main_sessions WHERE exploration_id=$1 AND seq=$2)`, s.expID, seq).Scan(&exists)
	return exists, err
}

// DeleteMainSession removes an extra main-agent conversation segment (seq > 0)
// along with its activity history while preserving rolled-up token totals in
// token-ledger and leaving the exploration graph/assets/other sessions intact.
func (s *ExplorationStore) DeleteMainSession(seq int) (deleted bool, currentSeg int, err error) {
	if seq <= 0 {
		return false, 0, ErrInvalidMainSessionDelete
	}
	tx, err := s.db.Begin()
	if err != nil {
		return false, 0, err
	}
	defer tx.Rollback()

	res, err := tx.Exec(`DELETE FROM main_sessions WHERE exploration_id=$1 AND seq=$2`, s.expID, seq)
	if err != nil {
		return false, 0, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		if err := tx.QueryRow(`SELECT COALESCE(MAX(seq),0) FROM main_sessions WHERE exploration_id=$1`, s.expID).Scan(&currentSeg); err != nil {
			return false, 0, err
		}
		return false, currentSeg, nil
	}

	rows, err := tx.Query(`SELECT kind, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, created_at
		FROM activity
		WHERE exploration_id=$1 AND worker='mainagent' AND main_seg=$2 AND kind IN ('usage','result')
		ORDER BY id`, s.expID, seq)
	if err != nil {
		return false, 0, err
	}
	tokenBuckets, err := rollupActivityTokenRows(rows)
	if err != nil {
		return false, 0, err
	}

	if _, err := tx.Exec(`DELETE FROM activity WHERE exploration_id=$1 AND worker='mainagent' AND main_seg=$2`, s.expID, seq); err != nil {
		return false, 0, err
	}
	if err := insertTokenLedgerTx(tx, s.expID, fmt.Sprintf("已删除主 Agent #%d 会话的 Token 计量", seq), "deleted_main_seg", int64(seq), tokenBuckets); err != nil {
		return false, 0, err
	}
	if err := tx.QueryRow(`SELECT COALESCE(MAX(seq),0) FROM main_sessions WHERE exploration_id=$1`, s.expID).Scan(&currentSeg); err != nil {
		return false, 0, err
	}
	if err := tx.Commit(); err != nil {
		return false, 0, err
	}
	return true, currentSeg, nil
}

// ActivityDetail lazily returns the full detail blob for one step.
func (s *ExplorationStore) ActivityDetail(id int64) (string, error) {
	var d sql.NullString
	err := s.db.QueryRow(`SELECT detail FROM activity WHERE id=$1 AND exploration_id=$2`, id, s.expID).Scan(&d)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return d.String, err
}

// scanTrace reads the summary-only column set shared by the worker-trace tools
// (ActivityTrace / ActivityTraceSearch). Detail is never selected here — it is
// pulled separately, on demand, via ActivityByIDs.
func scanTrace(rows RowSet) ([]Activity, error) {
	out := []Activity{}
	for rows.Next() {
		var a Activity
		if err := rows.Scan(&a.ID, &a.NodeID, &a.Worker, &a.Kind, &a.Tool, &a.IsError, &a.Summary); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

const traceCols = `id, node_id, COALESCE(worker,''), COALESCE(kind,''), COALESCE(tool,''), is_error, COALESCE(summary,'')`

// ActivityTrace lists one work's steps (by intent/node id) for the trace tools:
// summaries only (detail is lazy — fetch via ActivityByIDs). thinking/usage rows
// are dropped so the caller sees the work's actions + observations, not the
// model's internal reasoning or token-accounting noise.
func (s *ExplorationStore) ActivityTrace(nodeID int64, limit int) ([]Activity, error) {
	if limit <= 0 {
		limit = 500
	}
	rows, err := s.db.Query(`SELECT `+traceCols+`
FROM activity WHERE exploration_id=$1 AND node_id=$2 AND kind NOT IN ('thinking','usage')
ORDER BY id LIMIT $3`, s.expID, nodeID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanTrace(rows)
}

// ActivityTraceForTerminalIntent returns one inherited work trace only while its
// source intent is still terminal at query time.
func (s *ExplorationStore) ActivityTraceForTerminalIntent(nodeID int64, limit int) ([]Activity, error) {
	if limit <= 0 {
		limit = 500
	}
	rows, err := s.db.Query(`SELECT a.id, a.node_id, COALESCE(a.worker,''), COALESCE(a.kind,''), COALESCE(a.tool,''), a.is_error, COALESCE(a.summary,'')
	FROM activity a
	JOIN exploration_nodes n ON n.id=a.node_id AND n.exploration_id=a.exploration_id
	WHERE a.exploration_id=$1 AND a.node_id=$2 AND n.kind='intent'
	  AND n.state IN `+IntentTerminalStatesSQL+`
	  AND a.kind NOT IN ('thinking','usage')
	ORDER BY a.id LIMIT $3`, s.expID, nodeID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanTrace(rows)
}

// ActivityTraceTail 取一条 work **最近**的 limit 步（升序返回），语义同 ActivityTrace。
func (s *ExplorationStore) ActivityTraceTail(nodeID int64, limit int) ([]Activity, error) {
	if limit <= 0 {
		limit = 500
	}
	rows, err := s.db.Query(`SELECT `+traceCols+`
FROM activity WHERE exploration_id=$1 AND node_id=$2 AND kind NOT IN ('thinking','usage')
ORDER BY id DESC LIMIT $3`, s.expID, nodeID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out, err := scanTrace(rows)
	if err != nil {
		return nil, err
	}
	reverseActivities(out)
	return out, nil
}

// ActivityTraceTailForTerminalIntent 是继承任务的尾部 trace（终态门同 ActivityTraceForTerminalIntent）。
func (s *ExplorationStore) ActivityTraceTailForTerminalIntent(nodeID int64, limit int) ([]Activity, error) {
	if limit <= 0 {
		limit = 500
	}
	rows, err := s.db.Query(`SELECT a.id, a.node_id, COALESCE(a.worker,''), COALESCE(a.kind,''), COALESCE(a.tool,''), a.is_error, COALESCE(a.summary,'')
	FROM activity a
	JOIN exploration_nodes n ON n.id=a.node_id AND n.exploration_id=a.exploration_id
	WHERE a.exploration_id=$1 AND a.node_id=$2 AND n.kind='intent'
	  AND n.state IN `+IntentTerminalStatesSQL+`
	  AND a.kind NOT IN ('thinking','usage')
	ORDER BY a.id DESC LIMIT $3`, s.expID, nodeID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out, err := scanTrace(rows)
	if err != nil {
		return nil, err
	}
	reverseActivities(out)
	return out, nil
}

// ActivityTraceSearch finds steps whose summary OR detail matches q
// (case-insensitive), returning summaries only. nodeID != nil scopes to one work;
// nil searches across ALL works (node_id IS NOT NULL — planner/main steps have no
// node_id, so this cleanly means "worker traces"). thinking/usage rows dropped.
func (s *ExplorationStore) ActivityTraceSearch(nodeID *int64, q string, limit int) ([]Activity, error) {
	if limit <= 0 {
		limit = 100
	}
	like := "%" + q + "%"
	var rows RowSet
	var err error
	if nodeID != nil {
		rows, err = s.db.Query(`SELECT `+traceCols+`
FROM activity WHERE exploration_id=$1 AND node_id=$2 AND kind NOT IN ('thinking','usage')
AND (summary ILIKE $3 OR detail ILIKE $3) ORDER BY id LIMIT $4`, s.expID, *nodeID, like, limit)
	} else {
		rows, err = s.db.Query(`SELECT `+traceCols+`
FROM activity WHERE exploration_id=$1 AND node_id IS NOT NULL AND kind NOT IN ('thinking','usage')
AND (summary ILIKE $2 OR detail ILIKE $2) ORDER BY id LIMIT $3`, s.expID, like, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanTrace(rows)
}

// ActivityTraceSearchForTerminalIntent is the scoped inherited search variant;
// terminal eligibility is evaluated by the same statement that reads the rows.
func (s *ExplorationStore) ActivityTraceSearchForTerminalIntent(nodeID int64, q string, limit int) ([]Activity, error) {
	if limit <= 0 {
		limit = 100
	}
	like := "%" + q + "%"
	rows, err := s.db.Query(`SELECT a.id, a.node_id, COALESCE(a.worker,''), COALESCE(a.kind,''), COALESCE(a.tool,''), a.is_error, COALESCE(a.summary,'')
	FROM activity a
	JOIN exploration_nodes n ON n.id=a.node_id AND n.exploration_id=a.exploration_id
	WHERE a.exploration_id=$1 AND a.node_id=$2 AND n.kind='intent'
	  AND n.state IN `+IntentTerminalStatesSQL+`
	  AND a.kind NOT IN ('thinking','usage')
	  AND (a.summary ILIKE $3 OR a.detail ILIKE $3)
	ORDER BY a.id LIMIT $4`, s.expID, nodeID, like, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanTrace(rows)
}

// ActivityTraceSearchTerminalIntents searches inherited worker history without
// exposing planner/main rows or work that is still open/running in the source.
func (s *ExplorationStore) ActivityTraceSearchTerminalIntents(q string, limit int) ([]Activity, error) {
	if limit <= 0 {
		limit = 100
	}
	like := "%" + q + "%"
	rows, err := s.db.Query(`SELECT a.id, a.node_id, COALESCE(a.worker,''), COALESCE(a.kind,''), COALESCE(a.tool,''), a.is_error, COALESCE(a.summary,'')
	FROM activity a
	JOIN exploration_nodes n ON n.id=a.node_id AND n.exploration_id=a.exploration_id
	WHERE a.exploration_id=$1 AND n.kind='intent'
	  AND n.state IN `+IntentTerminalStatesSQL+`
	  AND a.kind NOT IN ('thinking','usage')
	  AND (a.summary ILIKE $2 OR a.detail ILIKE $2)
	ORDER BY a.id LIMIT $3`, s.expID, like, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanTrace(rows)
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

// ActivityTraceSearchExcluding keyword-searches every node's steps in this
// exploration EXCEPT one node's own (excludeNodeID) — so a worker's
// search_all_worker_traces doesn't return its own in-progress trace (which is
// already in its context). excludeNodeID<=0 → no exclusion (searches all nodes).
func (s *ExplorationStore) ActivityTraceSearchExcluding(excludeNodeID int64, q string, limit int) ([]Activity, error) {
	if excludeNodeID <= 0 {
		return s.ActivityTraceSearch(nil, q, limit)
	}
	if limit <= 0 {
		limit = 100
	}
	like := "%" + q + "%"
	rows, err := s.db.Query(`SELECT `+traceCols+`
FROM activity WHERE exploration_id=$1 AND node_id IS NOT NULL AND node_id <> $2
AND kind NOT IN ('thinking','usage')
AND (summary ILIKE $3 OR detail ILIKE $3) ORDER BY id LIMIT $4`, s.expID, excludeNodeID, like, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanTrace(rows)
}

// ActivityByIDs loads full detail for specific step ids (the trace drill-down),
// scoped to this exploration. thinking rows are skipped (never returned, even if
// their id is asked for). Order is ascending id, not the input order.
func (s *ExplorationStore) ActivityByIDs(ids []int64) ([]Activity, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	ph := make([]string, len(ids))
	args := make([]any, len(ids)+1)
	args[0] = s.expID
	for i, id := range ids {
		ph[i] = fmt.Sprintf("$%d", i+2)
		args[i+1] = id
	}
	rows, err := s.db.Query(`SELECT id, node_id, COALESCE(kind,''), COALESCE(tool,''), is_error, COALESCE(detail,'')
FROM activity WHERE exploration_id=$1 AND kind<>'thinking' AND id IN (`+strings.Join(ph, ",")+`) ORDER BY id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Activity{}
	for rows.Next() {
		var a Activity
		if err := rows.Scan(&a.ID, &a.NodeID, &a.Kind, &a.Tool, &a.IsError, &a.Detail); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// ActivityByIDsForTerminalIntents is the inherited-detail read boundary. It
// deliberately excludes node-less planner/main rows, non-intent activities, live
// source work, and thinking. Local callers that need legacy behavior use
// ActivityByIDs instead.
func (s *ExplorationStore) ActivityByIDsForTerminalIntents(ids []int64) ([]Activity, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	ph := make([]string, len(ids))
	args := make([]any, len(ids)+1)
	args[0] = s.expID
	for i, id := range ids {
		ph[i] = fmt.Sprintf("$%d", i+2)
		args[i+1] = id
	}
	rows, err := s.db.Query(`SELECT a.id, a.node_id, COALESCE(a.kind,''), COALESCE(a.tool,''), a.is_error, COALESCE(a.detail,'')
	FROM activity a
	JOIN exploration_nodes n ON n.id=a.node_id AND n.exploration_id=a.exploration_id
		WHERE a.exploration_id=$1 AND a.kind NOT IN ('thinking','usage') AND n.kind='intent'
	  AND n.state IN `+IntentTerminalStatesSQL+`
	  AND a.id IN (`+strings.Join(ph, ",")+`) ORDER BY a.id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Activity{}
	for rows.Next() {
		var a Activity
		if err := rows.Scan(&a.ID, &a.NodeID, &a.Kind, &a.Tool, &a.IsError, &a.Detail); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// AddStandaloneFinding writes a finding to the standalone findings table, which
// persists across task deletion (task_id / node_id become NULL when the task or
// exploration node is deleted). taskID and nodeID may be 0 (stored as NULL).
func (s *ExplorationStore) AddStandaloneFinding(taskID, nodeID int64, vulnclass, name, severity, summary, evidence, worker string, assetIDs []int64) (int64, error) {
	return s.db.AddFinding(taskID, nodeID, vulnclass, name, severity, summary, evidence, worker, assetIDs)
}

// IntentIDsForActivityIDs 把一批 activity id 映射回它们所属的意图节点。
// 自动归纳痕迹时用它把「哪条命令」还原成「哪条意图」——痕迹的连线来源就靠这个。
// 无意图归属（主 Agent 的本机命令）的 activity 不出现在结果里。
func (s *ExplorationStore) IntentIDsForActivityIDs(ids []int64) (map[int64]int64, error) {
	out := map[int64]int64{}
	if len(ids) == 0 {
		return out, nil
	}
	args := make([]any, 0, len(ids)+1)
	args = append(args, s.expID)
	marks := make([]string, 0, len(ids))
	for _, id := range ids {
		args = append(args, id)
		marks = append(marks, "$"+fmt.Sprint(len(args)))
	}
	rows, err := s.db.Query(`SELECT a.id, a.node_id FROM activity a
JOIN exploration_nodes n ON n.id=a.node_id AND n.exploration_id=a.exploration_id
WHERE a.exploration_id=$1 AND a.id IN (`+strings.Join(marks, ",")+`) AND n.kind='intent'`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var activityID, intentID int64
		if err := rows.Scan(&activityID, &intentID); err != nil {
			return nil, err
		}
		out[activityID] = intentID
	}
	return out, rows.Err()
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

const frontierFairWait = 15 * time.Minute

func frontierOverdue(n *Node, now time.Time) bool {
	since := intentActiveSince(n)
	return !since.IsZero() && now.Sub(since) >= frontierFairWait
}

// FrontierForIDs reuses the normal claimability predicate for the bounded
// continuation set captured before goal drain. It does not bypass strict edges.
func (s *ExplorationStore) FrontierForIDs(ids []int64) ([]*Node, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := s.db.Query(`SELECT `+nodeCols+` FROM exploration_nodes n
 WHERE n.exploration_id=$1 AND n.kind='intent' AND n.state='open' AND n.id=ANY($2::bigint[])
 AND `+intentClaimableSQL+` ORDER BY n.priority DESC,n.id ASC`, s.expID, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanNodes(rows)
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
