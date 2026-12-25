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

// FactWriteCascade captures the full TMS side effects of inserting a fact or
// linking an evidence invalidation edge (supersedes/contradicts) in one transaction.
type FactWriteCascade struct {
	FactID          int64
	WokenIntents    []int64
	ParkedIntents   []int64
	ReopenedGoals   []int64
	ImpactedRunning []int64
}

// AddFactGraph keeps fact, anchors and provenance in one guarded transaction.
// It discards the woken-intent ids; callers that need to queue wake triggers
// (agent/worker write paths) use AddFactGraphWake or AddFactGraphCascade.
func (s *ExplorationStore) AddFactGraph(payload map[string]any, origin string, anchors []int64, intent int64, relations []IntentEdge) (int64, error) {
	res, err := s.AddFactGraphCascade(payload, origin, anchors, intent, relations)
	return res.FactID, err
}

// AddFactGraphWake is AddFactGraph plus the ids of waiting intents whose
// requirements this fact just satisfied. The UPDATE runs in the same transaction
// as the insert, so a fact can never be visible while its watchers stay asleep.
func (s *ExplorationStore) AddFactGraphWake(payload map[string]any, origin string, anchors []int64, intent int64, relations []IntentEdge) (int64, []int64, error) {
	res, err := s.AddFactGraphCascade(payload, origin, anchors, intent, relations)
	return res.FactID, res.WokenIntents, err
}

// AddFactGraphCascade writes the fact, anchors, and relations, then runs the
// complete TMS cascade in the same transaction:
//  1. RecomputeGoalProofTx on superseded facts (reopens goals whose sole proof was superseded).
//  2. awakenWaitingTx for waiting intents newly satisfied by this fact.
//  3. cascadeInvalidatedIntentsTx to park open intents and surface impacted running intents.
func (s *ExplorationStore) AddFactGraphCascade(payload map[string]any, origin string, anchors []int64, intent int64, relations []IntentEdge) (FactWriteCascade, error) {
	var out FactWriteCascade
	if err := validateFactPayloadConfidence(payload); err != nil {
		return out, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	rels := append([]IntentEdge(nil), relations...)
	sort.Slice(rels, func(i, j int) bool { return rels[i].To < rels[j].To })
	var supersededIDs, invalidatedIDs []int64
	seenSup, seenInv := map[int64]bool{}, map[int64]bool{}
	for _, edge := range rels {
		if edge.Rel != RelContradicts && edge.Rel != RelSupersedes {
			return out, fmt.Errorf("unsupported fact relation")
		}
		var kind string
		if err := tx.QueryRow(`SELECT kind FROM exploration_nodes WHERE id=$1 AND exploration_id=$2 FOR UPDATE`, edge.To, s.expID).Scan(&kind); err != nil {
			return out, err
		}
		if kind != KindFact {
			return out, fmt.Errorf("fact relation requires a fact in this exploration")
		}
		if edge.Rel == RelSupersedes && !seenSup[edge.To] {
			seenSup[edge.To] = true
			supersededIDs = append(supersededIDs, edge.To)
		}
		if !seenInv[edge.To] {
			seenInv[edge.To] = true
			invalidatedIDs = append(invalidatedIDs, edge.To)
		}
	}
	if intent > 0 {
		var kind string
		if err := tx.QueryRow(`SELECT kind FROM exploration_nodes WHERE id=$1 AND exploration_id=$2`, intent, s.expID).Scan(&kind); err != nil {
			return out, err
		}
		if kind != KindIntent {
			return out, fmt.Errorf("fact origin must be an intent")
		}
	}
	raw, err := marshalNodePayload(KindFact, payload)
	if err != nil {
		return out, err
	}
	var id int64
	if err := tx.QueryRow(`INSERT INTO exploration_nodes(exploration_id,kind,payload,priority,state,origin) VALUES($1,'fact',$2,5,'confirmed',$3) RETURNING id`, s.expID, string(raw), origin).Scan(&id); err != nil {
		return out, err
	}
	out.FactID = id
	for _, asset := range anchors {
		if _, err := tx.Exec(`INSERT INTO exploration_anchors(node_id,asset_id) VALUES($1,$2) ON CONFLICT DO NOTHING`, id, asset); err != nil {
			return out, err
		}
	}
	if intent > 0 {
		rels = append(rels, IntentEdge{From: intent, Rel: RelYields})
	}
	for _, edge := range rels {
		from, to := edge.From, edge.To
		if from == 0 {
			from = id
		}
		if to == 0 {
			to = id
		}
		if _, err := tx.Exec(`INSERT INTO exploration_edges(exploration_id,src_id,rel,dst_id) VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`, s.expID, from, edge.Rel, to); err != nil {
			return out, err
		}
	}
	if len(supersededIDs) > 0 {
		reopened, err := RecomputeGoalProofTx(tx, s.expID, supersededIDs, "evidence_superseded")
		if err != nil {
			return out, err
		}
		out.ReopenedGoals = reopened
	}
	woken, err := s.awakenWaitingTx(tx)
	if err != nil {
		return out, err
	}
	if len(invalidatedIDs) > 0 {
		reason := "premise_contested"
		if len(supersededIDs) > 0 {
			reason = "premise_superseded"
		}
		parked, impacted, err := s.cascadeInvalidatedIntentsTx(tx, invalidatedIDs, reason)
		if err != nil {
			return out, err
		}
		out.ParkedIntents = parked
		out.ImpactedRunning = impacted
		if len(parked) > 0 && len(woken) > 0 {
			parkedSet := make(map[int64]bool, len(parked))
			for _, pid := range parked {
				parkedSet[pid] = true
			}
			filtered := woken[:0]
			for _, wid := range woken {
				if !parkedSet[wid] {
					filtered = append(filtered, wid)
				}
			}
			woken = filtered
		}
	}
	out.WokenIntents = woken
	if err := commitBlackboardTx(tx, "fact_graph_cascade"); err != nil {
		return out, err
	}
	return out, nil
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
	if err := commitBlackboardTx(tx, "linked_node_wake"); err != nil {
		return 0, nil, err
	}
	return id, woken, nil
}
