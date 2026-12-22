package agent

import (
	"os"
	"strconv"
	"strings"
)

// DefaultMaxToolOutputChars bounds a single tool result returned to the model.
// Oversized output still spills to cmd-output / CAS content_artifacts with a
// readable path/sha256, and inline clipping keeps both head (60%) and tail (35%)
// after lossless noise cleanup so large nmap/httpx/fuzzer results remain crisp.
// Override with BLADE_TOOL_OUTPUT_MAX_CHARS.
const DefaultMaxToolOutputChars = 10000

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
