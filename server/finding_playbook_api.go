package server

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/lin9527ya/blade/db"
)

// 发现详情页手工沉淀打法库：
//
//	GET  /api/findings/{id}/playbook-draft   预填草稿（标题/摘要/步骤/证据 + 资产指纹）
//	POST /api/findings/{id}/promote-playbook 写入全局打法库（同指纹+手法更新已有卡）
//
// 与 Agent 的 record_playbook 工具共用同一条 db.AssetStore.UpsertPlaybookWithTerms
// 写入路径和同样的来源脱敏/去重纪律；区别只是由人填内容并触发。

const maxFindingPlaybookBodyBytes = 2 << 20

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

// playbookFingerprintFromAssets 汇总该发现绑定资产的真实指纹，用于草稿预填和
// 用户未填指纹时的回退。表单显式给了指纹时以表单为准，不强行合并资产指纹
// （否则用户删不掉资产上多余的标签，没法把卡片调到可复用的粒度）。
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

func findingPlaybookSteps(f *db.DBFinding) string {
	if f == nil {
		return ""
	}
	if v := strings.TrimSpace(f.Report); v != "" {
		return v
	}
	return strings.TrimSpace(f.Evidence)
}

func (s *Server) findingPlaybookDraft(w http.ResponseWriter, r *http.Request) {
	fid := parseIntDefault(r.PathValue("id"))
	if fid <= 0 {
		writeErr(w, 400, "bad finding id")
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
	fp := playbookFingerprintFromAssets(db.PlaybookFingerprint{}, s.findingPlaybookAssets(f))
	writeJSON(w, 200, map[string]any{
		"title":         findingPlaybookTitle(f),
		"summary":       strings.TrimSpace(f.Summary),
		"steps":         findingPlaybookSteps(f),
		"evidence":      strings.TrimSpace(f.Evidence),
		"confidence":    db.NormalizeConfidence(f.Confidence),
		"card_kind":     db.PlaybookCardExploit,
		"barriers":      []string{},
		"technique_key": "",
		"fingerprint":   fp,
	})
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
	r.Body = http.MaxBytesReader(w, r.Body, maxFindingPlaybookBodyBytes)
	var req struct {
		Title        string                 `json:"title"`
		Summary      string                 `json:"summary"`
		Steps        string                 `json:"steps"`
		Evidence     string                 `json:"evidence"`
		Confidence   string                 `json:"confidence"`
		CardKind     string                 `json:"card_kind"`
		Barriers     []string               `json:"barriers"`
		TechniqueKey string                 `json:"technique_key"`
		Fingerprint  db.PlaybookFingerprint `json:"fingerprint"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "bad json: "+err.Error())
		return
	}
	if strings.TrimSpace(req.Confidence) != "" {
		conf := db.NormalizeConfidence(req.Confidence)
		if conf == "" {
			writeErr(w, 400, "confidence 只能是 high / medium / low")
			return
		}
		req.Confidence = conf
	}
	cardKind, err := db.ParsePlaybookCardKind(req.CardKind)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	barriers := db.NormalizePlaybookBarriers(req.Barriers)
	if cardKind == db.PlaybookCardTechnique && len(barriers) == 0 {
		writeErr(w, 400, "技巧卡至少给一个障碍标签（waf/cdn/captcha/rate_limit/auth/tls/other）")
		return
	}
	if strings.TrimSpace(req.Evidence) == "" {
		writeErr(w, 400, "证据必填：给出证明该漏洞/手法真实可复现的命令、请求与关键回显")
		return
	}
	assets := s.findingPlaybookAssets(f)
	fp := req.Fingerprint.Normalize()
	if !playbookFingerprintHasSignal(fp) {
		// 表单未给有效指纹时回退到绑定资产的真实指纹；表单显式给值时以表单为准。
		fp = playbookFingerprintFromAssets(db.PlaybookFingerprint{}, assets)
	}
	if !playbookFingerprintHasSignal(fp) {
		writeErr(w, 400, "指纹为空：请至少填写技术栈、favicon_mmh3 或服务名（或先给漏洞关联带指纹的资产）")
		return
	}
	taskID := *f.TaskID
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
		TechniqueKey:  req.TechniqueKey,
		Title:         req.Title,
		Summary:       req.Summary,
		Steps:         req.Steps,
		Evidence:      req.Evidence,
		Confidence:    req.Confidence,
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
	})
}
