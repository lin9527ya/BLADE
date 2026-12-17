package db

import (
	"context"
	"strings"
	"time"
)

// ScopeViolation 是一次被范围闸门拦下的越界尝试。只用于展示/纠偏，不参与授权判定；
// 拦截本身由 intercept.CheckScope 完成，这里只是把散落的信号集中成可读台账。
type ScopeViolation struct {
	ID        int64     `json:"id"`
	TaskID    int64     `json:"task_id"`
	Kind      string    `json:"kind"`
	Target    string    `json:"target"`
	Detail    string    `json:"detail"`
	CreatedAt time.Time `json:"created_at"`
}

func clipScopeText(s string, max int) string {
	s = strings.TrimSpace(s)
	if max <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

// RecordScopeViolation 写入一条越界记录。taskID<=0、kind/target 为空时忽略；
// 长度裁剪避免异常输入撑大台账。失败只影响记账，不影响已发生的拦截。
func (d *DB) RecordScopeViolation(ctx context.Context, taskID int64, kind, target, detail string) error {
	if d == nil || taskID <= 0 {
		return nil
	}
	kind = clipScopeText(kind, 32)
	if kind == "" {
		kind = "scope_gate"
	}
	target = clipScopeText(target, 512)
	if target == "" {
		return nil
	}
	detail = clipScopeText(detail, 1000)
	_, err := d.ExecContext(ctx, `
INSERT INTO scope_violations(task_id, kind, target, detail)
VALUES ($1,$2,$3,$4)`, taskID, kind, target, detail)
	return err
}

// RecordScopeViolationBestEffort 是拦截热路径用的版本：最多等 2 秒，失败丢弃。
func (d *DB) RecordScopeViolationBestEffort(taskID int64, kind, target, detail string) {
	if d == nil || taskID <= 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = d.RecordScopeViolation(ctx, taskID, kind, target, detail)
}

// CountScopeViolationsSince 返回窗口内的越界次数，planner 每轮据此纠偏。
func (d *DB) CountScopeViolationsSince(taskID int64, since time.Time) (int, error) {
	if d == nil || taskID <= 0 {
		return 0, nil
	}
	var n int
	err := d.QueryRow(`SELECT count(*) FROM scope_violations WHERE task_id=$1 AND created_at >= $2`, taskID, since).Scan(&n)
	return n, err
}

// ListScopeViolations 返回最近的越界记录（最新在前）。
func (d *DB) ListScopeViolations(taskID int64, limit int) ([]ScopeViolation, error) {
	if d == nil || taskID <= 0 {
		return []ScopeViolation{}, nil
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := d.Query(`
SELECT id, task_id, kind, target, detail, created_at
FROM scope_violations WHERE task_id=$1 ORDER BY id DESC LIMIT $2`, taskID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ScopeViolation{}
	for rows.Next() {
		var v ScopeViolation
		if err := rows.Scan(&v.ID, &v.TaskID, &v.Kind, &v.Target, &v.Detail, &v.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// ExplorationStore 包装：planner 通过当前任务的 store 读取台账。
func (s *ExplorationStore) CountScopeViolationsSince(taskID int64, since time.Time) (int, error) {
	if s == nil || s.db == nil {
		return 0, nil
	}
	return s.db.CountScopeViolationsSince(taskID, since)
}

func (s *ExplorationStore) ListScopeViolations(taskID int64, limit int) ([]ScopeViolation, error) {
	if s == nil || s.db == nil {
		return []ScopeViolation{}, nil
	}
	return s.db.ListScopeViolations(taskID, limit)
}
