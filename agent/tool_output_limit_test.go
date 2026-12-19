package agent

import "testing"

func TestMaxToolOutputCharsDefaultAndOverride(t *testing.T) {
	t.Setenv(toolOutputMaxCharsEnv, "")
	if got := maxToolOutputChars(); got != DefaultMaxToolOutputChars {
		t.Fatalf("default = %d, want %d", got, DefaultMaxToolOutputChars)
	}
	t.Setenv(toolOutputMaxCharsEnv, "16000")
	if got := maxToolOutputChars(); got != 16000 {
		t.Fatalf("override = %d, want 16000", got)
	}
	t.Setenv(toolOutputMaxCharsEnv, "10")
	if got := maxToolOutputChars(); got != DefaultMaxToolOutputChars {
		t.Fatalf("too small override should fall back, got %d", got)
	}
}

func TestOneShotPromptCacheKeyStableAndScoped(t *testing.T) {
	a := OneShotPromptCacheKey("system A")
	b := OneShotPromptCacheKey("  system A  ")
	c := OneShotPromptCacheKey("system B")
	if a == "" || a != b || a == c {
		t.Fatalf("keys a=%q b=%q c=%q", a, b, c)
	}
}
