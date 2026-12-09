package db

import (
	"database/sql"
	"encoding/json"
	"time"
)

// LLMQuotaSnapshot is the last successful provider-side balance query for one
// LLM profile. It is display-only: routing never reads it.
type LLMQuotaSnapshot struct {
	ProfileID int64           `json:"profile_id"`
	Template  string          `json:"template"`
	Snapshot  json.RawMessage `json:"snapshot,omitempty"`
	CheckedAt *time.Time      `json:"checked_at,omitempty"`
	LastError string          `json:"last_error,omitempty"`
	UpdatedAt time.Time       `json:"updated_at"`
}

// LLMUsageWindowTotals is local metered token usage for one profile name.
type LLMUsageWindowTotals struct {
	Tokens5h int64 `json:"tokens_5h"`
	Tokens7d int64 `json:"tokens_7d"`
}

// GetLLMQuotaSnapshots returns every cached quota snapshot keyed by profile id.
func (d *DB) GetLLMQuotaSnapshots() (map[int64]LLMQuotaSnapshot, error) {
	rows, err := d.Query(`SELECT profile_id, COALESCE(template,''), snapshot, checked_at, COALESCE(last_error,''), updated_at
FROM llm_quota_snapshots`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]LLMQuotaSnapshot{}
	for rows.Next() {
		var r LLMQuotaSnapshot
		var snap []byte
		var checked sql.NullTime
		if err := rows.Scan(&r.ProfileID, &r.Template, &snap, &checked, &r.LastError, &r.UpdatedAt); err != nil {
			return nil, err
		}
		if len(snap) > 0 {
			r.Snapshot = json.RawMessage(snap)
		}
		if checked.Valid {
			t := checked.Time
			r.CheckedAt = &t
		}
		out[r.ProfileID] = r
	}
	return out, rows.Err()
}

// SaveLLMQuotaSnapshot writes the latest query result (or sanitized error). The
// previous snapshot is kept on error so the UI can show stale data plus reason.
func (d *DB) SaveLLMQuotaSnapshot(profileID int64, template string, snapshot json.RawMessage, lastError string) error {
	var snap any
	if len(snapshot) > 0 {
		snap = string(snapshot)
	}
	_, err := d.Exec(`INSERT INTO llm_quota_snapshots(profile_id, template, snapshot, checked_at, last_error, updated_at)
VALUES ($1,$2,$3::jsonb,now(),$4,now())
ON CONFLICT (profile_id) DO UPDATE SET
  template=EXCLUDED.template,
  snapshot=COALESCE(EXCLUDED.snapshot, llm_quota_snapshots.snapshot),
  checked_at=CASE WHEN EXCLUDED.snapshot IS NULL THEN llm_quota_snapshots.checked_at ELSE now() END,
  last_error=EXCLUDED.last_error,
  updated_at=now()`, profileID, template, snap, lastError)
	return err
}

// DeleteLLMQuotaSnapshot removes a cached snapshot (profile deletion cascades).
func (d *DB) DeleteLLMQuotaSnapshot(profileID int64) error {
	_, err := d.Exec(`DELETE FROM llm_quota_snapshots WHERE profile_id=$1`, profileID)
	return err
}

// LLMUsageWindowTotals aggregates local metered tokens by profile name for the
// rolling 5-hour and 7-day windows. It is a local usage indicator, not a
// provider-side quota.
func (d *DB) LLMUsageWindowTotals() (map[string]LLMUsageWindowTotals, error) {
	rows, err := d.Query(`SELECT COALESCE(profile_name,''),
  COALESCE(SUM(input_tokens+output_tokens) FILTER (WHERE ts >= now()-interval '5 hours'),0),
  COALESCE(SUM(input_tokens+output_tokens) FILTER (WHERE ts >= now()-interval '7 days'),0)
FROM llm_usage
GROUP BY profile_name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]LLMUsageWindowTotals{}
	for rows.Next() {
		var name string
		var t LLMUsageWindowTotals
		if err := rows.Scan(&name, &t.Tokens5h, &t.Tokens7d); err != nil {
			return nil, err
		}
		out[name] = t
	}
	return out, rows.Err()
}
