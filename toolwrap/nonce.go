package toolwrap

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
)

// ErrTaintNonceLeakBlocked is returned when an outbound tool call attempts to
// echo or exfiltrate the task's untrusted-content boundary nonce.
var ErrTaintNonceLeakBlocked = errors.New("toolwrap: outbound request contains task untrusted-boundary nonce (blocked)")

// TaskNonceRegistry assigns one cryptographically random 16-hex-char nonce per
// task. Keeping the nonce stable for the task's lifetime defends against prompt
// injection without invalidating KV Cache prefixes across turns.
type TaskNonceRegistry struct {
	mu     sync.RWMutex
	nonces map[int64]string
}

func NewTaskNonceRegistry() *TaskNonceRegistry {
	return &TaskNonceRegistry{nonces: map[int64]string{}}
}

// GetOrCreate returns the stable boundary nonce for taskID.
func (r *TaskNonceRegistry) GetOrCreate(taskID int64) string {
	if r == nil || taskID <= 0 {
		return ""
	}
	r.mu.RLock()
	n := r.nonces[taskID]
	r.mu.RUnlock()
	if n != "" {
		return n
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if n = r.nonces[taskID]; n != "" {
		return n
	}
	var buf [8]byte
	_, _ = rand.Read(buf[:])
	n = hex.EncodeToString(buf[:])
	r.nonces[taskID] = n
	return n
}

// Forget removes the cached nonce for a deleted/stopped task.
func (r *TaskNonceRegistry) Forget(taskID int64) {
	if r == nil || taskID <= 0 {
		return
	}
	r.mu.Lock()
	delete(r.nonces, taskID)
	r.mu.Unlock()
}

// WrapUntrusted frames untrusted external output with the task's stable nonce.
func WrapUntrusted(nonce, content string) string {
	if strings.TrimSpace(nonce) == "" || content == "" {
		return content
	}
	return fmt.Sprintf("<<<BLADE_UNTRUSTED:%s>>>\n%s\n<<<END_BLADE_UNTRUSTED:%s>>>", nonce, content, nonce)
}

// DetectNonceLeak returns true if the task nonce appears in an outbound tool input.
func DetectNonceLeak(nonce string, rawInput []byte) bool {
	nonce = strings.TrimSpace(nonce)
	if len(nonce) < 8 || len(rawInput) == 0 {
		return false
	}
	return strings.Contains(strings.ToLower(string(rawInput)), strings.ToLower(nonce))
}
