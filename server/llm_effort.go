package server

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/lin9527ya/blade/agent"
	"github.com/lin9527ya/blade/db"
)

// Per-(agent, LLM profile) reasoning-effort overrides. Effort remains a property
// of the LLM profile; this layer only changes the request parameter for one
// agent on a profile. Precedence is fixed: override → profile → unset. Model
// choice, failover order and quotas are untouched; a failover to another profile
// re-resolves that target profile's override (never carries the source value).

type effortSource string

const (
	effortSourceOverride effortSource = "override"
	effortSourceProfile  effortSource = "profile"
	effortSourceUnset    effortSource = "unset"
)

type agentEffortOverrideDTO struct {
	ProfileID       int64  `json:"profile_id"`
	ReasoningEffort string `json:"reasoning_effort"`
	UpdatedAt       string `json:"updated_at,omitempty"`
}

type agentEffortProfileDTO struct {
	ProfileID     int64  `json:"profile_id"`
	Name          string `json:"name"`
	Format        string `json:"format"`
	Model         string `json:"model"`
	IsDefault     bool   `json:"is_default"`
	HasKey        bool   `json:"has_key"`
	ProfileEffort string `json:"profile_effort"`
	Effort        string `json:"effort"`
	Source        string `json:"source"`
	UpdatedAt     string `json:"updated_at,omitempty"`
}

type agentEffortOverridesDTO struct {
	AgentKey  string                   `json:"agent_key"`
	Overrides []agentEffortOverrideDTO `json:"overrides"`
	Profiles  []agentEffortProfileDTO  `json:"profiles"`
}

// ResolveEffort is the single effort rule shared by runtime provider
// construction and the UI projection. An empty agent key (pin/env paths)
// ignores overrides. A stored value outside the accepted enum is treated as
// absent and never sent.
func ResolveEffort(agentKey string, p *db.LLMProfile, overrides map[int64]string) (string, effortSource) {
	if p == nil {
		return "", effortSourceUnset
	}
	if agentKey != "" {
		if v, ok := overrides[p.ID]; ok && db.ValidReasoningEffort(v) {
			return v, effortSourceOverride
		}
	}
	if validProfileEffort(p.ReasoningEffort) {
		return p.ReasoningEffort, effortSourceProfile
	}
	return "", effortSourceUnset
}

// validProfileEffort accepts every level the profile form supports. Overrides
// deliberately use the narrower db.ValidReasoningEffort set.
func validProfileEffort(v string) bool {
	switch strings.TrimSpace(v) {
	case "none", "minimal", "low", "medium", "high", "xhigh", "max":
		return true
	}
	return false
}

func (s *Server) resolveEffort(agentKey string, p *db.LLMProfile) (string, effortSource) {
	if p == nil {
		return "", effortSourceUnset
	}
	overrides := map[int64]string{}
	if agentKey != "" && s != nil && s.m != nil && s.m.pg != nil {
		if ov, ok, err := s.m.pg.EffortOverride(agentKey, p.ID); err == nil && ok {
			overrides[p.ID] = ov.ReasoningEffort
		}
	}
	return ResolveEffort(agentKey, p, overrides)
}

func applyEffortToConfig(cfg agent.Config, effort string) agent.Config {
	cfg.ReasoningEffort = effort
	return cfg
}

// pgAgentEffortOverrides returns every profile with this agent's override,
// profile value and effective value.
func (s *Server) pgAgentEffortOverrides(w http.ResponseWriter, r *http.Request) {
	pg, a, ok := s.agentByKey(w, r)
	if !ok {
		return
	}
	rows, err := pg.AgentEffortRows(a.Key)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	overrides, err := pg.EffortOverrides(a.Key)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	out := agentEffortOverridesDTO{AgentKey: a.Key, Overrides: []agentEffortOverrideDTO{}, Profiles: []agentEffortProfileDTO{}}
	for _, ov := range overrides {
		out.Overrides = append(out.Overrides, agentEffortOverrideDTO{
			ProfileID: ov.ProfileID, ReasoningEffort: ov.ReasoningEffort, UpdatedAt: rfc3339(ov.UpdatedAt),
		})
	}
	for _, row := range rows {
		profile := &db.LLMProfile{ID: row.ProfileID, Name: row.Name, Format: row.Format, Model: row.Model, ReasoningEffort: row.ProfileEffort}
		effort, source := ResolveEffort(a.Key, profile, map[int64]string{row.ProfileID: row.OverrideEffort})
		item := agentEffortProfileDTO{
			ProfileID: row.ProfileID, Name: row.Name, Format: row.Format, Model: row.Model,
			IsDefault: row.IsDefault, HasKey: row.HasKey, ProfileEffort: row.ProfileEffort,
			Effort: effort, Source: string(source),
		}
		if row.UpdatedAt != nil {
			item.UpdatedAt = rfc3339(*row.UpdatedAt)
		}
		out.Profiles = append(out.Profiles, item)
	}
	writeJSON(w, 200, out)
}

// pgSaveAgentEffortOverride sets one override at
// PUT /api/agents/{key}/llm-effort-overrides/{profile_id}. An empty effort
// clears it, matching DELETE.
func (s *Server) pgSaveAgentEffortOverride(w http.ResponseWriter, r *http.Request) {
	pg, a, ok := s.agentByKey(w, r)
	if !ok {
		return
	}
	profileID, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("profile_id")), 10, 64)
	if err != nil || profileID <= 0 {
		writeErr(w, 400, "profile_id 必须是有效的 LLM 配置 ID")
		return
	}
	var req struct {
		ReasoningEffort *string `json:"reasoning_effort"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if req.ReasoningEffort == nil {
		writeErr(w, 400, "缺少 reasoning_effort（空字符串表示清除覆盖）")
		return
	}
	effort := strings.TrimSpace(*req.ReasoningEffort)
	if effort == "" {
		if _, err := pg.DeleteEffortOverride(a.Key, profileID); err != nil {
			s.writeEffortErr(w, err)
			return
		}
		s.invalidateProfileAgents()
		writeJSON(w, 200, map[string]any{"ok": true, "cleared": true})
		return
	}
	if !db.ValidReasoningEffort(effort) {
		writeErr(w, 400, "reasoning_effort 只能是 low / medium / high / xhigh / max（空值表示清除覆盖）")
		return
	}
	if _, err := pg.ProfileByID(profileID); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if err := pg.SetEffortOverride(a.Key, profileID, effort); err != nil {
		s.writeEffortErr(w, err)
		return
	}
	s.invalidateProfileAgents()
	writeJSON(w, 200, map[string]any{"ok": true})
}

// pgDeleteAgentEffortOverride removes one override.
func (s *Server) pgDeleteAgentEffortOverride(w http.ResponseWriter, r *http.Request) {
	pg, a, ok := s.agentByKey(w, r)
	if !ok {
		return
	}
	profileID, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("profile_id")), 10, 64)
	if err != nil || profileID <= 0 {
		writeErr(w, 400, "profile_id 必须是有效的 LLM 配置 ID")
		return
	}
	found, err := pg.DeleteEffortOverride(a.Key, profileID)
	if err != nil {
		s.writeEffortErr(w, err)
		return
	}
	s.invalidateProfileAgents()
	writeJSON(w, 200, map[string]any{"ok": true, "deleted": found})
}

func (s *Server) writeEffortErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, db.ErrAgentNotFound):
		writeErr(w, 404, "agent not found")
	case errors.Is(err, db.ErrLLMProfileNotFound):
		writeErr(w, 404, "LLM profile not found")
	default:
		writeErr(w, 500, err.Error())
	}
}
