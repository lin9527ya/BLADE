package db

import (
	"database/sql"
	"errors"
	"time"
)

// ExecutionEvent is a normalized, read-only view over the append-only activity
// ledger. Its ID is a valid evidence_meta.source_refs entry (type=activity), so
// workers can anchor observed facts to concrete execution events.
type ExecutionEvent struct {
	ID           int64     `json:"id"`
	Kind         string    `json:"kind"`
	Tool         string    `json:"tool,omitempty"`
	ToolUseID    string    `json:"tool_use_id,omitempty"`
	Worker       string    `json:"worker,omitempty"`
	IsError      bool      `json:"is_error,omitempty"`
	Summary      string    `json:"summary,omitempty"`
	Detail       string    `json:"detail,omitempty"`
	NodeID       *int64    `json:"node_id,omitempty"`
	InputTokens  int       `json:"input_tokens,omitempty"`
	OutputTokens int       `json:"output_tokens,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
}

func (s *ExplorationStore) ExecutionEvents(intentID, after int64, limit int) ([]ExecutionEvent, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	rows, err := s.db.Query(`SELECT id, COALESCE(kind,''), COALESCE(tool,''), COALESCE(tool_use_id,''),
       COALESCE(worker,''), is_error, COALESCE(summary,''), COALESCE(detail,''), node_id,
       COALESCE(input_tokens,0), COALESCE(output_tokens,0), created_at
FROM activity
WHERE exploration_id=$1 AND id>$2
  AND ($3=0 OR node_id=$3)
  AND COALESCE(kind,'') IN ('tool_use','tool_result','result','verification')
ORDER BY id ASC LIMIT $4`, s.expID, after, intentID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ExecutionEvent{}
	for rows.Next() {
		var e ExecutionEvent
		if err := rows.Scan(&e.ID, &e.Kind, &e.Tool, &e.ToolUseID, &e.Worker, &e.IsError,
			&e.Summary, &e.Detail, &e.NodeID, &e.InputTokens, &e.OutputTokens, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// ObserverWatermark persists how far an asynchronous projector has consumed the
// activity stream for one exploration/stream name.
func (s *ExplorationStore) ObserverWatermark(stream string) (int64, error) {
	var seq int64
	err := s.db.QueryRow(`SELECT last_seq FROM observer_watermarks WHERE exploration_id=$1 AND stream=$2`, s.expID, stream).Scan(&seq)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return seq, err
}

func (s *ExplorationStore) SaveObserverWatermark(stream string, seq int64) error {
	_, err := s.db.Exec(`INSERT INTO observer_watermarks(exploration_id,stream,last_seq,updated_at)
VALUES($1,$2,$3,now())
ON CONFLICT (exploration_id,stream) DO UPDATE SET last_seq=GREATEST(observer_watermarks.last_seq, EXCLUDED.last_seq), updated_at=now()`,
		s.expID, stream, seq)
	return err
}

// ExecutionHandle is a compact reference to a hosted tool execution. Its ID is
// a valid evidence_meta.source_refs entry (type=execution).
type ExecutionHandle struct {
	ID           int64  `json:"id"`
	Tool         string `json:"tool"`
	Status       string `json:"status"`
	ExitCode     *int   `json:"exit_code,omitempty"`
	OutputBytes  int64  `json:"output_bytes"`
	OutputSHA256 string `json:"output_sha256,omitempty"`
	Description  string `json:"description,omitempty"`
}

func (s *ExplorationStore) ExecutionHandles(intentID int64, limit int) ([]ExecutionHandle, error) {
	if intentID <= 0 {
		return nil, nil
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	rows, err := s.db.Query(`SELECT e.id, e.tool, e.status, e.exit_code, e.output_bytes, e.output_sha256, COALESCE(e.description,'')
FROM tool_executions e
JOIN tasks t ON e.task_id = t.id::text
WHERE t.exploration_id=$1 AND e.intent_id=$2
ORDER BY e.id DESC LIMIT $3`, s.expID, intentID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ExecutionHandle{}
	for rows.Next() {
		var h ExecutionHandle
		if err := rows.Scan(&h.ID, &h.Tool, &h.Status, &h.ExitCode, &h.OutputBytes, &h.OutputSHA256, &h.Description); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}
