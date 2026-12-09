// Package llmpresets is BLADE's vendor knowledge layer for LLM profile setup:
// curated provider cards (protocol/base URL/session header/thinking defaults)
// plus a small model metadata table used to prefill empty fields. It never
// writes configuration and never contacts a provider; callers may override
// every prefilled value.
package llmpresets

import (
	_ "embed"
	"encoding/json"
	"strings"
	"sync"
)

//go:embed presets.json
var presetsJSON []byte

//go:embed meta.json
var metaJSON []byte

type ModelEntry struct {
	ID              string `json:"id"`
	ContextK        int    `json:"context_k,omitempty"`
	Reasoning       bool   `json:"reasoning,omitempty"`
	MaxTokens       int    `json:"max_tokens,omitempty"`
	MaxTokensField  string `json:"max_tokens_field,omitempty"`
	ThinkingType    string `json:"thinking_type,omitempty"`
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
}

type Preset struct {
	ID               string       `json:"id"`
	Name             string       `json:"name"`
	Category         string       `json:"category"` // official | aggregate | local | custom
	Format           string       `json:"format"`   // anthropic | openai | openai-responses
	BaseURL          string       `json:"base_url"`
	AuthNote         string       `json:"auth_note,omitempty"`
	Note             string       `json:"note,omitempty"`
	Models           []ModelEntry `json:"models,omitempty"`
	SessionHeaderKey string       `json:"session_header_key,omitempty"`
	UserAgent        string       `json:"user_agent,omitempty"`
	MaxTokensField   string       `json:"max_tokens_field,omitempty"`
	MaxTokens        int          `json:"max_tokens,omitempty"`
	ThinkingType     string       `json:"thinking_type,omitempty"`
	ReasoningEffort  string       `json:"reasoning_effort,omitempty"`
}

// ModelDefaults is the conservative metadata used to prefill empty profile
// fields. Source says where it came from so the UI can explain itself.
type ModelDefaults struct {
	ContextK        int    `json:"context_k,omitempty"`
	Reasoning       bool   `json:"reasoning,omitempty"`
	MaxTokens       int    `json:"max_tokens,omitempty"`
	MaxTokensField  string `json:"max_tokens_field,omitempty"`
	ThinkingType    string `json:"thinking_type,omitempty"`
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
	Source          string `json:"source"` // meta | preset | name | none
}

var (
	once     sync.Once
	presets  []Preset
	metaByID map[string]ModelDefaults
)

func load() {
	once.Do(func() {
		_ = json.Unmarshal(presetsJSON, &presets)
		var meta struct {
			Models map[string]ModelDefaults `json:"models"`
		}
		_ = json.Unmarshal(metaJSON, &meta)
		metaByID = make(map[string]ModelDefaults, len(meta.Models))
		for id, d := range meta.Models {
			metaByID[strings.ToLower(strings.TrimSpace(id))] = d
		}
	})
}

// All returns the curated provider cards in file order.
func All() []Preset {
	load()
	out := make([]Preset, len(presets))
	copy(out, presets)
	return out
}

// LookupModelDefaults resolves model metadata in this order: curated meta table,
// a preset model entry with the same id, then a conservative model-name heuristic.
// Unknown models return Source "none" and no values, so the UI leaves user input
// untouched.
func LookupModelDefaults(model, format string) ModelDefaults {
	load()
	key := strings.ToLower(strings.TrimSpace(model))
	if key == "" {
		return ModelDefaults{Source: "none"}
	}
	if d, ok := metaByID[key]; ok && d.ContextK > 0 {
		d.Source = "meta"
		return d
	}
	for _, p := range presets {
		if format != "" && !strings.EqualFold(p.Format, format) {
			continue
		}
		for _, m := range p.Models {
			if strings.EqualFold(m.ID, key) {
				d := ModelDefaults{
					ContextK: m.ContextK, Reasoning: m.Reasoning, MaxTokens: m.MaxTokens,
					MaxTokensField: m.MaxTokensField, ThinkingType: m.ThinkingType,
					ReasoningEffort: m.ReasoningEffort, Source: "preset",
				}
				if d.MaxTokens == 0 {
					d.MaxTokens = p.MaxTokens
				}
				if d.MaxTokensField == "" {
					d.MaxTokensField = p.MaxTokensField
				}
				if d.ThinkingType == "" {
					d.ThinkingType = p.ThinkingType
				}
				if d.ReasoningEffort == "" {
					d.ReasoningEffort = p.ReasoningEffort
				}
				return d
			}
		}
	}
	if k := nameContextK(key); k > 0 {
		return ModelDefaults{ContextK: k, Source: "name"}
	}
	return ModelDefaults{Source: "none"}
}

// nameContextK mirrors agent.Config.CompactionWindow's conservative defaults so
// the profile form and the compaction runtime agree on well-known families.
func nameContextK(model string) int {
	switch {
	case strings.Contains(model, "minimax"):
		return 1024
	case strings.Contains(model, "deepseek"):
		if strings.Contains(model, "v4") {
			if strings.Contains(model, "flash") {
				return 256
			}
			return 1024
		}
		return 128
	case strings.Contains(model, "claude"):
		return 200
	case strings.Contains(model, "gemini"):
		return 1024
	case strings.Contains(model, "gpt-4o"), strings.Contains(model, "gpt-4-turbo"):
		return 128
	case strings.Contains(model, "gpt-4.1"), strings.Contains(model, "gpt-5"):
		return 400
	case strings.Contains(model, "gpt"), strings.Contains(model, "o1"), strings.Contains(model, "o3"):
		return 200
	}
	return 0
}
