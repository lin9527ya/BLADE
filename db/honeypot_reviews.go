package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// HoneypotReview records an operator/model-reviewable suspected decoy signal.
// It is advisory: storing or confirming a review never auto-stops a task.
type HoneypotReview struct {
	ID            int64           `json:"id"`
	ExplorationID int64           `json:"exploration_id"`
	AssetID       int64           `json:"asset_id,omitempty"`
	Host          string          `json:"host,omitempty"`
	SignalKind    string          `json:"signal_kind"`
	Evidence      json.RawMessage `json:"evidence,omitempty"`
	Status        string          `json:"status"`
	Note          string          `json:"note,omitempty"`
	CreatedBy     string          `json:"created_by,omitempty"`
	ReviewedBy    string          `json:"reviewed_by,omitempty"`
	CreatedAt     time.Time       `json:"created_at"`
	UpdatedAt     time.Time       `json:"updated_at"`
}

var validHoneypotReviewStatus = map[string]bool{
	"suspected": true, "reviewing": true, "confirmed_decoy": true, "dismissed": true,
}

func validHoneypotReviewStatusValue(status string) bool {
	return validHoneypotReviewStatus[strings.ToLower(strings.TrimSpace(status))]
}

// RecordHoneypotReview upserts a passive/behavioral signal into this task's
// review ledger. A human-dismissed/confirmed record keeps its status on repeat
// sightings; evidence is refreshed.
func (s *ExplorationStore) RecordHoneypotReview(assetID int64, host, kind string, evidence map[string]any) (*HoneypotReview, error) {
	host = strings.ToLower(strings.TrimSpace(host))
	kind = strings.TrimSpace(kind)
	if kind == "" {
		return nil, errors.New("signal_kind 不能为空")
	}
	if assetID < 0 {
		assetID = 0
	}
	raw := []byte("{}")
	if len(evidence) > 0 {
		if b, err := json.Marshal(evidence); err == nil {
			raw = b
		}
	}
	var id int64
	err := s.db.QueryRow(`INSERT INTO asset_honeypot_reviews(exploration_id, asset_id, host, signal_kind, evidence, status)
VALUES($1,$2,$3,$4,$5,'suspected')
ON CONFLICT (exploration_id, asset_id, host, signal_kind)
DO UPDATE SET evidence=EXCLUDED.evidence, updated_at=now()
RETURNING id`, s.expID, assetID, host, kind, string(raw)).Scan(&id)
	if err != nil {
		return nil, err
	}
	return s.getHoneypotReview(id)
}

func (s *ExplorationStore) getHoneypotReview(id int64) (*HoneypotReview, error) {
	row := s.db.QueryRow(`SELECT id, exploration_id, asset_id, host, signal_kind, evidence, status, note,
       created_by, reviewed_by, created_at, updated_at
FROM asset_honeypot_reviews WHERE id=$1 AND exploration_id=$2`, id, s.expID)
	var r HoneypotReview
	var ev []byte
	if err := row.Scan(&r.ID, &r.ExplorationID, &r.AssetID, &r.Host, &r.SignalKind, &ev, &r.Status,
		&r.Note, &r.CreatedBy, &r.ReviewedBy, &r.CreatedAt, &r.UpdatedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	r.Evidence = append(json.RawMessage(nil), ev...)
	return &r, nil
}

// ListHoneypotReviews lists this task's decoy/consumption-honeypot review rows,
// optionally filtered by status.
func (s *ExplorationStore) ListHoneypotReviews(status string, limit int) ([]HoneypotReview, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	status = strings.ToLower(strings.TrimSpace(status))
	rows, err := s.db.Query(`SELECT id, exploration_id, asset_id, host, signal_kind, evidence, status, note,
       created_by, reviewed_by, created_at, updated_at
FROM asset_honeypot_reviews
WHERE exploration_id=$1 AND ($2='' OR status=$2)
ORDER BY CASE status WHEN 'suspected' THEN 0 WHEN 'reviewing' THEN 1 ELSE 2 END,
         updated_at DESC, id DESC LIMIT $3`, s.expID, status, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []HoneypotReview{}
	for rows.Next() {
		var r HoneypotReview
		var ev []byte
		if err := rows.Scan(&r.ID, &r.ExplorationID, &r.AssetID, &r.Host, &r.SignalKind, &ev, &r.Status,
			&r.Note, &r.CreatedBy, &r.ReviewedBy, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, err
		}
		r.Evidence = append(json.RawMessage(nil), ev...)
		out = append(out, r)
	}
	return out, rows.Err()
}

// ReviewHoneypotReview records a human/planner review decision
// (suspected/reviewing/confirmed_decoy/dismissed). It never mutates scheduling.
func (s *ExplorationStore) ReviewHoneypotReview(id int64, status, note, reviewer string) (*HoneypotReview, error) {
	status = strings.ToLower(strings.TrimSpace(status))
	if !validHoneypotReviewStatusValue(status) {
		return nil, errors.New("status 必须是 suspected/reviewing/confirmed_decoy/dismissed")
	}
	note = strings.TrimSpace(note)
	if len(note) > 2000 {
		note = note[:2000]
	}
	reviewer = strings.TrimSpace(reviewer)
	if reviewer == "" {
		reviewer = "operator"
	}
	res, err := s.db.Exec(`UPDATE asset_honeypot_reviews
SET status=$3, note=$4, reviewed_by=$5, updated_at=now()
WHERE id=$1 AND exploration_id=$2`, id, s.expID, status, note, reviewer)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, sql.ErrNoRows
	}
	return s.getHoneypotReview(id)
}
