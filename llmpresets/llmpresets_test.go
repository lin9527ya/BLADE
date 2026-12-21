package llmpresets

import (
	"net/url"
	"strings"
	"testing"
)

func TestPresetsAreUniqueAndWellFormed(t *testing.T) {
	all := All()
	if len(all) < 8 {
		t.Fatalf("only %d presets", len(all))
	}
	seen := map[string]bool{}
	for _, p := range all {
		if p.ID == "" || p.Name == "" {
			t.Fatalf("preset missing id/name: %+v", p)
		}
		if seen[p.ID] {
			t.Fatalf("duplicate preset id %q", p.ID)
		}
		seen[p.ID] = true
		switch p.Format {
		case "anthropic", "openai", "openai-responses":
		default:
			t.Fatalf("preset %s has invalid format %q", p.ID, p.Format)
		}
		if p.BaseURL != "" {
			u, err := url.Parse(p.BaseURL)
			if err != nil || u.Host == "" {
				t.Fatalf("preset %s base_url %q invalid", p.ID, p.BaseURL)
			}
		}
	}
}

func TestLookupModelDefaultsPrecedence(t *testing.T) {
	if d := LookupModelDefaults("gpt-5.2", "openai"); d.Source != "meta" || d.ContextK != 400 || d.MaxTokensField != "max_completion_tokens" {
		t.Fatalf("meta lookup=%+v", d)
	}
	if d := LookupModelDefaults("anthropic/claude-sonnet-4.5", "openai"); d.Source != "preset" || d.ContextK != 200 {
		t.Fatalf("preset lookup=%+v", d)
	}
	if d := LookupModelDefaults("deepseek-v4.1-flash", ""); d.ContextK != 1000 || d.Source != "meta" {
		t.Fatalf("flash lookup=%+v", d)
	}
	if d := LookupModelDefaults("claude-sonnet-4-x", ""); d.ContextK != 200 || d.Source != "name" {
		t.Fatalf("name lookup=%+v", d)
	}
	if d := LookupModelDefaults("totally-unknown", ""); d.Source != "none" || d.ContextK != 0 {
		t.Fatalf("unknown lookup=%+v", d)
	}
}

func TestPresetModelEntriesCarryDefaults(t *testing.T) {
	for _, p := range All() {
		if p.ID == "custom" {
			continue
		}
		for _, m := range p.Models {
			if m.ID == "" || m.ContextK <= 0 {
				t.Fatalf("preset %s model %+v missing id/context", p.ID, m)
			}
			if strings.Contains(m.ID, " ") {
				t.Fatalf("preset %s model id contains space: %q", p.ID, m.ID)
			}
		}
	}
}
