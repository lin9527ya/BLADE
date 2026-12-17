package db

import (
	"database/sql"
	"time"
)

// PlaybookTerminalTask is one task that ended (done/failed/timeout/policy_blocked)
// without a met goal — the scheduler's partial-progress playbook sweep candidate.
type PlaybookTerminalTask struct {
	TaskID      int64
	Description string
	Goal        string
	Status      string
	CompletedAt time.Time
}

// TerminalTasksForPlaybookSweep returns live terminal tasks that did not have any
// goal marked met (tasks with met goals are already covered by on_goal_met
// trigger) and have a completion timestamp. The scheduler keeps its own consumed
// set so each completion fires at most once; ordering by id is stable for tests.
func (d *DB) TerminalTasksForPlaybookSweep() ([]PlaybookTerminalTask, error) {
	rows, err := d.Query(`
SELECT t.id, COALESCE(t.description,''), COALESCE(t.goal,''), COALESCE(t.status,''), t.completed_at
FROM tasks t
WHERE t.deleted_at IS NULL
  AND t.status IN ` + TerminalStatusSQL() + `
  AND t.completed_at IS NOT NULL
  AND NOT EXISTS (
      SELECT 1 FROM exploration_nodes g
       WHERE g.exploration_id = t.exploration_id AND g.kind = 'goal' AND g.state = 'met'
  )
ORDER BY t.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PlaybookTerminalTask{}
	for rows.Next() {
		var e PlaybookTerminalTask
		var completed sql.NullTime
		if err := rows.Scan(&e.TaskID, &e.Description, &e.Goal, &e.Status, &completed); err != nil {
			return nil, err
		}
		if !completed.Valid {
			continue
		}
		e.CompletedAt = completed.Time
		out = append(out, e)
	}
	return out, rows.Err()
}
