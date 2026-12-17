package agent

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestClipPayloadStrings(t *testing.T) {
	// Under the limit: exact bytes preserved, no re-encode.
	small := json.RawMessage(`{"summary":"短文本","n":123,"ok":true}`)
	if got, changed := clipPayloadStrings(small, payloadClipMaxBytes); changed || string(got) != string(small) {
		t.Fatalf("short payload changed: changed=%v got=%s", changed, got)
	}

	// Oversized string is clipped rune-safely with a marker and original byte count.
	long := strings.Repeat("测", 3000) // 9000 bytes
	raw, _ := json.Marshal(map[string]any{
		"summary": "keep",
		"payload": map[string]any{"evidence": long, "count": 7, "ok": true},
	})
	got, changed := clipPayloadStrings(raw, payloadClipMaxBytes)
	if !changed {
		t.Fatal("oversized string should be clipped")
	}
	var out map[string]any
	if err := json.Unmarshal(got, &out); err != nil {
		t.Fatalf("clipped payload invalid JSON: %v", err)
	}
	if out["summary"] != "keep" {
		t.Fatalf("short string changed: %v", out["summary"])
	}
	payload := out["payload"].(map[string]any)
	if payload["count"] != float64(7) || payload["ok"] != true {
		t.Fatalf("non-string scalars changed: %#v", payload)
	}
	ev := payload["evidence"].(string)
	if !strings.Contains(ev, "已截断") || !strings.Contains(ev, "9000 字节") {
		t.Fatalf("marker missing: %s", ev)
	}
	if !strings.HasPrefix(ev, strings.Repeat("测", 2048)) {
		t.Fatalf("rune-safe cut prefix wrong")
	}
	if strings.ContainsRune(ev[len(strings.Repeat("测", 2048)):], '�') {
		t.Fatal("invalid UTF-8 in clipped output")
	}

	// Arrays are walked too.
	raw, _ = json.Marshal(map[string]any{"items": []any{strings.Repeat("a", 7000), "ok"}})
	got, changed = clipPayloadStrings(raw, payloadClipMaxBytes)
	if !changed || !strings.Contains(string(got), "已截断") {
		t.Fatalf("array string not clipped: changed=%v", changed)
	}

	// Non-JSON returns unchanged.
	bad := json.RawMessage(`not-json`)
	if got, changed := clipPayloadStrings(bad, 10); changed || string(got) != string(bad) {
		t.Fatal("non-JSON should be returned unchanged")
	}
}

func TestRuneSafeCutBoundary(t *testing.T) {
	s := "a" + strings.Repeat("中", 10)
	// Cut in the middle of the first multibyte rune after 'a' (max=2).
	got := runeSafeCut(s, 2)
	if got != "a" {
		t.Fatalf("runeSafeCut = %q, want %q", got, "a")
	}
	if got := runeSafeCut("short", 100); got != "short" {
		t.Fatalf("short cut changed: %q", got)
	}
	if got := runeSafeCut("abc", 0); got != "" {
		t.Fatalf("max=0 = %q, want empty", got)
	}
}
