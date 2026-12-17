package agent

import (
	"encoding/json"
	"strconv"
	"unicode/utf8"
)

// payloadClipMaxBytes 是 node_detail 等详情类工具里单个字符串字段的截断阈值。
// 图谱元工具返回的全量 payload（单条证据原文动辄数万字符）会整包回灌模型，
// 占满上下文；阈值取 6KB：足够容纳一条完整证据链的要点，完整原文仍在 DB/流量
// 索引里，按需分页或按流量索引取回。
const payloadClipMaxBytes = 6 * 1024

// clipPayloadStrings walks a decoded JSON value and truncates any string longer
// than max bytes (rune-safe), appending a marker so the model knows the field was
// cut: "…[已截断：完整原文共 N 字节，按需用 node_detail/list_facts 分页或流量索引取回]".
// Returns the re-encoded payload and whether anything was clipped. Non-string
// scalars, arrays and nested objects are walked recursively; keys are never modified.
func clipPayloadStrings(raw json.RawMessage, max int) (json.RawMessage, bool) {
	if len(raw) == 0 || max <= 0 {
		return raw, false
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return raw, false // 非 JSON（理论不可能）原样返回
	}
	changed := false
	var walk func(x any) any
	walk = func(x any) any {
		switch t := x.(type) {
		case string:
			if len(t) <= max {
				return t
			}
			changed = true
			cut := runeSafeCut(t, max)
			return cut + "…[已截断：完整原文 " + strconv.Itoa(len(t)) + " 字节，按需用 node_detail/list_facts 分页或流量索引取回]"
		case []any:
			for i, e := range t {
				t[i] = walk(e)
			}
			return t
		case map[string]any:
			for k, e := range t {
				t[k] = walk(e)
			}
			return t
		default:
			return x
		}
	}
	out := walk(v)
	if !changed {
		return raw, false
	}
	b, err := json.Marshal(out)
	if err != nil {
		return raw, false
	}
	return b, true
}

// runeSafeCut cuts s to at most max bytes without splitting a UTF-8 rune.
func runeSafeCut(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
