package server

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/lin9527ya/blade/db"
)

const (
	ksCVEMatcherOrigin = "ks:cve_match"
	ksCVEMatcherCap    = 3
)

// isHighConfidenceCVEMatch gates automatic 0-Token CVE indexing to concrete,
// high-precision signals (exact version-range compatibility or a unique strong
// fingerprint such as exact favicon_mmh3 scoring >= 100 without version conflict).
// Generic or version_unknown guesses must not flood the blackboard.
func isHighConfidenceCVEMatch(m db.CVEMatch) bool {
	if m.VersionMatch == "compatible" {
		return true
	}
	return m.VersionMatch != "mismatch" && m.Score >= 100
}

// cveMatcherKnowledgeSource subscribes to asset/fingerprint updates and indexes
// up to 3 high-confidence local CVE matches as lightweight inferred side-lane
// pointer facts. It never emits high-priority SystemHints, never auto-creates
// intents, never consumes Planner/Worker slots, and never asserts a match as a
// confirmed vulnerability.
type cveMatcherKnowledgeSource struct{}

func (*cveMatcherKnowledgeSource) Name() string { return "cve_match" }

func (*cveMatcherKnowledgeSource) Handles(kind KnowledgeEventKind) bool {
	return kind == KSEventAssetsChanged
}

func (*cveMatcherKnowledgeSource) Cooldown() time.Duration { return 30 * time.Second }

func (*cveMatcherKnowledgeSource) Run(_ context.Context, env KnowledgeSourceEnv) (KnowledgeSourceResult, error) {
	var res KnowledgeSourceResult
	if env.Assets == nil || env.Store == nil || env.TaskID <= 0 {
		return res, nil
	}
	existingCount, err := env.Store.CountFactsByOrigin(ksCVEMatcherOrigin)
	if err != nil || existingCount >= ksCVEMatcherCap {
		return res, err
	}
	remaining := ksCVEMatcherCap - existingCount
	matches, err := env.Assets.MatchCVEsForTask(env.TaskID, ksCVEMatcherCap*3)
	if err != nil || len(matches) == 0 {
		return res, err
	}

	for _, m := range matches {
		if res.LeadsWritten >= remaining {
			break
		}
		if !isHighConfidenceCVEMatch(m) {
			continue
		}
		cveKey := strings.TrimSpace(m.CVEID)
		if cveKey == "" {
			cveKey = fmt.Sprintf("id:%d", m.ID)
		}
		dedupKey := fmt.Sprintf("cve:%s:%d", cveKey, m.AssetID)
		if exists, err := env.Store.HasFactWithPayloadKey("ks_dedup_key", dedupKey); err == nil && exists {
			continue
		}
		target := strings.TrimSpace(m.AssetLabel)
		if target == "" && m.AssetID > 0 {
			target = fmt.Sprintf("资产#%d", m.AssetID)
		}
		summary := fmt.Sprintf("【CVE 精确版本旁路线索（待核实，仅作旁路参考，勿替代目标功能实测）】%s (%s) 匹配 %s（product=%s, version_match=%s）；可按需调 lookup_cves(asset_id=%d) 查看详情",
			cveKey, strings.TrimSpace(m.Severity), target, strings.TrimSpace(m.MatchedProduct), m.VersionMatch, m.AssetID)

		var anchors []int64
		if m.AssetID > 0 {
			anchors = []int64{m.AssetID}
		}
		_, err := env.Store.AddFactGraph(map[string]any{
			"summary":         summary,
			"fact_type":       "cve_lead",
			"confidence":      db.ConfidenceInferred,
			"provenance":      "deterministic_cve_index",
			"cve_id":          cveKey,
			"cve_record_id":   m.ID,
			"severity":        m.Severity,
			"matched_product": m.MatchedProduct,
			"version_match":   m.VersionMatch,
			"asset_id":        m.AssetID,
			"ks_dedup_key":    dedupKey,
		}, ksCVEMatcherOrigin, anchors, 0, nil)
		if err != nil {
			log.Printf("[ks:cve_match] task %d write lead %s failed: %v", env.TaskID, dedupKey, err)
			continue
		}
		res.LeadsWritten++
	}
	return res, nil
}
