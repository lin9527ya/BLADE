package db

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/lin9527ya/blade/safefs"
)

// ToolInvocation is the unified, platform-owned view of one agent tool call
// used by the Guard/Judge and evidence review. It deliberately stores only
// digests of arguments/results (never raw secrets) and exposes stable IDs:
// call_id = tool_use activity id, result_activity_id = paired tool_result.
type ToolInvocation struct {
	CallID           int64     `json:"call_id"`
	ToolUseID        string    `json:"tool_use_id,omitempty"`
	Tool             string    `json:"tool"`
	Worker           string    `json:"worker,omitempty"`
	NodeID           *int64    `json:"node_id,omitempty"`
	Status           string    `json:"status"` // not_started | succeeded | failed | unknown
	ArgsDigest       string    `json:"args_digest,omitempty"`
	ResultDigest     string    `json:"result_digest,omitempty"`
	ResultActivityID int64     `json:"result_activity_id,omitempty"`
	CreatedAt        time.Time `json:"created_at"`
}

// ResolvedArtifact is a platform-resolved artifact reference. The host path is
// intentionally omitted; callers address artifacts only by sha256/execution id.
type ResolvedArtifact struct {
	ArtifactID   string `json:"artifact_id"` // execution:<id> or sha256:<hex>
	ExecutionID  int64  `json:"execution_id"`
	Tool         string `json:"tool"`
	Producer     string `json:"producer"`
	Status       string `json:"status"`
	OutputBytes  int64  `json:"output_bytes"`
	OutputSHA256 string `json:"output_sha256"`
	Verified     bool   `json:"verified"`
	Verification string `json:"verification,omitempty"`
	Excerpt      string `json:"excerpt,omitempty"`
}

func digestString(s string) string {
	if s == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func invocationStatus(resultID int64, isError bool, hasResult bool) string {
	if !hasResult || resultID == 0 {
		return "not_started"
	}
	if isError {
		return "failed"
	}
	return "succeeded"
}

// ToolInvocations returns recent tool calls with pairing status and digests of
// arguments/result summaries for the Judge/observer. It never returns raw
// argument text or host paths.
func (s *ExplorationStore) ToolInvocations(intentID int64, limit int) ([]ToolInvocation, error) {
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	rows, err := s.db.Query(`SELECT c.id, c.tool_use_id, COALESCE(c.tool,''), COALESCE(c.worker,''), c.node_id,
       COALESCE(c.detail,''), COALESCE(c.summary,''), c.created_at,
       COALESCE(r.id,0), COALESCE(r.is_error,false), COALESCE(r.detail,''), COALESCE(r.summary,'')
FROM activity c
LEFT JOIN LATERAL (
  SELECT id, is_error, detail, summary FROM activity r
  WHERE r.exploration_id=c.exploration_id AND r.tool_use_id=c.tool_use_id AND r.kind='tool_result'
  ORDER BY r.id DESC LIMIT 1
) r ON true
WHERE c.exploration_id=$1 AND c.kind='tool_use'
  AND ($2=0 OR c.node_id=$2)
ORDER BY c.id DESC LIMIT $3`, s.expID, intentID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ToolInvocation{}
	for rows.Next() {
		var inv ToolInvocation
		var nodeID sql.NullInt64
		var cDetail, cSummary, rDetail, rSummary string
		var resultID int64
		var isError bool
		if err := rows.Scan(&inv.CallID, &inv.ToolUseID, &inv.Tool, &inv.Worker, &nodeID,
			&cDetail, &cSummary, &inv.CreatedAt, &resultID, &isError, &rDetail, &rSummary); err != nil {
			return nil, err
		}
		if inv.ToolUseID == "" {
			continue
		}
		if nodeID.Valid {
			v := nodeID.Int64
			inv.NodeID = &v
		}
		inv.ResultActivityID = resultID
		hasResult := resultID > 0 || rSummary != "" || rDetail != ""
		inv.Status = invocationStatus(resultID, isError, hasResult)
		argsRaw := cDetail
		if argsRaw == "" {
			argsRaw = cSummary
		}
		resultRaw := rDetail
		if resultRaw == "" {
			resultRaw = rSummary
		}
		inv.ArgsDigest = digestString(argsRaw)
		inv.ResultDigest = digestString(resultRaw)
		out = append(out, inv)
	}
	return out, rows.Err()
}

// ResolveToolInvocation resolves a platform call_id (tool_use activity id) to a
// verified invocation. It never accepts a filesystem path or arbitrary SQL id.
func (s *ExplorationStore) ResolveToolInvocation(callID int64) (*ToolInvocation, error) {
	if callID <= 0 {
		return nil, errors.New("call_id 无效")
	}
	rows, err := s.ToolInvocations(0, 200)
	if err != nil {
		return nil, err
	}
	for i := range rows {
		if rows[i].CallID == callID {
			return &rows[i], nil
		}
	}
	// Fall back to a direct bounded query if the call is older than the recent window.
	inv := &ToolInvocation{CallID: callID}
	var nodeID sql.NullInt64
	var cDetail, cSummary, rDetail, rSummary string
	var resultID int64
	var isError bool
	err = s.db.QueryRow(`SELECT c.tool_use_id, COALESCE(c.tool,''), COALESCE(c.worker,''), c.node_id,
       COALESCE(c.detail,''), COALESCE(c.summary,''), c.created_at,
       COALESCE(r.id,0), COALESCE(r.is_error,false), COALESCE(r.detail,''), COALESCE(r.summary,'')
FROM activity c
LEFT JOIN LATERAL (
  SELECT id, is_error, detail, summary FROM activity r
  WHERE r.exploration_id=c.exploration_id AND r.tool_use_id=c.tool_use_id AND r.kind='tool_result'
  ORDER BY r.id DESC LIMIT 1
) r ON true
WHERE c.exploration_id=$1 AND c.id=$2 AND c.kind='tool_use'`, s.expID, callID).Scan(
		&inv.ToolUseID, &inv.Tool, &inv.Worker, &nodeID, &cDetail, &cSummary, &inv.CreatedAt,
		&resultID, &isError, &rDetail, &rSummary)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errors.New("tool invocation 不存在或不属于本任务")
	}
	if err != nil {
		return nil, err
	}
	if nodeID.Valid {
		v := nodeID.Int64
		inv.NodeID = &v
	}
	inv.ResultActivityID = resultID
	inv.Status = invocationStatus(resultID, isError, resultID > 0 || rSummary != "" || rDetail != "")
	argsRaw := cDetail
	if argsRaw == "" {
		argsRaw = cSummary
	}
	resultRaw := rDetail
	if resultRaw == "" {
		resultRaw = rSummary
	}
	inv.ArgsDigest = digestString(argsRaw)
	inv.ResultDigest = digestString(resultRaw)
	return inv, nil
}

// ResolveArtifactRef resolves a platform artifact reference
// ("sha256:<64hex>" or "execution:<id>") within this task, re-hashes the file
// and returns a bounded excerpt. Host paths are never exposed.
func (s *ExplorationStore) ResolveArtifactRef(ref string) (*ResolvedArtifact, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, errors.New("artifact 引用为空")
	}
	var scan func(...any) error
	switch {
	case strings.HasPrefix(ref, "execution:"):
		id := strings.TrimPrefix(ref, "execution:")
		var execID int64
		if _, err := fmt.Sscanf(id, "%d", &execID); err != nil || execID <= 0 {
			return nil, errors.New("execution 引用无效")
		}
		scan = s.db.QueryRow(`SELECT e.id, e.tool, COALESCE(e.worker,''), e.status, e.output_path, e.output_bytes,
       COALESCE(e.output_sha256,''), COALESCE(e.command,'')
FROM tool_executions e JOIN tasks t ON e.task_id=t.id::text
WHERE t.exploration_id=$1 AND e.id=$2`, s.expID, execID).Scan
	case strings.HasPrefix(ref, "sha256:"):
		ref = strings.TrimPrefix(ref, "sha256:")
		fallthrough
	default:
		sha := strings.ToLower(strings.TrimSpace(ref))
		if len(sha) != 64 {
			return nil, errors.New("artifact 引用必须是 execution:<id> 或 64 位 sha256")
		}
		if _, err := hex.DecodeString(sha); err != nil {
			return nil, errors.New("sha256 无效")
		}
		scan = s.db.QueryRow(`SELECT e.id, e.tool, COALESCE(e.worker,''), e.status, e.output_path, e.output_bytes,
       COALESCE(e.output_sha256,''), COALESCE(e.command,'')
FROM tool_executions e JOIN tasks t ON e.task_id=t.id::text
WHERE t.exploration_id=$1 AND e.output_sha256=$2 AND e.output_path<>''
ORDER BY CASE WHEN e.status='completed' THEN 0 ELSE 1 END, e.id DESC LIMIT 1`, s.expID, sha).Scan
	}
	var out ResolvedArtifact
	var path, command string
	var shaQuery string
	if !strings.HasPrefix(ref, "execution:") {
		shaQuery = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(ref, "sha256:")))
	}
	if err := scan(&out.ExecutionID, &out.Tool, &out.Producer, &out.Status, &path, &out.OutputBytes,
		&out.OutputSHA256, &command); err != nil {
		if errors.Is(err, sql.ErrNoRows) && shaQuery != "" {
			var cTool, cPath string
			var cBytes int64
			if cerr := s.db.QueryRow(`SELECT tool, path, bytes FROM content_artifacts WHERE exploration_id=$1 AND sha256=$2`,
				s.expID, shaQuery).Scan(&cTool, &cPath, &cBytes); cerr == nil {
				out.Tool = cTool
				out.Producer = cTool
				out.Status = "completed"
				path = cPath
				out.OutputBytes = cBytes
				out.OutputSHA256 = shaQuery
			} else if errors.Is(cerr, sql.ErrNoRows) {
				return nil, errors.New("artifact 不存在或不属于本任务")
			} else {
				return nil, cerr
			}
		} else if errors.Is(err, sql.ErrNoRows) {
			return nil, errors.New("artifact 不存在或不属于本任务")
		} else {
			return nil, err
		}
	}
	_ = command
	out.ArtifactID = fmt.Sprintf("execution:%d", out.ExecutionID)
	if out.OutputSHA256 != "" {
		out.ArtifactID = "sha256:" + out.OutputSHA256
	}
	if out.Producer == "" {
		out.Producer = out.Tool
	}
	if out.OutputSHA256 != "" {
		f, err := safefs.OpenFile(path, os.O_RDONLY, 0)
		if err != nil {
			out.Verification = "unreadable"
			return &out, nil
		}
		defer f.Close()
		h := sha256.New()
		if _, err := io.Copy(h, f); err != nil {
			out.Verification = "read_error"
			return &out, nil
		}
		got := hex.EncodeToString(h.Sum(nil))
		out.Verified = strings.EqualFold(got, out.OutputSHA256)
		if out.Verified {
			out.Verification = "sha256_verified"
		} else {
			out.Verification = "sha256_mismatch"
		}
		if out.Verified {
			_, _ = f.Seek(0, io.SeekStart)
			buf := make([]byte, 512)
			n, _ := f.Read(buf)
			out.Excerpt = string(buf[:n])
		}
	} else {
		out.Verification = "no_digest"
	}
	return &out, nil
}

// RecentArtifactRefs lists recent execution artifacts for this task as
// platform-resolved refs (IDs/digests only, no host paths, no full-file
// re-hash) for the judge ledger.
func (s *ExplorationStore) RecentArtifactRefs(limit int) ([]ResolvedArtifact, error) {
	if limit <= 0 {
		limit = 3
	}
	if limit > 20 {
		limit = 20
	}
	rows, err := s.db.Query(`SELECT e.id, e.tool, COALESCE(e.worker,''), e.status, e.output_bytes, COALESCE(e.output_sha256,'')
FROM tool_executions e JOIN tasks t ON e.task_id=t.id::text
WHERE t.exploration_id=$1 AND e.output_path<>''
ORDER BY e.id DESC LIMIT $2`, s.expID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ResolvedArtifact, 0, limit)
	for rows.Next() {
		var a ResolvedArtifact
		if err := rows.Scan(&a.ExecutionID, &a.Tool, &a.Producer, &a.Status, &a.OutputBytes, &a.OutputSHA256); err != nil {
			return nil, err
		}
		a.ArtifactID = "execution:" + fmt.Sprint(a.ExecutionID)
		if a.OutputSHA256 != "" {
			a.ArtifactID = "sha256:" + a.OutputSHA256
		}
		if a.Producer == "" {
			a.Producer = a.Tool
		}
		a.Verification = "ref_only"
		out = append(out, a)
	}
	return out, rows.Err()
}
