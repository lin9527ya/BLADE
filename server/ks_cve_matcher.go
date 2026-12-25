package server

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/lin9527ya/blade/db"
)

const (
	ksCVEMatcherOrigin = "ks:cve_match"
	ksCVEMatcherCap    = 5
)

// cveMatcherKnowledgeSource subscribes to asset/fingerprint updates and indexes
// up to 5 highest-scoring local CVE matches as lightweight inferred pointer
// facts. It never auto-creates intents, never consumes Planner/Worker slots,
// and never asserts a match as a confirmed vulnerability.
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
	matches, err := env.Assets.MatchCVEsForTask(env.TaskID, ksCVEMatcherCap)
	if err != nil || len(matches) == 0 {
		return res, err
	}

	var newLines []string
	var hintAssets []int64
	seenAsset := map[int64]bool{}
	for _, m := range matches {
		if res.LeadsWritten >= remaining {
			break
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
		summary := fmt.Sprintf("【CVE 指纹线索（待核实，非已确认漏洞）】%s (%s) 匹配 %s（product=%s, version_match=%s）；可调 lookup_cves(asset_id=%d) 查看详情",
			cveKey, strings.TrimSpace(m.Severity), target, strings.TrimSpace(m.MatchedProduct), m.VersionMatch, m.AssetID)

		var anchors []int64
		if m.AssetID > 0 {
			anchors = []int64{m.AssetID}
			if !seenAsset[m.AssetID] {
				seenAsset[m.AssetID] = true
				hintAssets = append(hintAssets, m.AssetID)
			}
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
			continue
		}
		res.LeadsWritten++
		newLines = append(newLines, fmt.Sprintf("%s@%s", cveKey, target))
	}

	if len(newLines) > 0 && env.Engine != nil {
		hintText := fmt.Sprintf("【0-Token CVE 指纹线索（仅供参考，不强制派单）】本地 CVE 库按已确认指纹命中 %d 条候选：%s。仅作线索不代表漏洞存在，如需验证请调 lookup_cves 核对详情后自行决定是否派单。",
			len(newLines), strings.Join(newLines, "、"))
		_, _, _ = env.Engine.EmitSystemHint(env.Task, db.SystemHintSpec{
			Source:   db.HintSourceKnowledge,
			Text:     hintText,
			Priority: 6,
			DedupKey: "ks:cve:" + strings.Join(newLines, ","),
			TTL:      45 * time.Minute,
			AssetIDs: hintAssets,
		}, false)
	}
	return res, nil
}
