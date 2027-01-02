package toolwrap

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
)

// FaultClass partitions external execution failures into three isolated domains
// so infrastructure flakiness and target rate limits never pollute exploration_nodes
// as false business refutations.
type FaultClass string

const (
	FaultNone           FaultClass = "NONE"
	FaultInfra          FaultClass = "INFRA_ERROR"
	FaultTargetDegraded FaultClass = "TARGET_DEGRADED"
)

// RetryableFaultError wraps an infra or target-degraded failure so callers know
// to retry or back off rather than recording a business refutation.
type RetryableFaultError struct {
	Class FaultClass
	Cause error
}

func (e *RetryableFaultError) Error() string {
	return fmt.Sprintf("[%s] %v", e.Class, e.Cause)
}

func (e *RetryableFaultError) Unwrap() error { return e.Cause }

// ClassifyFault inspects a tool error and raw output text to detect infrastructure
// faults or target rate-limiting/degradation.
func ClassifyFault(err error, output string) FaultClass {
	if err != nil {
		var rf *RetryableFaultError
		if errors.As(err, &rf) {
			return rf.Class
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return FaultInfra
		}
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() {
			return FaultInfra
		}
		if cls := classifyText(err.Error()); cls != FaultNone {
			return cls
		}
	}
	if output != "" {
		return classifyText(output)
	}
	return FaultNone
}

func classifyText(raw string) FaultClass {
	low := strings.ToLower(raw)
	for _, sig := range []string{
		"proxyconnect", "connection reset by peer", "broken pipe",
		"unexpected eof", "i/o timeout", "tls handshake timeout",
		"sandbox oom", "oom killed", "signal: killed",
		"cannot allocate memory", "dial tcp", "no such host",
	} {
		if strings.Contains(low, sig) {
			return FaultInfra
		}
	}
	for _, sig := range []string{
		"429 too many requests", "http/1.1 429", "http/2 429",
		"503 service unavailable", "http/1.1 503", "http/2 503",
		"rate limit exceeded", "ip has been banned", "temporarily blocked",
		"access rate exceeded",
	} {
		if strings.Contains(low, sig) {
			return FaultTargetDegraded
		}
	}
	return FaultNone
}
