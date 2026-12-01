package db

import (
	"context"
	"database/sql"
	"fmt"
)

// repairGoalIntentLineage only backfills the origin→intent fallback edge for
// legacy intents. Goal→intent spawns are the current goal-decomposition axis and
// must survive restarts; goal nodes also no longer get an origin→goal edge
// (schema.sql removes old ones). Never delete goal lineage here.
func repairGoalIntentLineage(ctx context.Context, conn *sql.Conn) error {
	if _, err := conn.ExecContext(ctx, `
INSERT INTO exploration_edges(exploration_id, src_id, rel, dst_id)
SELECT i.exploration_id, o.id, 'derived_from', i.id
FROM exploration_nodes i
JOIN exploration_nodes o
  ON o.exploration_id = i.exploration_id AND o.kind = 'fact' AND o.state = 'origin'
WHERE i.kind = 'intent'
  AND NOT EXISTS (
    SELECT 1 FROM exploration_edges d
    WHERE d.exploration_id = i.exploration_id AND d.dst_id = i.id AND d.rel = 'derived_from'
  )
  AND NOT EXISTS (
    SELECT 1 FROM exploration_edges d
    WHERE d.exploration_id = i.exploration_id AND d.src_id = i.id AND d.rel = 'depends_on'
  )
ON CONFLICT DO NOTHING`); err != nil {
		return fmt.Errorf("link intents to origin: %w", err)
	}
	return nil
}
