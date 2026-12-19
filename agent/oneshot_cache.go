package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// OneShotPromptCacheKey returns a stable prompt-cache routing key for a
// one-shot (tool-less, non-session) completion based on its system prompt, so
// repeated calls to the same static prompt share provider prefix cache instead
// of each becoming a cold request.
func OneShotPromptCacheKey(system string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(system)))
	return "oneshot-" + hex.EncodeToString(sum[:8])
}
