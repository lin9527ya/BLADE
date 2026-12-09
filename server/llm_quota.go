package server

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/lin9527ya/blade/db"
	"github.com/lin9527ya/blade/llmquota"
)

// Quota cards are display-only. The provider-side balance query never affects
// routing, quotas, or the task chain; failures only update the card text.
type llmQuotaView struct {
	ProfileID     int64           `json:"profile_id"`
	Name          string          `json:"name"`
	Template      string          `json:"template,omitempty"`
	TemplateLabel string          `json:"template_label,omitempty"`
	Supported     bool            `json:"supported"`
	Snapshot      json.RawMessage `json:"snapshot,omitempty"`
	CheckedAt     string          `json:"checked_at,omitempty"`
	LastError     string          `json:"last_error,omitempty"`
	Local5h       int64           `json:"local_5h_tokens"`
	Local7d       int64           `json:"local_7d_tokens"`
}

func quotaTemplateLabel(id string) string {
	for _, m := range llmquota.List() {
		if m.ID == id {
			return m.Label
		}
	}
	return ""
}

func (s *Server) llmQuotaView(p *db.LLMProfile, cached map[int64]db.LLMQuotaSnapshot, local map[string]db.LLMUsageWindowTotals) llmQuotaView {
	tmpl := llmquota.Detect(llmquota.Profile{BaseURL: p.BaseURL, Model: p.Model})
	v := llmQuotaView{
		ProfileID: p.ID, Name: p.Name, Template: tmpl, TemplateLabel: quotaTemplateLabel(tmpl),
		Supported: tmpl != "", Local5h: local[p.Name].Tokens5h, Local7d: local[p.Name].Tokens7d,
	}
	if c, ok := cached[p.ID]; ok {
		if len(c.Snapshot) > 0 {
			v.Snapshot = c.Snapshot
		}
		if c.CheckedAt != nil {
			v.CheckedAt = rfc3339(*c.CheckedAt)
		}
		v.LastError = c.LastError
		if c.Template != "" {
			v.Template = c.Template
			v.TemplateLabel = quotaTemplateLabel(c.Template)
		}
	}
	return v
}

// pgListLLMQuota serves GET /api/llm/quota: cached provider balances + local
// rolling token usage for every profile.
func (s *Server) pgListLLMQuota(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	profiles, err := pg.ListProfiles()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	cached, err := pg.GetLLMQuotaSnapshots()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	local, _ := pg.LLMUsageWindowTotals()
	views := make([]llmQuotaView, 0, len(profiles))
	for _, p := range profiles {
		views = append(views, s.llmQuotaView(p, cached, local))
	}
	writeJSON(w, 200, map[string]any{"quotas": views, "templates": llmquota.List()})
}

// pgRefreshLLMQuota serves POST /api/llm/quota/{id}/refresh. Unsupported
// profiles return 400; supported profiles always return 200 with either a
// snapshot or a sanitized error so the card stays visible.
func (s *Server) pgRefreshLLMQuota(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, 400, "无效的 LLM 配置 ID")
		return
	}
	p, err := pg.ProfileByID(id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if p == nil {
		writeErr(w, 404, "LLM profile not found")
		return
	}
	tmplID := llmquota.Detect(llmquota.Profile{BaseURL: p.BaseURL, Model: p.Model})
	tmpl := llmquota.Find(tmplID)
	if tmpl == nil {
		writeErr(w, 400, "该配置没有内置余额模板；卡片只展示本地 token 用量")
		return
	}
	snap, qerr := tmpl.Query(r.Context(), llmquota.Profile{
		ID: p.ID, Name: p.Name, BaseURL: p.BaseURL, Model: p.Model, Proxy: p.Proxy, APIKey: p.APIKey,
	})
	var raw json.RawMessage
	errText := ""
	if qerr != nil {
		errText = qerr.Error()
		// Never echo an upstream body; llmquota errors only carry a kind/status.
		if len(errText) > 300 {
			errText = errText[:300]
		}
	} else if b, merr := json.Marshal(snap); merr == nil {
		raw = b
	}
	if err := pg.SaveLLMQuotaSnapshot(p.ID, tmplID, raw, errText); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	cached, _ := pg.GetLLMQuotaSnapshots()
	local, _ := pg.LLMUsageWindowTotals()
	writeJSON(w, 200, s.llmQuotaView(p, cached, local))
}
