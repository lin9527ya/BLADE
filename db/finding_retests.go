package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const FindingRetestAgentKey = "retester"

var ErrRetestNotRunning = errors.New("本次复测已结束或尚未开始，请从漏洞详情发起新的复测")

// FindingRetest is an immutable historical test once its conversation turn ends.
// Snapshot is only loaded for the agent, never sent with the history list.
type FindingRetest struct {
	ID               int64           `json:"id"`
	FindingID        int64           `json:"finding_id"`
	ConversationID   *int64          `json:"conversation_id"`
	Status           string          `json:"status"`
	Verdict          string          `json:"verdict"`
	Notes            string          `json:"notes"`
	Snapshot         json.RawMessage `json:"snapshot,omitempty"`
	Summary          string          `json:"summary"`
	Evidence         string          `json:"evidence"`
	BaselineEvidence string          `json:"baseline_evidence,omitempty"`
	ProofEvidence    string          `json:"proof_evidence,omitempty"`
	ControlEvidence  string          `json:"control_evidence,omitempty"`
	TriadStatus      string          `json:"triad_status,omitempty"`
	Error            string          `json:"error"`
	CreatedAt        time.Time       `json:"created_at"`
	StartedAt        *time.Time      `json:"started_at"`
	FinishedAt       *time.Time      `json:"finished_at"`
}

// RetestTriad carries structured 3-part independent falsification evidence:
// baseline (normal/control request), proof (minimal trigger + echo), and
// control (negative control ruling out WAF/cache/generic responses).
type RetestTriad struct {
	BaselineEvidence string `json:"baseline_evidence,omitempty"`
	ProofEvidence    string `json:"proof_evidence,omitempty"`
	ControlEvidence  string `json:"control_evidence,omitempty"`
}

const retestCols = `id, finding_id, conversation_id, status, verdict, notes, summary, evidence, COALESCE(baseline_evidence,''), COALESCE(proof_evidence,''), COALESCE(control_evidence,''), COALESCE(triad_status,''), error, created_at, started_at, finished_at`

// ActiveFindingRetest is the small status payload polled by the findings list.
// Finding IDs use the same string representation as the findings API.
type ActiveFindingRetest struct {
	ID             int64  `json:"id"`
	FindingID      int64  `json:"finding_id,string"`
	ConversationID int64  `json:"conversation_id"`
	Status         string `json:"status"`
}

func (d *DB) ListActiveFindingRetests(ctx context.Context) ([]ActiveFindingRetest, error) {
	rows, err := d.QueryContext(ctx, `SELECT id, finding_id, conversation_id, status FROM finding_retests
	WHERE status IN ('pending','running') AND conversation_id IS NOT NULL ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []ActiveFindingRetest{}
	for rows.Next() {
		var item ActiveFindingRetest
		if err := rows.Scan(&item.ID, &item.FindingID, &item.ConversationID, &item.Status); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func scanRetest(row interface{ Scan(...any) error }) (*FindingRetest, error) {
	r := &FindingRetest{}
	err := row.Scan(&r.ID, &r.FindingID, &r.ConversationID, &r.Status, &r.Verdict, &r.Notes,
		&r.Summary, &r.Evidence, &r.BaselineEvidence, &r.ProofEvidence, &r.ControlEvidence, &r.TriadStatus,
		&r.Error, &r.CreatedAt, &r.StartedAt, &r.FinishedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return r, err
}

// CreateFindingRetest atomically snapshots the source, creates its conversation
// and persists the first message. A finding row lock deduplicates simultaneous
// clicks across clients; an existing active run is returned without dispatching.
func (d *DB) CreateFindingRetest(ctx context.Context, findingID int64, notes string) (*FindingRetest, *Conversation, bool, error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, false, err
	}
	defer tx.Rollback()
	if err := LockFindingEvidenceTx(tx, findingID, nil); err != nil {
		if errors.Is(err, ErrFindingNotFound) {
			return nil, nil, false, sql.ErrNoRows
		}
		return nil, nil, false, err
	}
	var title string
	var snapshot []byte
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(NULLIF(f.name,''), NULLIF(f.vulnclass,''), '未分类'),
	jsonb_build_object('finding', to_jsonb(f),
	 'assets', COALESCE((SELECT jsonb_agg(to_jsonb(a)) FROM assets a WHERE f.asset_ids @> to_jsonb(ARRAY[a.id])), '[]'::jsonb),
	 'constraints', COALESCE((SELECT jsonb_agg(to_jsonb(c)) FROM task_constraints c JOIN tasks t ON t.exploration_id=c.exploration_id WHERE t.id=f.task_id), '[]'::jsonb))
	FROM findings f WHERE f.id=$1 FOR UPDATE OF f`, findingID).Scan(&title, &snapshot)
	if err != nil {
		return nil, nil, false, err
	}
	r, err := scanRetest(tx.QueryRowContext(ctx, `SELECT `+retestCols+` FROM finding_retests WHERE finding_id=$1 AND status IN ('pending','running')`, findingID))
	if err != nil {
		return nil, nil, false, err
	}
	if r != nil {
		return r, nil, false, nil
	}
	// Keep the title within the same limit as ordinary conversations.
	if runes := []rune(title); len(runes) > 100 {
		title = string(runes[:100])
	}
	c, err := scanConv(tx.QueryRowContext(ctx, `INSERT INTO conversations(agent_key,title) VALUES ($1,$2) RETURNING `+convCols,
		FindingRetestAgentKey, fmt.Sprintf("复测 #%d · %s", findingID, title)))
	if err != nil {
		return nil, nil, false, err
	}
	r, err = scanRetest(tx.QueryRowContext(ctx, `INSERT INTO finding_retests(finding_id,conversation_id,notes,snapshot) VALUES ($1,$2,$3,$4) RETURNING `+retestCols,
		findingID, c.ID, strings.TrimSpace(notes), snapshot))
	if err != nil {
		return nil, nil, false, err
	}
	msg := r.InitialMessage()
	_, err = tx.ExecContext(ctx, `INSERT INTO conversation_activities(conversation_id,worker,kind,summary,detail) VALUES ($1,$2,'user',$3,$4)`,
		c.ID, FindingRetestAgentKey, fmt.Sprintf("请复测漏洞 #%d", findingID), msg)
	if err != nil {
		return nil, nil, false, err
	}
	if err = tx.Commit(); err != nil {
		return nil, nil, false, err
	}
	return r, &c, true, nil
}

func (r *FindingRetest) InitialMessage() string {
	msg := fmt.Sprintf("请复测漏洞 #%d。先调用 get_finding_retest_context 读取本会话关联的原始证据与约束，再执行针对性验证，最后调用 record_finding_retest_result 保存结论。", r.FindingID)
	if r.Notes != "" {
		msg += "\n\n本次复测补充说明：\n" + r.Notes
	}
	return msg
}

func (d *DB) ListFindingRetests(findingID int64) ([]*FindingRetest, error) {
	rows, err := d.Query(`SELECT `+retestCols+` FROM finding_retests WHERE finding_id=$1 ORDER BY id DESC`, findingID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*FindingRetest{}
	for rows.Next() {
		r, err := scanRetest(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (d *DB) FindingRetestForConversation(ctx context.Context, conversationID int64) (*FindingRetest, error) {
	r, err := scanRetest(d.QueryRowContext(ctx, `SELECT `+retestCols+` FROM finding_retests WHERE conversation_id=$1`, conversationID))
	if err != nil || r == nil {
		return r, err
	}
	err = d.QueryRowContext(ctx, `SELECT snapshot FROM finding_retests WHERE id=$1`, r.ID).Scan(&r.Snapshot)
	return r, err
}

// FailPendingRetestForConversation seals a conversation's unfinished retest when
// the runner could not even load it — the retest ID is unknown on that path, so
// the conversation ID is the only handle. Without it a transient read error
// leaves the row 'pending' forever: the findings list keeps showing 复测中 and
// every later 发起复测 is deduped against a run that is not happening, with only
// a process restart (RecoverFindingRetests) able to clear it.
func (d *DB) FailPendingRetestForConversation(conversationID int64, reason string) error {
	err := d.withRetestMutation(context.Background(), "conversation_id", conversationID, func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE finding_retests SET status='failed', error=$2, finished_at=now() WHERE conversation_id=$1 AND status IN ('pending','running')`, conversationID, reason)
		return err
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	return err
}

func (d *DB) StartFindingRetest(ctx context.Context, id int64) (bool, error) {
	var n int64
	err := d.withRetestMutation(ctx, "id", id, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE finding_retests SET status='running', started_at=now() WHERE id=$1 AND status='pending'`, id)
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		return err
	})
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return n == 1, err
}

// RecordFindingRetestResult never accepts a finding ID: ownership comes from the
// runtime conversation. Identical retries are safe; a second verdict is refused.
func (d *DB) RecordFindingRetestResult(ctx context.Context, conversationID int64, verdict, summary, evidence string) error {
	_, _, err := d.RecordFindingRetestResultWithTriad(ctx, conversationID, verdict, summary, evidence, RetestTriad{}, false)
	return err
}

// evaluateRetestTriad checks structured 3-part independent falsification
// completeness (baseline + proof + negative control) for reproduced/fixed verdicts.
func evaluateRetestTriad(verdict string, triad RetestTriad) (status string, warnings []string) {
	if verdict == "inconclusive" {
		return "not_required", nil
	}
	hasBase := strings.TrimSpace(triad.BaselineEvidence) != ""
	hasProof := strings.TrimSpace(triad.ProofEvidence) != ""
	hasCtrl := strings.TrimSpace(triad.ControlEvidence) != ""
	if verdict == "reproduced" {
		if !hasBase {
			warnings = append(warnings, "缺少 baseline_evidence（未触发/正常对照基线响应）")
		}
		if !hasProof {
			warnings = append(warnings, "缺少 proof_evidence（本次独立复现的最小触发请求与回显）")
		}
		if !hasCtrl {
			warnings = append(warnings, "缺少 control_evidence（负对照反证：排除 WAF 统一拦截/缓存/空壳 200）")
		}
	} else if verdict == "fixed" {
		if !hasBase {
			warnings = append(warnings, "缺少 baseline_evidence（正常请求/合法路径仍可用的对照）")
		}
		if !hasCtrl && !hasProof {
			warnings = append(warnings, "缺少 control_evidence/proof_evidence（原触发条件已失效的实测对比）")
		}
	}
	if len(warnings) == 0 {
		return "complete", nil
	}
	return "partial_warn", warnings
}

// RecordFindingRetestResultWithTriad validates evidence freshness, rejects
// verbatim self-copy of original finding evidence, and checks structured 3-part
// falsification evidence (warn or block depending on blockOnMissing).
func (d *DB) RecordFindingRetestResultWithTriad(ctx context.Context, conversationID int64, verdict, summary, evidence string, triad RetestTriad, blockOnMissing bool) (string, []string, error) {
	if verdict != "reproduced" && verdict != "fixed" && verdict != "inconclusive" {
		return "", nil, errors.New("verdict 必须为 reproduced / fixed / inconclusive")
	}
	summary, evidence = strings.TrimSpace(summary), strings.TrimSpace(evidence)
	triad.BaselineEvidence = strings.TrimSpace(triad.BaselineEvidence)
	triad.ProofEvidence = strings.TrimSpace(triad.ProofEvidence)
	triad.ControlEvidence = strings.TrimSpace(triad.ControlEvidence)
	if summary == "" || evidence == "" {
		return "", nil, errors.New("summary 与 evidence 不能为空；无法确认时说明实际检查及阻塞原因")
	}
	if len(summary) > 16000 || len(evidence) > 128000 ||
		len(triad.BaselineEvidence) > 32000 || len(triad.ProofEvidence) > 32000 || len(triad.ControlEvidence) > 32000 {
		return "", nil, errors.New("复测结论过长（summary ≤ 16KB，evidence ≤ 128KB，三要素字段各 ≤ 32KB）")
	}
	triadStatus, warnings := evaluateRetestTriad(verdict, triad)
	if blockOnMissing && len(warnings) > 0 {
		return triadStatus, warnings, fmt.Errorf("独立三要素复核门禁未通过：%s（请补齐结构化字段，或如实记录 inconclusive）", strings.Join(warnings, "；"))
	}
	err := d.withRetestMutation(ctx, "conversation_id", conversationID, func(tx *sql.Tx) error {
		var retestID int64
		var origEvidence string
		if err := tx.QueryRowContext(ctx, `SELECT id, COALESCE(snapshot->'finding'->>'evidence','') FROM finding_retests WHERE conversation_id=$1 AND status='running'`, conversationID).Scan(&retestID, &origEvidence); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrRetestNotRunning
			}
			return err
		}
		// Reject verbatim copy-paste of original finding evidence on reproduced/fixed verdicts.
		if (verdict == "reproduced" || verdict == "fixed") && len(strings.TrimSpace(origEvidence)) >= 60 && strings.TrimSpace(origEvidence) == evidence {
			return errors.New("独立复测禁止直接照搬原漏洞 evidence 作为复测结论，必须提供本次独立复测的新观察")
		}
		res, err := tx.ExecContext(ctx, `UPDATE finding_retests
SET verdict=$2, summary=$3, evidence=$4, baseline_evidence=$5, proof_evidence=$6, control_evidence=$7, triad_status=$8
WHERE conversation_id=$1 AND status='running' AND (verdict='' OR (verdict=$2 AND summary=$3 AND evidence=$4))`,
			conversationID, verdict, summary, evidence, triad.BaselineEvidence, triad.ProofEvidence, triad.ControlEvidence, triadStatus)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrRetestNotRunning
		}
		return verifyRetestEvidencePostsTx(tx, retestID, conversationID, verdict)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, ErrRetestNotRunning
	}
	return triadStatus, warnings, err
}

// verifyRetestEvidencePostsTx enforces the review's evidence-freshness rule:
// a "reproduced" or "fixed" verdict must be backed by at least one tool result
// recorded in THIS retest conversation AFTER it started. Old material quoted
// from the snapshot cannot prove "still broken" or "now fixed" — it only proves
// what the original report said, which is exactly what the review is supposed
// to check for itself.
//
// inconclusive is exempt: its contract is "I looked and could not confirm", and
// an empty-evidence inconclusive is the honest outcome when the environment
// blocks the test entirely (the evidence text still has to explain why, which
// RecordFindingRetestResult already enforces).
func verifyRetestEvidencePostsTx(tx *sql.Tx, retestID int64, conversationID int64, verdict string) error {
	if verdict != "reproduced" && verdict != "fixed" {
		return nil
	}
	var posts int
	err := tx.QueryRow(`SELECT COUNT(*) FROM conversation_activities ca
JOIN finding_retests r ON r.conversation_id=ca.conversation_id AND r.id=$1
WHERE ca.conversation_id=$2 AND ca.kind IN ('tool_use','tool_result')
  AND ca.created_at >= COALESCE(r.started_at, r.created_at)`, retestID, conversationID).Scan(&posts)
	if err != nil {
		return err
	}
	if posts == 0 {
		return errors.New("复测结论缺乏本次复核产生的观察：reproduced/fixed 至少需要一条本次会话开始后的工具执行记录；没有就如实写 inconclusive 并说明阻塞")
	}
	return nil
}

// FinishFindingRetest seals the result. Cancellation/failure takes precedence
// over a staged verdict so an interrupted test cannot appear successfully fixed.
// Only a newly completed fixed verdict updates triage, in the same transaction.
func (d *DB) FinishFindingRetest(id int64, status, reason string) error {
	if status != "completed" && status != "failed" && status != "stopped" {
		return errors.New("invalid terminal retest status")
	}
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Lock the finding before the retest, matching creation and cascading deletion.
	var findingID int64
	err = tx.QueryRow(`SELECT f.id FROM findings f WHERE f.id=(SELECT finding_id FROM finding_retests WHERE id=$1) `, id).Scan(&findingID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // Finding/retest already deleted.
	}
	if err != nil {
		return err
	}
	if err := LockFindingEvidenceTx(tx, findingID, nil); err != nil {
		if errors.Is(err, ErrFindingNotFound) {
			return nil
		}
		return err
	}
	var finalStatus, verdict string
	err = tx.QueryRow(`UPDATE finding_retests SET
	status=CASE WHEN $2='completed' AND verdict='' THEN 'failed' ELSE $2 END,
	error=CASE WHEN $2='completed' AND verdict='' THEN 'Agent 未保存复测结论，请查看会话后重新复测' ELSE $3 END,
	finished_at=now() WHERE id=$1 AND status IN ('pending','running') RETURNING status,verdict`, id, status, reason).Scan(&finalStatus, &verdict)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // A replay must not overwrite a later manual triage decision.
	}
	if err != nil {
		return err
	}
	if finalStatus == "completed" && verdict == "fixed" {
		// 走带通知的版本，与人工在详情页改状态共用同一套语义。
		//
		// 此前这里是裸的 UPDATE：复测判「已修复」时状态确实变了，但配了
		// on_status_change 的渠道完全收不到推送——状态在界面上悄悄变了，
		// 运维要打开平台才知道。状态更新与推送事件必须一起落库，
		// SetFindingStatusTx 内部处理了「状态没变就不登记」等细节。
		// 用 context.Background()：本函数整条都是无 ctx 的旧风格（d.Begin()/
		// tx.QueryRow/tx.Exec），没有可传递的取消信号，硬加一个 ctx 参数会
		// 牵动 server 侧调用点与多处测试，超出本次改动的范围。
		if _, _, _, _, err := SetFindingStatusTx(context.Background(), tx, findingID, FindingFixed); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (d *DB) RecoverFindingRetests() error {
	_, err := d.Exec(`UPDATE finding_retests SET status='stopped', error='服务重启，复测已中断，请重新发起', finished_at=now() WHERE status IN ('pending','running')`)
	return err
}
