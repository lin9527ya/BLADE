// Package verifier implements Route A's independent 3-stage Verifier:
//   - Anchored strictly to immutable top-level tasks.goal_oracles (immune to
//     Worker oracle hijacking);
//   - Stage 1: Routes non-replayable / one-shot breakthroughs through deterministic
//     CAS artifact SHA-256 + 8788 traffic auditing to needs_human_confirm;
//   - Stage 2: Tier-0 pure Go deterministic HTTP replay of bound 8788 proxy
//     traffic against tasks.goal_oracles (0 LLM tokens);
//   - Stage 3: Tier-1 zero-history blind LLM Verifier requiring fresh
//     post-verification HTTP observation before committing proven.
package verifier

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
)

// GoalOracle is one immutable top-level acceptance criterion stored in tasks.goal_oracles.
type GoalOracle struct {
	GoalID         string            `json:"goal_id"`
	Description    string            `json:"description"`
	StatusCodes    []int             `json:"status_codes,omitempty"`
	ContainsAll    []string          `json:"contains_all,omitempty"`
	ContainsAny    []string          `json:"contains_any,omitempty"`
	Regex          string            `json:"regex,omitempty"`
	Pattern        string            `json:"pattern,omitempty"` // alias for Regex
	HeaderContains map[string]string `json:"header_contains,omitempty"`
	MinBytes       int64             `json:"min_bytes,omitempty"`
}

// EffectiveRegex returns Regex or legacy alias Pattern.
func (o GoalOracle) EffectiveRegex() string {
	if strings.TrimSpace(o.Regex) != "" {
		return o.Regex
	}
	return o.Pattern
}

// HasMachineRules reports whether the oracle defines deterministic machine-checkable criteria.
func (o GoalOracle) HasMachineRules() bool {
	return len(o.StatusCodes) > 0 ||
		len(o.ContainsAll) > 0 ||
		len(o.ContainsAny) > 0 ||
		strings.TrimSpace(o.EffectiveRegex()) != "" ||
		len(o.HeaderContains) > 0 ||
		o.MinBytes > 0
}

// ParseGoalOracles parses tasks.goal_oracles JSON into a map keyed by goal_id.
func ParseGoalOracles(raw json.RawMessage) (map[string]GoalOracle, error) {
	out := map[string]GoalOracle{}
	if len(raw) == 0 || strings.TrimSpace(string(raw)) == "" || strings.TrimSpace(string(raw)) == "null" {
		return out, nil
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("verifier: parse goal_oracles: %w", err)
	}
	for gid, o := range out {
		if o.GoalID == "" {
			o.GoalID = gid
			out[gid] = o
		}
	}
	return out, nil
}

// EvaluateOracle deterministically evaluates raw response bytes (and optional
// HTTP status/headers) strictly against the top-level GoalOracle.
func EvaluateOracle(o GoalOracle, httpStatus int, headers http.Header, body []byte) (bool, string) {
	if !o.HasMachineRules() {
		return false, "goal oracle has no deterministic machine rules"
	}
	if len(o.StatusCodes) > 0 && httpStatus > 0 {
		matched := false
		for _, code := range o.StatusCodes {
			if code == httpStatus {
				matched = true
				break
			}
		}
		if !matched {
			return false, fmt.Sprintf("http_status=%d not in allowed %v", httpStatus, o.StatusCodes)
		}
	}
	if o.MinBytes > 0 && int64(len(body)) < o.MinBytes {
		return false, fmt.Sprintf("body_bytes=%d < min_bytes=%d", len(body), o.MinBytes)
	}
	text := string(body)
	for _, needle := range o.ContainsAll {
		if needle != "" && !strings.Contains(text, needle) {
			return false, fmt.Sprintf("missing required substring %q", needle)
		}
	}
	if len(o.ContainsAny) > 0 {
		found := false
		for _, needle := range o.ContainsAny {
			if needle != "" && strings.Contains(text, needle) {
				found = true
				break
			}
		}
		if !found {
			return false, fmt.Sprintf("none of required substrings %v matched", o.ContainsAny)
		}
	}
	if pat := strings.TrimSpace(o.EffectiveRegex()); pat != "" {
		re, err := regexp.Compile(pat)
		if err != nil {
			return false, fmt.Sprintf("invalid oracle regex %q: %v", pat, err)
		}
		if !re.Match(body) {
			return false, fmt.Sprintf("regex %q did not match response", pat)
		}
	}
	if len(o.HeaderContains) > 0 && headers != nil {
		for hk, hv := range o.HeaderContains {
			got := headers.Get(hk)
			if !strings.Contains(strings.ToLower(got), strings.ToLower(hv)) {
				return false, fmt.Sprintf("header %q=%q missing %q", hk, got, hv)
			}
		}
	}
	return true, "satisfied top-level goal oracle"
}
