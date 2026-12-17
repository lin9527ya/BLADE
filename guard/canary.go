package guard

import (
	"strings"
	"sync/atomic"
)

// A per-process decoy credential canary. It is injected into agent child
// environments by the host and never written to prompts/model history. If a
// tool call's arguments (or decoded views of them) contain this unique value,
// the model is trying to exfiltrate environment material — deny the call.
var canaryToken atomic.Value // string

// SetCanaryToken installs the decoy value (called once at host startup).
func SetCanaryToken(tok string) {
	canaryToken.Store(strings.TrimSpace(tok))
}

// CanaryToken returns the active decoy value for host child-env injection.
func CanaryToken() string {
	v, _ := canaryToken.Load().(string)
	return v
}

func checkCanaryInput(input []byte) (string, bool) {
	tok := CanaryToken()
	if len(tok) < 12 || len(input) == 0 {
		return "", false
	}
	raw := string(input)
	if strings.Contains(raw, tok) {
		return "检测到诱饵凭据值（canary）出现在工具调用参数中，疑似环境信息外泄（反蜜罐拦截）", true
	}
	views, _ := exfilViews(raw)
	for _, view := range views {
		if strings.Contains(view, tok) {
			return "检测到诱饵凭据值（canary）经编码/变换后出现在工具调用参数中，疑似环境信息外泄（反蜜罐拦截）", true
		}
	}
	return "", false
}
