package agent

import "testing"

func TestCompactionWindowModelDefaultsAndExplicit(t *testing.T) {
	cases := []struct {
		name  string
		model string
		k     int
		want  int
	}{
		{"unset unknown", "custom-model", 0, 200_000},
		{"claude", "claude-sonnet-4-5", 0, 200_000},
		{"gpt-4o", "gpt-4o", 0, 128_000},
		{"gpt-4.1", "gpt-4.1", 0, 400_000},
		{"gpt-5", "gpt-5", 0, 400_000},
		{"minimax", "MiniMax-M3.1", 0, 1_000_000},
		{"gemini", "gemini-2.5-pro", 0, 1_000_000},
		{"deepseek v3", "deepseek-chat", 0, 128_000},
		{"deepseek v4", "deepseek-v4.1", 0, 1_000_000},
		{"deepseek v4 flash default", "deepseek-v4.1-flash", 0, 1_000_000},
		{"deepseek v4 flash explicit 800k honored", "deepseek-v4.1-flash", 800, 800_000},
		{"deepseek v4 flash explicit 1m honored", "deepseek-v4.1-flash", 1000, 1_000_000},
		{"deepseek v4 flash explicit 128k", "deepseek-v4.1-flash", 128, 128_000},
		{"explicit wins", "claude-sonnet-4-5", 500, 500_000},
		{"floor", "custom", 5, 32_000},
		{"cap", "custom", 5000, 1_000_000},
	}
	for _, c := range cases {
		if got := (Config{Model: c.model, ContextWindowK: c.k}).CompactionWindow(); got != c.want {
			t.Errorf("%s: CompactionWindow()=%d want %d", c.name, got, c.want)
		}
	}
}
