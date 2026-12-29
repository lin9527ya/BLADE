package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/lin9527ya/blade/db"
)

const (
	ksTrafficDiffOrigin = "ks:traffic_diff"
	ksTrafficDiffCap    = 8
)

// trafficDiffKnowledgeSource runs strictly passive, zero-regex HTTP metadata
// comparisons over traffic recorded for this task's scoped hosts. When the exact
// same endpoint exhibits a cross-identity status escalation or JSON top-level
// key parity, it posts lightweight traffic_id pointers for the LLM to inspect
// directly via traffic_get/traffic_blob.
type trafficDiffKnowledgeSource struct{}

func (*trafficDiffKnowledgeSource) Name() string { return "traffic_diff" }

func (*trafficDiffKnowledgeSource) Handles(kind KnowledgeEventKind) bool {
	return kind == KSEventTrafficWindow
}

func (*trafficDiffKnowledgeSource) Cooldown() time.Duration { return 30 * time.Second }

func (*trafficDiffKnowledgeSource) Run(_ context.Context, env KnowledgeSourceEnv) (KnowledgeSourceResult, error) {
	var res KnowledgeSourceResult
	if env.Traffic == nil || env.Assets == nil || env.Store == nil || env.TaskID <= 0 {
		return res, nil
	}
	existingCount, err := env.Store.CountFactsByOrigin(ksTrafficDiffOrigin)
	if err != nil || existingCount >= ksTrafficDiffCap {
		return res, err
	}
	remaining := ksTrafficDiffCap - existingCount

	hosts, hostAssetIDs := collectTaskScopedHosts(env.Assets, env.TaskID)
	if len(hosts) == 0 {
		return res, nil
	}
	leads, err := env.Traffic.CrossIdentityDiffLeads(hosts, remaining)
	if err != nil || len(leads) == 0 {
		return res, err
	}

	var newPointers []string
	var newDedupKeys []string
	var hintAssets []int64
	seenAsset := map[int64]bool{}
	for _, lead := range leads {
		if res.LeadsWritten >= remaining {
			break
		}
		dedupKey := "tdiff:" + lead.DedupKey
		if exists, err := env.Store.HasFactWithPayloadKey("ks_dedup_key", dedupKey); err == nil && exists {
			continue
		}
		var anchors []int64
		if aid := hostAssetIDs[lead.Host]; aid > 0 {
			anchors = []int64{aid}
			if !seenAsset[aid] {
				seenAsset[aid] = true
				hintAssets = append(hintAssets, aid)
			}
		}
		_, err := env.Store.AddFactGraph(map[string]any{
			"summary":          lead.Summary,
			"fact_type":        "traffic_diff_lead",
			"diff_kind":        lead.Kind,
			"confidence":       db.ConfidenceInferred,
			"provenance":       "deterministic_traffic_metadata",
			"host":             lead.Host,
			"method":           lead.Method,
			"endpoint":         lead.Endpoint,
			"ref_traffic_id":   lead.RefExchangeID,
			"alt_traffic_id":   lead.AltExchangeID,
			"ref_status":       lead.RefStatus,
			"alt_status":       lead.AltStatus,
			"shared_json_keys": lead.SharedJSONKeys,
			"ks_dedup_key":     dedupKey,
		}, ksTrafficDiffOrigin, anchors, 0, nil)
		if err != nil {
			log.Printf("[ks:traffic_diff] task %d write lead %s failed: %v", env.TaskID, dedupKey, err)
			continue
		}
		res.LeadsWritten++
		newDedupKeys = append(newDedupKeys, lead.DedupKey)
		newPointers = append(newPointers, fmt.Sprintf("%s %s%s (traffic %s vs %s)",
			lead.Method, lead.Host, lead.Endpoint, lead.RefExchangeID, lead.AltExchangeID))
	}

	if len(newPointers) > 0 && env.Engine != nil {
		sort.Strings(newDedupKeys)
		sum := sha256.Sum256([]byte(strings.Join(newDedupKeys, "|")))
		hintText := fmt.Sprintf("【0-Token 跨身份流量对照指针（仅供参考，不强制派单）】在已录制流量中发现 %d 处跨身份状态/结构一致记录：%s。请调 traffic_get 直读对应原文自行判断是否值得深挖。",
			len(newPointers), strings.Join(newPointers, "；"))
		_, _, _ = env.Engine.EmitSystemHint(env.Task, db.SystemHintSpec{
			Source:   db.HintSourceKnowledge,
			Text:     hintText,
			Priority: 6,
			DedupKey: "ks:tdiff:" + hex.EncodeToString(sum[:8]),
			TTL:      30 * time.Minute,
			AssetIDs: hintAssets,
		}, false)
	}
	return res, nil
}

func collectTaskScopedHosts(as *db.AssetStore, taskID int64) ([]string, map[string]int64) {
	if as == nil || taskID <= 0 {
		return nil, nil
	}
	rawHosts, err := as.HostsByTask(taskID)
	if err != nil || len(rawHosts) == 0 {
		return nil, nil
	}
	seen := map[string]bool{}
	var hosts []string
	for _, h := range rawHosts {
		h = strings.ToLower(strings.TrimSpace(h))
		if h == "" || seen[h] {
			continue
		}
		seen[h] = true
		hosts = append(hosts, h)
	}
	hostAssetIDs, _ := as.IDsByHosts(hosts)
	if hostAssetIDs == nil {
		hostAssetIDs = map[string]int64{}
	}
	return hosts, hostAssetIDs
}
