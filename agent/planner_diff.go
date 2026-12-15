package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
)

// alwaysSentSections carry cursor/revision or global counts: even when their
// content happens to be byte-identical they are cheap and needed to interpret
// the rest of the round.
var alwaysSentSections = map[string]bool{
	"revision": true, "change_cursor": true, "changes": true, "changes_status": true,
	"resync_required": true, "blackboard": true, "totals": true, "read_status": true,
}

// diffFullReconcileView prunes sections that are byte-identical to the previous
// full snapshot already present in the hot session prefix. It only returns a
// pruned copy (the cached/projection map is not mutated) and records the new
// hashes for the next reconcile round.
func (p *Planner) diffFullReconcileView(bb map[string]any) (map[string]any, []string) {
	if bb == nil {
		return bb, nil
	}
	hashes := make(map[string]string, len(bb))
	for k, v := range bb {
		if alwaysSentSections[k] {
			continue
		}
		b, err := json.Marshal(v)
		if err != nil {
			continue
		}
		sum := sha256.Sum256(b)
		hashes[k] = hex.EncodeToString(sum[:8])
	}
	p.hotMu.Lock()
	prev := p.hotSectionHashes
	first := len(prev) == 0
	p.hotSectionHashes = hashes
	p.hotMu.Unlock()
	if first || len(prev) == 0 {
		return bb, nil
	}
	out := cloneTopMap(bb)
	var unchanged []string
	for k, h := range hashes {
		if old, ok := prev[k]; ok && old == h {
			delete(out, k)
			unchanged = append(unchanged, k)
		}
	}
	if len(unchanged) == 0 {
		return bb, nil
	}
	sort.Strings(unchanged)
	out["unchanged_sections"] = unchanged
	return out, unchanged
}

// resetSectionHashes forgets the previous full snapshot (hot session reset).
func (p *Planner) resetSectionHashes() {
	if p == nil {
		return
	}
	p.hotMu.Lock()
	p.hotSectionHashes = nil
	p.hotMu.Unlock()
}

func cloneTopMap(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
