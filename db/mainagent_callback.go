package db

import (
	"context"
	"encoding/json"
	"strings"
)

const (
	IntentDispatchedByKey       = "dispatched_by"
	IntentDispatchedByMainAgent = "mainagent"
	IntentMainSegKey            = "main_seg"
)

// IntentCallbackYield is a zero-secret summary of one node yielded by a
// MainAgent-dispatched intent (credentials expose username/kind only, never secret).
type IntentCallbackYield struct {
	ID      int64  `json:"id"`
	Kind    string `json:"kind"`
	State   string `json:"state"`
	Summary string `json:"summary"`
	Detail  string `json:"detail,omitempty"`
}

// IntentCallbackDigest is the compact, secret-free completion report delivered
// back to MainAgent when a Worker finishes an intent dispatched by MainAgent.
type IntentCallbackDigest struct {
	IntentID        int64                 `json:"intent_id"`
	Summary         string                `json:"summary"`
	State           string                `json:"state"`
	SemanticOutcome string                `json:"semantic_outcome,omitempty"`
	SemanticNote    string                `json:"semantic_note,omitempty"`
	ResultStatus    string                `json:"result_status,omitempty"`
	ResultSummary   string                `json:"result_summary,omitempty"`
	OpenQuestions   []string              `json:"open_questions,omitempty"`
	Yields          []IntentCallbackYield `json:"yields,omitempty"`
	FinalWorkerText string                `json:"final_worker_text,omitempty"`
}

// IntentMainCallbackSeg reports whether node was dispatched by (or subscribed to
// by) MainAgent, returning the target MainAgent conversation segment.
func IntentMainCallbackSeg(node *Node) (int, bool) {
	if node == nil || len(node.Payload) == 0 {
		return 0, false
	}
	var p map[string]any
	if json.Unmarshal(node.Payload, &p) != nil || p == nil {
		return 0, false
	}
	dispatchedBy, _ := p[IntentDispatchedByKey].(string)
	if dispatchedBy != IntentDispatchedByMainAgent && node.Origin != IntentDispatchedByMainAgent {
		return 0, false
	}
	rawSeg, hasSeg := p[IntentMainSegKey]
	if !hasSeg || rawSeg == nil {
		return 0, dispatchedBy == IntentDispatchedByMainAgent || node.Origin == IntentDispatchedByMainAgent
	}
	switch v := rawSeg.(type) {
	case float64:
		if v >= 0 {
			return int(v), true
		}
	case int:
		if v >= 0 {
			return v, true
		}
	case int64:
		if v >= 0 {
			return int(v), true
		}
	}
	return 0, false
}

// AttachIntentMainCallback stamps MainAgent callback routing metadata onto an
// existing intent node (used when MainAgent's add_intent deduplicates onto an
// already-live intent so completion still notifies MainAgent).
func (s *ExplorationStore) AttachIntentMainCallback(intentID int64, seg int) error {
	if s == nil || s.db == nil || intentID <= 0 || seg < 0 {
		return nil
	}
	patch, err := json.Marshal(map[string]any{
		IntentDispatchedByKey: IntentDispatchedByMainAgent,
		IntentMainSegKey:      seg,
	})
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`UPDATE exploration_nodes
SET payload = payload || $1::jsonb, content_version = content_version + 1, updated_at = now()
WHERE id = $2 AND exploration_id = $3 AND kind = 'intent'`, string(patch), intentID, s.expID)
	return err
}

// BuildIntentCallbackDigest gathers a bounded, secret-free completion summary
// for one settled intent to deliver back to MainAgent.
func (s *ExplorationStore) BuildIntentCallbackDigest(ctx context.Context, intentID int64, terminalState string) (*IntentCallbackDigest, error) {
	out := &IntentCallbackDigest{
		IntentID: intentID,
		State:    strings.TrimSpace(terminalState),
	}
	if s == nil || s.db == nil || intentID <= 0 {
		return out, nil
	}
	err := s.ReadSnapshot(ctx, func(_ *DB, view *ExplorationStore) error {
		node, err := view.GetNode(intentID)
		if err != nil || node == nil {
			return err
		}
		if out.State == "" {
			out.State = node.State
		}
		out.SemanticOutcome = strings.TrimSpace(node.SemanticOutcome)
		out.SemanticNote = strings.TrimSpace(node.SemanticNote)
		var p map[string]any
		if json.Unmarshal(node.Payload, &p) == nil && p != nil {
			out.Summary, _ = p["summary"].(string)
			out.Summary = strings.TrimSpace(out.Summary)
			if res, ok := p["result"].(map[string]any); ok {
				out.ResultStatus, _ = res["status"].(string)
				out.ResultSummary, _ = res["summary"].(string)
				if oqs, ok := res["open_questions"].([]any); ok {
					for _, raw := range oqs {
						if s, ok := raw.(string); ok && strings.TrimSpace(s) != "" {
							out.OpenQuestions = append(out.OpenQuestions, strings.TrimSpace(s))
						}
					}
				}
			}
		}

		// Yielded nodes (facts/findings/footholds/credentials/hypotheses), secret-free.
		rows, qerr := view.db.QueryContext(ctx, `
SELECT d.id, d.kind, d.state, d.payload
FROM exploration_edges e
JOIN exploration_nodes d ON d.id = e.dst_id AND d.exploration_id = e.exploration_id
WHERE e.exploration_id = $1 AND e.src_id = $2 AND e.rel = 'yields'
  AND d.kind IN ('finding','foothold','credential','fact','hypothesis')
  AND d.state NOT IN ('dismissed','deleted')
ORDER BY CASE d.kind WHEN 'finding' THEN 1 WHEN 'foothold' THEN 2 WHEN 'credential' THEN 3 WHEN 'fact' THEN 4 ELSE 5 END, d.id DESC
LIMIT 8`, view.expID, intentID)
		if qerr == nil {
			defer rows.Close()
			for rows.Next() {
				var y IntentCallbackYield
				var raw []byte
				if rows.Scan(&y.ID, &y.Kind, &y.State, &raw) != nil {
					continue
				}
				var yp map[string]any
				if json.Unmarshal(raw, &yp) == nil && yp != nil {
					y.Summary, _ = yp["summary"].(string)
					y.Summary = clipRunesCallback(strings.TrimSpace(y.Summary), 200)
					switch y.Kind {
					case KindFinding:
						sev, _ := yp["severity"].(string)
						vc, _ := yp["vulnclass"].(string)
						if sev != "" || vc != "" {
							y.Detail = strings.TrimSpace(sev + " " + vc)
						}
					case KindCredential:
						// Strictly allowlist identity fields — never expose secret/password/token.
						user, _ := yp["username"].(string)
						ck, _ := yp["kind"].(string)
						if user != "" || ck != "" {
							y.Detail = strings.TrimSpace(ck + " " + user)
						}
					case KindFoothold:
						acc, _ := yp["access"].(string)
						priv, _ := yp["privilege"].(string)
						if acc != "" || priv != "" {
							y.Detail = strings.TrimSpace(acc + " " + priv)
						}
					}
				}
				if y.Summary != "" {
					out.Yields = append(out.Yields, y)
				}
			}
		}

		// Latest worker result activity summary/detail (clipped).
		var actSummary, actDetail string
		if err := view.db.QueryRowContext(ctx, `
SELECT COALESCE(summary,''), COALESCE(detail,'')
FROM activity
WHERE exploration_id = $1 AND node_id = $2 AND kind = 'result'
ORDER BY id DESC LIMIT 1`, view.expID, intentID).Scan(&actSummary, &actDetail); err == nil {
			txt := strings.TrimSpace(actDetail)
			if txt == "" {
				txt = strings.TrimSpace(actSummary)
			}
			out.FinalWorkerText = clipRunesCallback(txt, 600)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func clipRunesCallback(s string, maxRunes int) string {
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes]) + "…"
}
