package db

import (
	"database/sql"
)

// GoalsProvedByTx returns the distinct goal ids currently proved by any of the
// given evidence node ids. It is deliberately a targeted edge lookup, not a
// whole-graph scan.
func GoalsProvedByTx(tx *sql.Tx, explorationID int64, evidenceIDs []int64) ([]int64, error) {
	if len(evidenceIDs) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(`SELECT DISTINCT dst_id FROM exploration_edges
WHERE exploration_id=$1 AND rel='proves' AND src_id=ANY($2::bigint[])
ORDER BY dst_id`, explorationID, evidenceIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// RecomputeGoalProofTx revalidates every proves edge of the affected goals after
// evidence was withdrawn/deleted/superseded. A goal stays met only while at least
// one proof remains valid; if none remain it is reopened with an audit reason.
// Invalid edges are removed; goal_proof_refs stay as historical audit rows.
func RecomputeGoalProofTx(tx *sql.Tx, explorationID int64, evidenceIDs []int64, reason string) ([]int64, error) {
	goals, err := GoalsProvedByTx(tx, explorationID, evidenceIDs)
	if err != nil || len(goals) == 0 {
		return nil, err
	}
	return RecomputeGoalIDsProofTx(tx, explorationID, goals, evidenceIDs, reason)
}

// RecomputeGoalIDsProofTx is the explicit-goal variant used when the evidence
// node/edge is about to disappear (delete/unlink). voidEvidenceIDs are treated as
// invalid even if their proves edge is already gone.
func RecomputeGoalIDsProofTx(tx *sql.Tx, explorationID int64, goalIDs, voidEvidenceIDs []int64, reason string) ([]int64, error) {
	if len(goalIDs) == 0 {
		return nil, nil
	}
	void := map[int64]bool{}
	for _, id := range voidEvidenceIDs {
		void[id] = true
	}
	// Lock goals in deterministic order; evidence is already locked/updated by
	// the caller (finding row, node deletion, or supersedes edge).
	rows, err := tx.Query(`SELECT id FROM exploration_nodes
WHERE exploration_id=$1 AND kind='goal' AND id=ANY($2::bigint[]) ORDER BY id FOR UPDATE`, explorationID, goalIDs)
	if err != nil {
		return nil, err
	}
	locked := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		locked = append(locked, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	reopened := []int64{}
	for _, goalID := range locked {
		hasIntents, err := goalHasLinkedIntentsTx(tx, explorationID, goalID)
		if err != nil {
			return nil, err
		}
		type proof struct {
			evidenceID int64
			kind       string
			state      string
			status     string
			severity   string
			vulnclass  string
			name       string
			summary    string
			confidence string
			payload    []byte
			external   bool
		}
		var goalText string
		_ = tx.QueryRow(`SELECT COALESCE(payload->>'text','') FROM exploration_nodes WHERE id=$1 AND exploration_id=$2`, goalID, explorationID).Scan(&goalText)
		proofs := []proof{}
		rows, err := tx.Query(`SELECT p.src_id,n.kind,n.state,COALESCE(f.status,''),COALESCE(f.severity,''),COALESCE(f.vulnclass,''),COALESCE(f.name,''),COALESCE(f.summary,''),COALESCE(n.payload->>'confidence',''),n.payload,COALESCE(p.attrs->'external' = 'true'::jsonb, false)
FROM exploration_edges p
JOIN exploration_nodes n ON n.id=p.src_id AND n.exploration_id=p.exploration_id
LEFT JOIN LATERAL (
  SELECT status,severity,vulnclass,name,summary FROM findings WHERE node_id=n.id AND exploration_id=n.exploration_id ORDER BY id DESC LIMIT 1
) f ON true
WHERE p.exploration_id=$1 AND p.dst_id=$2 AND p.rel='proves'
ORDER BY p.src_id`, explorationID, goalID)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var p proof
			if err := rows.Scan(&p.evidenceID, &p.kind, &p.state, &p.status, &p.severity, &p.vulnclass, &p.name, &p.summary, &p.confidence, &p.payload, &p.external); err != nil {
				rows.Close()
				return nil, err
			}
			proofs = append(proofs, p)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
		valid := []int64{}
		invalid := []int64{}
		for _, p := range proofs {
			if void[p.evidenceID] {
				invalid = append(invalid, p.evidenceID)
				continue
			}
			if err := validateProofEvidenceTx(tx, explorationID, goalID, p.evidenceID, p.kind, p.state, p.status, p.severity, p.vulnclass, p.name, p.summary, p.confidence, p.payload, goalText, p.external, hasIntents); err != nil {
				invalid = append(invalid, p.evidenceID)
				continue
			}
			valid = append(valid, p.evidenceID)
		}
		if len(invalid) > 0 {
			if _, err := tx.Exec(`DELETE FROM exploration_edges
WHERE exploration_id=$1 AND dst_id=$2 AND rel='proves' AND src_id=ANY($3::bigint[])`,
				explorationID, goalID, invalid); err != nil {
				return nil, err
			}
		}
		if len(valid) > 0 {
			continue
		}
		var state string
		if err := tx.QueryRow(`SELECT state FROM exploration_nodes WHERE id=$1 AND exploration_id=$2 AND kind='goal' FOR UPDATE`, goalID, explorationID).Scan(&state); err != nil {
			return nil, err
		}
		if state != "met" {
			continue
		}
		if _, err := tx.Exec(`UPDATE exploration_nodes SET state='open',
  content_version=content_version+1, updated_at=now(),
  payload = payload || jsonb_build_object('reopened_at',to_jsonb(now()),'reopen_reason',$2::text)
WHERE id=$1 AND exploration_id=$3 AND kind='goal' AND state='met'`,
			goalID, reason, explorationID); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(`DELETE FROM exploration_edges WHERE exploration_id=$1 AND dst_id=$2 AND rel='proves'`, explorationID, goalID); err != nil {
			return nil, err
		}
		reopened = append(reopened, goalID)
	}
	return reopened, nil
}

// GoalsImpactedByNodeRemovalTx returns goals whose proves edges originate at
// evidence that the removed nodes still feed through yields/derived_from. It is
// the inverse of the reachability check in validateProofEvidenceTx, used before
// CancelIntent deletes an intent branch. Edges must still exist when this runs.
func GoalsImpactedByNodeRemovalTx(tx *sql.Tx, explorationID int64, roots []int64) ([]int64, error) {
	if len(roots) == 0 {
		return nil, nil
	}
	// Both yields (intent -> evidence) and derived_from (parent -> child intent)
	// point forward src_id -> dst_id, so downstream impact always walks src_id -> dst_id.
	rows, err := tx.Query(`WITH RECURSIVE impact(node_id, depth) AS (
  SELECT unnest($2::bigint[]), 0
  UNION
  SELECT e.dst_id, impact.depth+1
  FROM exploration_edges e
  JOIN impact ON impact.node_id = e.src_id
  WHERE e.exploration_id=$1 AND e.rel IN ('yields','derived_from') AND impact.depth < 16
)
SELECT DISTINCT p.dst_id FROM exploration_edges p
WHERE p.exploration_id=$1 AND p.rel='proves' AND p.src_id IN (SELECT node_id FROM impact)
ORDER BY p.dst_id`, explorationID, roots)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
