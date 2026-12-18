package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// IntentKindPlaybookValidation 标记「平台按指纹命中打法自动触发的快速验证意图」。
// payload 里同时带 playbook_id 与 asset_ids；同一任务（exploration）内同一张卡片
// 最多自动触发一次，即使该意图已结束或被用户删除也不会在下轮 Planner 又冒出来。
const IntentKindPlaybookValidation = "playbook_validation"

// EnsurePlaybookValidationIntent atomically ensures one auto-triggered validation
// intent exists for (exploration, playbookID). It returns created=false with the
// existing intent id when the card was already auto-triggered in this task.
func (s *ExplorationStore) EnsurePlaybookValidationIntent(playbookID int64, payload map[string]any, priority int, anchors []int64, origin string) (id int64, created bool, err error) {
	if s == nil || playbookID <= 0 || payload == nil {
		return 0, false, fmt.Errorf("invalid playbook validation intent")
	}
	if priority <= 0 {
		priority = 8
	}
	if origin == "" {
		origin = "playbook_auto"
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return 0, false, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback()
	// Two workers finishing fingerprint updates at once must not create duplicate
	// validation intents for the same card. Lock per (exploration, playbook).
	lockKey := fmt.Sprintf("playbook_validation:%d:%d", s.expID, playbookID)
	if _, err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, lockKey); err != nil {
		return 0, false, err
	}
	var existing int64
	err = tx.QueryRow(`SELECT id FROM exploration_nodes
WHERE exploration_id=$1 AND kind='intent'
  AND COALESCE(payload->>'intent_kind','')=$2
  AND COALESCE(payload->>'playbook_id','')=$3
ORDER BY id LIMIT 1`, s.expID, IntentKindPlaybookValidation, fmt.Sprint(playbookID)).Scan(&existing)
	if err == nil {
		return existing, false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, false, err
	}
	if err := tx.QueryRow(`
INSERT INTO exploration_nodes(exploration_id, kind, payload, priority, state, origin)
VALUES ($1, 'intent', $2::jsonb, $3, 'open', $4)
RETURNING id`, s.expID, string(raw), priority, origin).Scan(&id); err != nil {
		return 0, false, err
	}
	for _, assetID := range anchors {
		if assetID <= 0 {
			continue
		}
		if _, err := tx.Exec(`INSERT INTO exploration_anchors(node_id, asset_id) VALUES ($1,$2) ON CONFLICT DO NOTHING`, id, assetID); err != nil {
			return 0, false, err
		}
	}
	var originID sql.NullInt64
	if err := tx.QueryRow(`SELECT id FROM exploration_nodes
WHERE exploration_id=$1 AND kind='fact' AND state='origin'
ORDER BY id LIMIT 1`, s.expID).Scan(&originID); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, false, err
	}
	if originID.Valid && originID.Int64 > 0 {
		if _, err := tx.Exec(`INSERT INTO exploration_edges(exploration_id, src_id, rel, dst_id)
VALUES ($1,$2,$3,$4) ON CONFLICT (exploration_id, src_id, rel, dst_id) DO NOTHING`, s.expID, originID.Int64, RelDerivedFrom, id); err != nil {
			return 0, false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, false, err
	}
	return id, true, nil
}
