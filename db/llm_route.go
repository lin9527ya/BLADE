package db

import (
	"database/sql"
	"strconv"
	"time"
)

// LLMRouteTransition is one recorded llm_switch / llm_failover activity row.
// It is observed history, not current configuration.
type LLMRouteTransition struct {
	ID        int64     `json:"id"`
	Kind      string    `json:"kind"`
	Worker    string    `json:"worker,omitempty"`
	Summary   string    `json:"summary,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// RecentLLMTransitions returns the newest LLM route transitions for a task.
func (d *DB) RecentLLMTransitions(taskID string, limit int) ([]LLMRouteTransition, error) {
	if limit <= 0 {
		limit = 50
	}
	id, err := strconv.ParseInt(taskID, 10, 64)
	if err != nil || id <= 0 {
		return nil, nil
	}
	rows, err := d.Query(`
SELECT a.id, COALESCE(a.kind,''), COALESCE(a.worker,''), COALESCE(a.summary,''), a.created_at
FROM activity a
JOIN tasks t ON t.exploration_id=a.exploration_id
WHERE t.id=$1 AND a.kind IN ('llm_switch','llm_failover') AND t.deleted_at IS NULL
ORDER BY a.id DESC LIMIT $2`, id, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []LLMRouteTransition{}
	for rows.Next() {
		var row LLMRouteTransition
		if err := rows.Scan(&row.ID, &row.Kind, &row.Worker, &row.Summary, &row.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// LLMRouteLastUsed is the newest llm_usage row for one task lane. It answers
// "what actually ran", not "what the chain is configured to run".
type LLMRouteLastUsed struct {
	Worker      string    `json:"worker"`
	ProfileName string    `json:"profile_name,omitempty"`
	Model       string    `json:"model,omitempty"`
	Status      string    `json:"status,omitempty"`
	At          time.Time `json:"at"`
}

// RecentLLMUsageForTaskLane returns the newest metering row for a task lane.
// Missing rows return (nil, nil). lane="" means the worker lane.
func (d *DB) RecentLLMUsageForTaskLane(taskID, lane string) (*LLMRouteLastUsed, error) {
	if taskID == "" {
		return nil, nil
	}
	if lane == "" {
		lane = "worker"
	}
	var row LLMRouteLastUsed
	var ts time.Time
	err := d.QueryRow(`
SELECT ts, COALESCE(worker,''), COALESCE(profile_name,''), COALESCE(model,''), COALESCE(status,'')
FROM llm_usage
WHERE task_id=$1 AND worker=$2
ORDER BY id DESC LIMIT 1`, taskID, lane).Scan(&ts, &row.Worker, &row.ProfileName, &row.Model, &row.Status)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	row.At = ts
	return &row, nil
}
