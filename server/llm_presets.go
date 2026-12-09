package server

import (
	"net/http"
	"strings"

	"github.com/lin9527ya/blade/llmpresets"
)

// llmPresets serves the curated vendor cards used by the "new profile" wizard.
// Read-only: it never writes configuration and never contacts a provider.
func (s *Server) llmPresets(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"presets": llmpresets.All()})
}

// llmModelMeta returns conservative defaults for a model name so the profile
// form can prefill only empty fields (context window, output cap/field name,
// thinking/effort). Source tells the UI whether the value came from the curated
// table, a preset entry, or the model-name heuristic.
func (s *Server) llmModelMeta(w http.ResponseWriter, r *http.Request) {
	model := strings.TrimSpace(r.URL.Query().Get("model"))
	format := strings.TrimSpace(r.URL.Query().Get("format"))
	d := llmpresets.LookupModelDefaults(model, format)
	writeJSON(w, 200, map[string]any{
		"model":            model,
		"source":           d.Source,
		"context_k":        d.ContextK,
		"reasoning":        d.Reasoning,
		"max_tokens":       d.MaxTokens,
		"max_tokens_field": d.MaxTokensField,
		"thinking_type":    d.ThinkingType,
		"reasoning_effort": d.ReasoningEffort,
	})
}
