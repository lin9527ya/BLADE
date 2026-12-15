package db

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// validateFactPayloadConfidence is the host-side fact confidence gate. The tool
// layer already pre-checks, but AddFactGraph is the single fact writer for both
// model and system callers, so the invariant lives here.
//
// An observed fact must carry something a reviewer can look at: either the
// one-line evidence text or at least one evidence_meta source_ref (activity /
// execution / finding binding — ownership is validated separately by
// ValidateEvidenceMetadata). Empty confidence stays legal: it marks historical
// unlabeled facts, which are treated as "not observed" by every read-side gate
// but never rejected at write time.
func validateFactPayloadConfidence(payload map[string]any) error {
	raw, _ := payload["confidence"].(string)
	c := strings.ToLower(strings.TrimSpace(raw))
	if !ValidFactConfidence(c) {
		return fmt.Errorf("confidence 只能是 observed（输出里直接看到）或 inferred（据现象推断；收到 %q）", raw)
	}
	if c != ConfidenceObserved {
		payload["anchor_verified"] = false
		return nil
	}
	anchored := factHasStructuredAnchor(payload)
	payload["anchor_verified"] = anchored
	if ev, _ := payload["evidence"].(string); strings.TrimSpace(ev) != "" {
		return nil
	}
	if anchored {
		return nil
	}
	return fmt.Errorf("confidence=observed 必须带 evidence（一行关键证据）或 evidence_meta.source_refs（activity/execution/finding_binding 回执）；只有推断请标 inferred")
}

// factHasStructuredAnchor reports whether the fact is backed by a machine-
// checkable source reference (not just prose written by the model).
func factHasStructuredAnchor(payload map[string]any) bool {
	switch meta := payload["evidence_meta"].(type) {
	case *EvidenceMetadata:
		return meta != nil && len(meta.Sources) > 0
	case EvidenceMetadata:
		return len(meta.Sources) > 0
	case map[string]any:
		if refs, ok := meta["source_refs"].([]any); ok && len(refs) > 0 {
			return true
		}
		if refs, ok := meta["source_refs"].([]EvidenceSource); ok && len(refs) > 0 {
			return true
		}
	}
	return false
}

// AddFactGraph keeps fact, anchors and provenance in one guarded transaction.
// It discards the woken-intent ids; callers that need to queue wake triggers
// (agent/worker write paths) use AddFactGraphWake.
func (s *ExplorationStore) AddFactGraph(payload map[string]any, origin string, anchors []int64, intent int64, relations []IntentEdge) (int64, error) {
	id, _, err := s.AddFactGraphWake(payload, origin, anchors, intent, relations)
	return id, err
}

// AddFactGraphWake is AddFactGraph plus the ids of waiting intents whose
// requirements this fact just satisfied. The UPDATE runs in the same transaction
// as the insert, so a fact can never be visible while its watchers stay asleep.
func (s *ExplorationStore) AddFactGraphWake(payload map[string]any, origin string, anchors []int64, intent int64, relations []IntentEdge) (int64, []int64, error) {
	if err := validateFactPayloadConfidence(payload); err != nil {
		return 0, nil, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, nil, err
	}
	defer tx.Rollback()
	sort.Slice(relations, func(i, j int) bool { return relations[i].To < relations[j].To })
	for _, edge := range relations {
		if edge.Rel != RelContradicts && edge.Rel != RelSupersedes {
			return 0, nil, fmt.Errorf("unsupported fact relation")
		}
		var kind string
		if err := tx.QueryRow(`SELECT kind FROM exploration_nodes WHERE id=$1 AND exploration_id=$2 FOR UPDATE`, edge.To, s.expID).Scan(&kind); err != nil {
			return 0, nil, err
		}
		if kind != KindFact {
			return 0, nil, fmt.Errorf("fact relation requires a fact in this exploration")
		}
	}
	if intent > 0 {
		var kind string
		if err := tx.QueryRow(`SELECT kind FROM exploration_nodes WHERE id=$1 AND exploration_id=$2`, intent, s.expID).Scan(&kind); err != nil {
			return 0, nil, err
		}
		if kind != KindIntent {
			return 0, nil, fmt.Errorf("fact origin must be an intent")
		}
	}
	raw, err := marshalNodePayload(KindFact, payload)
	if err != nil {
		return 0, nil, err
	}
	var id int64
	if err := tx.QueryRow(`INSERT INTO exploration_nodes(exploration_id,kind,payload,priority,state,origin) VALUES($1,'fact',$2,5,'confirmed',$3) RETURNING id`, s.expID, string(raw), origin).Scan(&id); err != nil {
		return 0, nil, err
	}
	for _, asset := range anchors {
		if _, err := tx.Exec(`INSERT INTO exploration_anchors(node_id,asset_id) VALUES($1,$2) ON CONFLICT DO NOTHING`, id, asset); err != nil {
			return 0, nil, err
		}
	}
	if intent > 0 {
		relations = append(relations, IntentEdge{From: intent, Rel: RelYields})
	}
	for _, edge := range relations {
		from, to := edge.From, edge.To
		if from == 0 {
			from = id
		}
		if to == 0 {
			to = id
		}
		if _, err := tx.Exec(`INSERT INTO exploration_edges(exploration_id,src_id,rel,dst_id) VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`, s.expID, from, edge.Rel, to); err != nil {
			return 0, nil, err
		}
	}
	woken, err := s.awakenWaitingTx(tx)
	if err != nil {
		return 0, nil, err
	}
	if err := tx.Commit(); err != nil {
		return 0, nil, err
	}
	return id, woken, nil
}

// AddLinkedNode keeps a knowledge node, its asset anchors and its single lineage
// edge atomic. A best-effort Link after AddNode could leave loot/detection that
// looks unattributed and cannot be traced back to the intent that produced it.
// It discards the woken-intent ids (see AddFactGraphWake); loot writers that need
// to queue wake triggers use AddLinkedNodeWake.
func (s *ExplorationStore) AddLinkedNode(kind string, payload map[string]any, priority int, state, origin string, anchors []int64, from int64, rel string) (int64, error) {
	id, _, err := s.AddLinkedNodeWake(kind, payload, priority, state, origin, anchors, from, rel)
	return id, err
}

// AddLinkedNodeWake is AddLinkedNode plus the ids of waiting intents whose
// requirements this node (credential/foothold/artifact) just satisfied.
func (s *ExplorationStore) AddLinkedNodeWake(kind string, payload map[string]any, priority int, state, origin string, anchors []int64, from int64, rel string) (int64, []int64, error) {
	if from > 0 {
		if rel != RelYields && rel != RelLeaves {
			return 0, nil, fmt.Errorf("unsupported lineage relation")
		}
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return 0, nil, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, nil, err
	}
	defer tx.Rollback()
	if from > 0 {
		var src, dstExp int64
		if err := tx.QueryRow(`SELECT id,exploration_id FROM exploration_nodes WHERE id=$1 AND exploration_id=$2 FOR SHARE`, from, s.expID).Scan(&src, &dstExp); err != nil {
			return 0, nil, err
		}
	}
	var id int64
	if err := tx.QueryRow(`INSERT INTO exploration_nodes(exploration_id,kind,payload,priority,state,origin)VALUES($1,$2,$3,$4,$5,$6)RETURNING id`, s.expID, kind, string(raw), priority, state, origin).Scan(&id); err != nil {
		return 0, nil, err
	}
	for _, asset := range anchors {
		if _, err := tx.Exec(`INSERT INTO exploration_anchors(node_id,asset_id)VALUES($1,$2)ON CONFLICT DO NOTHING`, id, asset); err != nil {
			return 0, nil, err
		}
	}
	if from > 0 {
		if _, err := tx.Exec(`INSERT INTO exploration_edges(exploration_id,src_id,rel,dst_id)VALUES($1,$2,$3,$4)ON CONFLICT DO NOTHING`, s.expID, from, rel, id); err != nil {
			return 0, nil, err
		}
	}
	woken, err := s.awakenWaitingTx(tx)
	if err != nil {
		return 0, nil, err
	}
	if err := tx.Commit(); err != nil {
		return 0, nil, err
	}
	return id, woken, nil
}
