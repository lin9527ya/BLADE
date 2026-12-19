package agent

import (
	"os"
	"strconv"
	"strings"
)

// DefaultMaxToolOutputChars bounds a single tool result returned to the model.
// Oversized output still spills to cmd-output with a readable path, so large
// nmap/httpx/fuzzer results remain inspectable while the uncached per-turn tail
// and compaction pressure stay small. Override with BLADE_TOOL_OUTPUT_MAX_CHARS.
const DefaultMaxToolOutputChars = 12000

const toolOutputMaxCharsEnv = "BLADE_TOOL_OUTPUT_MAX_CHARS"

func maxToolOutputChars() int {
	raw := strings.TrimSpace(os.Getenv(toolOutputMaxCharsEnv))
	if raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 2000 && n <= 200000 {
			return n
		}
	}
	return DefaultMaxToolOutputChars
}
