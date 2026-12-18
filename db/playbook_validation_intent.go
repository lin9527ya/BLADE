package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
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

// PlaybookValidationIntentIDs 返回本探索图里已存在的自动验证意图（任意状态、
// 含已删除）按 playbook_id 建索引。SeedPlaybookValidationIntents 用它一次查询
// 跳过已触发卡片，避免 Planner 每轮对全部命中卡逐张开事务做 Ensure。
func (s *ExplorationStore) PlaybookValidationIntentIDs() (map[int64]int64, error) {
	out := map[int64]int64{}
	if s == nil || s.db == nil {
		return out, nil
	}
	rows, err := s.db.Query(`SELECT id, COALESCE(payload->>'playbook_id','')
FROM exploration_nodes
WHERE exploration_id=$1 AND kind='intent'
  AND COALESCE(payload->>'intent_kind','')=$2
ORDER BY id`, s.expID, IntentKindPlaybookValidation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var raw string
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		if pid, _ := strconv.ParseInt(strings.TrimSpace(raw), 10, 64); pid > 0 {
			if _, ok := out[pid]; !ok {
				out[pid] = id
			}
		}
	}
	return out, rows.Err()
}

// IntentIsPlaybookValidation reports whether a node is an auto-triggered
// fingerprint playbook validation intent (payload.intent_kind marker).
func IntentIsPlaybookValidation(n *Node) bool {
	if n == nil || len(n.Payload) == 0 {
		return false
	}
	var p struct {
		IntentKind string `json:"intent_kind"`
	}
	return json.Unmarshal(n.Payload, &p) == nil && strings.TrimSpace(p.IntentKind) == IntentKindPlaybookValidation
}

// PlaybookValidationConcurrencyCap returns how many worker slots auto playbook
// validations may occupy concurrently. Validation is auxiliary to autonomous
// exploration: with 4 workers at most 1 slot (max(1, workers/3)), so even a
// large strictly-matched card batch can never occupy every worker or block
// ordinary exploration intents.
func PlaybookValidationConcurrencyCap(workers int) int {
	if workers <= 0 {
		workers = 4
	}
	cap := workers / 3
	if cap < 1 {
		cap = 1
	}
	return cap
}

// PlaybookValidationCleanupResult summarizes a strict-match cleanup pass.
type PlaybookValidationCleanupResult struct {
	Examined int `json:"examined"`
	Valid    int `json:"valid"`
	Invalid  int `json:"invalid"`
	Deleted  int `json:"deleted"`
}

// CleanupInvalidPlaybookValidationIntents deletes (soft-delete) pending auto
// validation intents whose pinned card no longer strictly matches any of the
// intent's anchored assets (or the card is missing/deprecated/low-confidence).
// It fixes stale intents created before strict fingerprint matching landed, so
// old tasks do not keep executing wrong cards. Valid intents are left intact.
func (s *ExplorationStore) CleanupInvalidPlaybookValidationIntents(as *AssetStore, reason string) (PlaybookValidationCleanupResult, error) {
	var out PlaybookValidationCleanupResult
	if s == nil || s.db == nil || as == nil {
		return out, nil
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "自动验证清理：当前资产指纹不再严格匹配或卡片不可自动验证"
	}
	type candidate struct {
		id      int64
		payload []byte
	}
	rows, err := s.db.Query(`SELECT id, payload FROM exploration_nodes
WHERE exploration_id=$1 AND kind='intent' AND state IN ('open','paused','waiting')
  AND COALESCE(payload->>'intent_kind','')=$2
ORDER BY id`, s.expID, IntentKindPlaybookValidation)
	if err != nil {
		return out, err
	}
	var pending []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.id, &c.payload); err != nil {
			rows.Close()
			return out, err
		}
		pending = append(pending, c)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return out, err
	}
	rows.Close()
	for _, c := range pending {
		out.Examined++
		var p struct {
			PlaybookID int64   `json:"playbook_id"`
			AssetIDs   []int64 `json:"asset_ids"`
		}
		_ = json.Unmarshal(c.payload, &p)
		valid := false
		if p.PlaybookID > 0 {
			card, gerr := as.GetPlaybook(p.PlaybookID)
			if gerr != nil {
				return out, gerr
			}
			if PlaybookAutoValidationEligible(card) {
				assetIDs := p.AssetIDs
				if len(assetIDs) == 0 {
					assetIDs, _ = s.AssetIDsForNode(c.id)
				}
				if len(assetIDs) > 0 {
					assets, aerr := as.GetByIDs(assetIDs)
					if aerr != nil {
						return out, aerr
					}
					for _, a := range assets {
						if StrictPlaybookMatch(card.Fingerprint, AssetPlaybookFingerprint(a)) {
							valid = true
							break
						}
					}
				}
			}
		}
		if valid {
			out.Valid++
			continue
		}
		out.Invalid++
		if _, _, derr := s.SoftDeleteIntent(c.id, reason); derr != nil {
			if errors.Is(derr, ErrIntentStateConflict) {
				continue
			}
			return out, derr
		}
		out.Deleted++
	}
	return out, nil
}

// PlaybookValidationIntentStates 按状态汇总本探索图的自动验证意图数量
// （含 deleted/failed/negative 等），供任务详情/播报板展示自动验证进度。
func (s *ExplorationStore) PlaybookValidationIntentStates() (map[string]int, error) {
	out := map[string]int{}
	if s == nil || s.db == nil {
		return out, nil
	}
	rows, err := s.db.Query(`SELECT COALESCE(state,''), COUNT(*)
FROM exploration_nodes
WHERE exploration_id=$1 AND kind='intent'
  AND COALESCE(payload->>'intent_kind','')=$2
GROUP BY state`, s.expID, IntentKindPlaybookValidation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var state string
		var count int
		if err := rows.Scan(&state, &count); err != nil {
			return nil, err
		}
		out[state] = count
	}
	return out, rows.Err()
}
