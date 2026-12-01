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

const SrcReportAgentKey = "src_reporter"

var ErrSrcReportNotRunning = errors.New("当前 SRC 报告生成任务已结束或尚未启动，请重新发起")

// SrcScreenshotMeta records metadata about a packet/result screenshot captured for an SRC report.
type SrcScreenshotMeta struct {
	Filename  string `json:"filename"`
	Caption   string `json:"caption,omitempty"`
	SourceMCP string `json:"source_mcp,omitempty"`
	Method    string `json:"method,omitempty"`
	URL       string `json:"url,omitempty"`
	CreatedAt string `json:"created_at,omitempty"`
}

// FindingSrcReport stores one generated or in-flight SRC report for a task finding.
type FindingSrcReport struct {
	ID             int64               `json:"id"`
	TaskID         int64               `json:"task_id"`
	FindingID      int64               `json:"finding_id"`
	ConversationID *int64              `json:"conversation_id,omitempty"`
	Status         string              `json:"status"`
	MCPServer      string              `json:"mcp_server"`
	Notes          string              `json:"notes"`
	ReportMD       string              `json:"report_md"`
	Screenshots    []SrcScreenshotMeta `json:"screenshots"`
	Snapshot       json.RawMessage     `json:"snapshot,omitempty"`
	Error          string              `json:"error"`
	CreatedAt      time.Time           `json:"created_at"`
	StartedAt      *time.Time          `json:"started_at,omitempty"`
	FinishedAt     *time.Time          `json:"finished_at,omitempty"`
}

const srcReportCols = `id, task_id, finding_id, conversation_id, status, mcp_server, notes, report_md, screenshots, error, created_at, started_at, finished_at`

func scanSrcReport(row interface{ Scan(...any) error }) (*FindingSrcReport, error) {
	r := &FindingSrcReport{}
	var shotsRaw []byte
	err := row.Scan(
		&r.ID, &r.TaskID, &r.FindingID, &r.ConversationID, &r.Status,
		&r.MCPServer, &r.Notes, &r.ReportMD, &shotsRaw, &r.Error,
		&r.CreatedAt, &r.StartedAt, &r.FinishedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(shotsRaw) > 0 {
		_ = json.Unmarshal(shotsRaw, &r.Screenshots)
	}
	if r.Screenshots == nil {
		r.Screenshots = []SrcScreenshotMeta{}
	}
	return r, nil
}

func (d *DB) withSrcReportMutation(ctx context.Context, key string, id int64, fn func(*sql.Tx) error) error {
	return d.WithEvidenceTx(ctx, func(tx *sql.Tx) error {
		var taskID int64
		if err := tx.QueryRow(`SELECT task_id FROM finding_src_reports WHERE `+key+`=$1`, id).Scan(&taskID); err != nil {
			return err
		}
		if err := LockTaskEvidenceTx(tx, taskID); err != nil {
			return err
		}
		return fn(tx)
	})
}

// InitialMessage builds the user message seeded into the src_reporter conversation.
func (r *FindingSrcReport) InitialMessage() string {
	var b strings.Builder
	fmt.Fprintf(&b, "请为任务 #%d 的漏洞 #%d 生成标准 SRC 报告。", r.TaskID, r.FindingID)
	if strings.TrimSpace(r.MCPServer) != "" {
		fmt.Fprintf(&b, "优先使用 %q MCP 获取真实 HTTP 请求/响应流量并完成截图。", strings.TrimSpace(r.MCPServer))
	} else {
		b.WriteString("请使用已接入的 Burp 或 Yakit MCP 获取真实 HTTP 请求/响应流量并完成截图。")
	}
	b.WriteString("先调用 get_src_report_context 读取完整上下文与 MCP 工具清单，再通过 MCP 拉取流量并调用 capture_mcp_packet_screenshot 截图落盘，最后调用 save_finding_src_report 保存严格符合格式的 Markdown 报告。")
	if strings.TrimSpace(r.Notes) != "" {
		b.WriteString("\n\n操作员补充说明：\n")
		b.WriteString(strings.TrimSpace(r.Notes))
	}
	return b.String()
}

// CreateFindingSrcReport atomically snapshots the finding & task context, deduplicates
// concurrent clicks on the same (task_id, finding_id), and inserts the conversation row.
func (d *DB) CreateFindingSrcReport(ctx context.Context, taskID, findingID int64, mcpServer, notes string) (*FindingSrcReport, *Conversation, bool, error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, false, err
	}
	defer tx.Rollback()

	if err := LockTaskEvidenceTx(tx, taskID); err != nil {
		return nil, nil, false, err
	}
	if err := LockFindingEvidenceTx(tx, findingID, nil); err != nil {
		if errors.Is(err, ErrFindingNotFound) {
			return nil, nil, false, sql.ErrNoRows
		}
		return nil, nil, false, err
	}

	var title string
	var snapshot []byte
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(NULLIF(f.name,''), NULLIF(f.vulnclass,''), '未分类'),
	jsonb_build_object(
	  'task_id', $2::bigint,
	  'finding', to_jsonb(f),
	  'assets', COALESCE((SELECT jsonb_agg(to_jsonb(a)) FROM assets a WHERE f.asset_ids @> to_jsonb(ARRAY[a.id])), '[]'::jsonb),
	  'traffic_bindings', COALESCE((
	    SELECT jsonb_agg(jsonb_build_object(
	      'id', ftb.id, 'role', ftb.role, 'note', ftb.note,
	      'method', tes.method, 'url', tes.url, 'status', tes.status, 'content_type', tes.content_type
	    ) ORDER BY ftb.position, ftb.id)
	    FROM finding_traffic_bindings ftb
	    JOIN traffic_evidence_snapshots tes ON tes.id = ftb.snapshot_id
	    WHERE ftb.finding_id = f.id
	  ), '[]'::jsonb)
	)
	FROM findings f WHERE f.id=$1 FOR UPDATE OF f`, findingID, taskID).Scan(&title, &snapshot)
	if err != nil {
		return nil, nil, false, err
	}

	existing, err := scanSrcReport(tx.QueryRowContext(ctx,
		`SELECT `+srcReportCols+` FROM finding_src_reports WHERE task_id=$1 AND finding_id=$2 AND status IN ('pending','running')`,
		taskID, findingID))
	if err != nil {
		return nil, nil, false, err
	}
	if existing != nil {
		return existing, nil, false, nil
	}

	if runes := []rune(title); len(runes) > 90 {
		title = string(runes[:90])
	}
	c, err := scanConv(tx.QueryRowContext(ctx, `INSERT INTO conversations(agent_key,title) VALUES ($1,$2) RETURNING `+convCols,
		SrcReportAgentKey, fmt.Sprintf("SRC报告 · #%d %s", findingID, title)))
	if err != nil {
		return nil, nil, false, err
	}

	r, err := scanSrcReport(tx.QueryRowContext(ctx,
		`INSERT INTO finding_src_reports(task_id,finding_id,conversation_id,mcp_server,notes,snapshot) VALUES ($1,$2,$3,$4,$5,$6) RETURNING `+srcReportCols,
		taskID, findingID, c.ID, strings.TrimSpace(mcpServer), strings.TrimSpace(notes), snapshot))
	if err != nil {
		return nil, nil, false, err
	}

	msg := r.InitialMessage()
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO conversation_activities(conversation_id,worker,kind,summary,detail) VALUES ($1,$2,'user',$3,$4)`,
		c.ID, SrcReportAgentKey, fmt.Sprintf("生成 SRC 报告 · task#%d finding#%d", taskID, findingID), msg); err != nil {
		return nil, nil, false, err
	}
	if err := tx.Commit(); err != nil {
		return nil, nil, false, err
	}
	return r, &c, true, nil
}

func (d *DB) FindingSrcReportForConversation(ctx context.Context, conversationID int64) (*FindingSrcReport, error) {
	r, err := scanSrcReport(d.QueryRowContext(ctx, `SELECT `+srcReportCols+` FROM finding_src_reports WHERE conversation_id=$1`, conversationID))
	if err != nil || r == nil {
		return r, err
	}
	err = d.QueryRowContext(ctx, `SELECT snapshot FROM finding_src_reports WHERE id=$1`, r.ID).Scan(&r.Snapshot)
	return r, err
}

func (d *DB) StartFindingSrcReport(ctx context.Context, id int64) (bool, error) {
	var n int64
	err := d.withSrcReportMutation(ctx, "id", id, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE finding_src_reports SET status='running', started_at=now() WHERE id=$1 AND status='pending'`, id)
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

func (d *DB) FailPendingSrcReportForConversation(conversationID int64, reason string) error {
	err := d.withSrcReportMutation(context.Background(), "conversation_id", conversationID, func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE finding_src_reports SET status='failed', error=$2, finished_at=now() WHERE conversation_id=$1 AND status IN ('pending','running')`,
			conversationID, reason)
		return err
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	return err
}

func (d *DB) SaveFindingSrcReportResult(ctx context.Context, conversationID int64, mcpServer, reportMD string, screenshots []SrcScreenshotMeta) error {
	reportMD = strings.TrimSpace(reportMD)
	if reportMD == "" {
		return errors.New("report_md 不能为空")
	}
	if len(reportMD) > 512*1024 {
		return errors.New("SRC 报告过长（上限 512KB）")
	}
	if screenshots == nil {
		screenshots = []SrcScreenshotMeta{}
	}
	shotsJSON, err := json.Marshal(screenshots)
	if err != nil {
		return err
	}
	err = d.withSrcReportMutation(ctx, "conversation_id", conversationID, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE finding_src_reports
SET mcp_server=CASE WHEN $2<>'' THEN $2 ELSE mcp_server END,
    report_md=$3,
    screenshots=$4::jsonb
WHERE conversation_id=$1 AND status='running'`,
			conversationID, strings.TrimSpace(mcpServer), reportMD, string(shotsJSON))
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return ErrSrcReportNotRunning
		}
		return nil
	})
	if errors.Is(err, sql.ErrNoRows) {
		return ErrSrcReportNotRunning
	}
	return err
}

func (d *DB) FinishFindingSrcReport(id int64, status, reason string) error {
	if status != "completed" && status != "failed" && status != "stopped" {
		return errors.New("invalid terminal src report status")
	}
	return d.withSrcReportMutation(context.Background(), "id", id, func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE finding_src_reports SET
status=CASE WHEN $2='completed' AND report_md='' THEN 'failed' ELSE $2 END,
error=CASE WHEN $2='completed' AND report_md='' THEN 'Agent 未调用 save_finding_src_report 保存报告，请查看会话并重试' ELSE $3 END,
finished_at=now()
WHERE id=$1 AND status IN ('pending','running')`, id, status, reason)
		return err
	})
}

func (d *DB) RecoverFindingSrcReports() error {
	_, err := d.Exec(`UPDATE finding_src_reports SET status='stopped', error='服务重启，SRC 报告生成已中断，请重新发起', finished_at=now() WHERE status IN ('pending','running')`)
	return err
}

// ListTaskLatestSrcReports returns the most recent SRC report record per finding for taskID.
func (d *DB) ListTaskLatestSrcReports(ctx context.Context, taskID int64) ([]*FindingSrcReport, error) {
	rows, err := d.QueryContext(ctx, `SELECT DISTINCT ON (finding_id) `+srcReportCols+`
FROM finding_src_reports
WHERE task_id=$1
ORDER BY finding_id, id DESC`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*FindingSrcReport{}
	for rows.Next() {
		r, err := scanSrcReport(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// LatestCompletedFindingSrcReport returns the latest completed SRC report for (taskID, findingID), if any.
func (d *DB) LatestCompletedFindingSrcReport(ctx context.Context, taskID, findingID int64) (*FindingSrcReport, error) {
	return scanSrcReport(d.QueryRowContext(ctx, `SELECT `+srcReportCols+`
FROM finding_src_reports
WHERE task_id=$1 AND finding_id=$2 AND status='completed' AND report_md<>''
ORDER BY id DESC LIMIT 1`, taskID, findingID))
}

// ListFindingSrcReports returns all historical attempts for (taskID, findingID), newest first.
func (d *DB) ListFindingSrcReports(ctx context.Context, taskID, findingID int64) ([]*FindingSrcReport, error) {
	rows, err := d.QueryContext(ctx, `SELECT `+srcReportCols+`
FROM finding_src_reports
WHERE task_id=$1 AND finding_id=$2
ORDER BY id DESC`, taskID, findingID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*FindingSrcReport{}
	for rows.Next() {
		r, err := scanSrcReport(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
