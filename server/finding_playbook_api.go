package server

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/lin9527ya/blade/agent"
	"github.com/lin9527ya/blade/db"
)

// 发现详情页一键沉淀打法库：
//
//	POST /api/findings/{id}/promote-playbook
//
// 前端只做一次确认，由服务端调用当前激活的 LLM 阅读该发现的摘要/报告/证据与
// 关联资产的真实指纹，总结成结构化打法卡后写入全局打法库。与 Agent 的
// record_playbook 共用同一条 db.AssetStore.UpsertPlaybookWithTerms 写入路径和
// 来源脱敏/去重纪律。

// findingPlaybookAssets 取该发现锚定的资产（用真实指纹补齐卡片匹配依据）。
func (s *Server) findingPlaybookAssets(f *db.DBFinding) []*db.Asset {
	if f == nil || len(f.AssetIDs) == 0 || s.m == nil || s.m.Assets() == nil {
		return nil
	}
	assets, err := s.m.Assets().GetByIDs(f.AssetIDs)
	if err != nil {
		return nil
	}
	return assets
}

// playbookFingerprintHasSignal 判断指纹里是否有可用于匹配/去重的真实信号。
// page_title 只是加分弱信号，单独存在不算。
func playbookFingerprintHasSignal(fp db.PlaybookFingerprint) bool {
	fp = fp.Normalize()
	return len(fp.Technologies) > 0 || fp.FaviconMMH3 != "" || fp.ServiceName != ""
}

// playbookFingerprintFromAssets 汇总该发现绑定资产的真实指纹，用于提示词输入与
// 落库指纹。绑定资产真实指纹优先；没有资产信号时才回退模型从漏洞内容里识别出的指纹。
func playbookFingerprintFromAssets(base db.PlaybookFingerprint, assets []*db.Asset) db.PlaybookFingerprint {
	fp := base
	for _, a := range assets {
		if a == nil {
			continue
		}
		fp.Technologies = append(fp.Technologies, a.Technologies...)
		if fp.FaviconMMH3 == "" {
			fp.FaviconMMH3 = a.FaviconMMH3
		}
		if fp.ServiceName == "" {
			fp.ServiceName = a.ServiceName
		}
		if fp.Port == 0 && a.Port != nil {
			fp.Port = *a.Port
		}
		if fp.PageTitle == "" {
			fp.PageTitle = a.PageTitle
		}
	}
	return fp.Normalize()
}

func findingPlaybookTitle(f *db.DBFinding) string {
	if f == nil {
		return ""
	}
	if v := strings.TrimSpace(f.Name); v != "" {
		return v
	}
	return strings.TrimSpace(f.VulnClass)
}

func (s *Server) promoteFindingPlaybook(w http.ResponseWriter, r *http.Request) {
	fid := parseIntDefault(r.PathValue("id"))
	if fid <= 0 {
		writeErr(w, 400, "bad finding id")
		return
	}
	as := s.m.Assets()
	if as == nil {
		writeErr(w, http.StatusServiceUnavailable, "资产库未启用")
		return
	}
	f, err := s.m.pg.GetFinding(fid)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if f == nil {
		writeErr(w, 404, "发现不存在")
		return
	}
	if f.TaskID == nil {
		writeErr(w, 400, "该发现没有归属任务，无法沉淀（打法卡片要求来源可追溯）")
		return
	}
	if err := db.FindingPromotableForPlaybook(f.Status); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if strings.TrimSpace(f.Summary) == "" && strings.TrimSpace(f.Evidence) == "" && strings.TrimSpace(f.Report) == "" {
		writeErr(w, 400, "该漏洞没有摘要、报告或证据，无法由模型总结打法")
		return
	}
	prov, cfg, ok := s.globalLLMConfig()
	if !ok || prov == nil {
		writeErr(w, http.StatusServiceUnavailable, "没有可用的 LLM 配置：请先在「LLM 配置」中激活一个配置，再沉淀打法")
		return
	}

	assets := s.findingPlaybookAssets(f)
	assetFp := playbookFingerprintFromAssets(db.PlaybookFingerprint{}, assets)
	taskID := *f.TaskID
	input := agent.FindingPlaybookInput{
		Title:            findingPlaybookTitle(f),
		VulnClass:        f.VulnClass,
		Severity:         f.Severity,
		Status:           f.Status,
		Confidence:       f.Confidence,
		Summary:          f.Summary,
		Evidence:         f.Evidence,
		Report:           f.Report,
		AssetFingerprint: assetFp,
	}
	if task, err := s.m.pg.GetTask(taskID); err == nil && task != nil {
		input.TaskDescription = task.Description
		input.TaskGoal = task.Goal
	}
	maxTok := 8192
	if cfg.MaxTokens > 0 && cfg.MaxTokens < maxTok {
		maxTok = cfg.MaxTokens
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	draft, warnings, err := agent.SummarizeFindingPlaybook(ctx, prov, input, maxTok)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			writeErr(w, http.StatusGatewayTimeout, "模型总结超时，请稍后重试")
			return
		}
		if errors.Is(err, context.Canceled) {
			writeErr(w, http.StatusRequestTimeout, "请求已取消，未沉淀打法")
			return
		}
		writeErr(w, http.StatusBadGateway, "模型总结失败："+err.Error())
		return
	}
	if draft == nil {
		msg := strings.Join(warnings, "；")
		if msg == "" {
			msg = "模型认为这条漏洞缺少可复用的步骤或实证"
		}
		writeErr(w, http.StatusUnprocessableEntity, "未沉淀："+msg)
		return
	}

	// 指纹以绑定资产的真实记录为准；只有资产没有可用指纹时才回退模型识别结果。
	fp := assetFp
	if !playbookFingerprintHasSignal(fp) {
		fp = draft.Fingerprint.Normalize()
	}
	if !playbookFingerprintHasSignal(fp) {
		writeErr(w, http.StatusUnprocessableEntity, "该漏洞未关联带技术栈/favicon/服务的资产，模型也未能识别可用指纹，无法生成可按指纹匹配的打法卡")
		return
	}
	cardKind, err := db.ParsePlaybookCardKind(draft.CardKind)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "模型返回的卡片类型无法识别："+err.Error())
		return
	}
	barriers := db.NormalizePlaybookBarriers(draft.Barriers)
	if cardKind == db.PlaybookCardTechnique && len(barriers) == 0 {
		barriers = []string{"other"}
	}
	confidence := db.NormalizeConfidence(f.Confidence)
	if confidence == "" {
		confidence = db.ConfidenceMedium
	}

	terms := as.SensitiveTermsForTask(taskID)
	for _, a := range assets {
		if a == nil {
			continue
		}
		terms = append(terms, a.Domain, a.RootDomain, a.IP)
		if a.URL != "" {
			if u, err := url.Parse(a.URL); err == nil {
				terms = append(terms, u.Hostname())
			}
		}
	}
	var nodeID int64
	if f.NodeID != nil {
		nodeID = *f.NodeID
	}
	card := db.Playbook{
		Fingerprint:   fp,
		TechniqueKey:  draft.TechniqueKey,
		Title:         draft.Title,
		Summary:       draft.Summary,
		Steps:         draft.Steps,
		Evidence:      draft.Evidence,
		Confidence:    confidence,
		CardKind:      cardKind,
		Barriers:      barriers,
		SourceTaskID:  strconv.FormatInt(taskID, 10),
		SourceNodeID:  nodeID,
		SourceCompany: as.TaskCompanyName(taskID),
	}
	redacted := db.SanitizePlaybookFields(&card, terms)
	saved, inserted, err := as.UpsertPlaybookWithTerms(card, terms)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{
		"playbook": saved,
		"inserted": inserted,
		"redacted": redacted,
		"warnings": warnings,
	})
}
