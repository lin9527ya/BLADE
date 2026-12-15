package db

import (
	"encoding/json"
	"testing"
)

func TestNormalizeNodePayloadStampsAndPreserves(t *testing.T) {
	in := map[string]any{"summary": "hash crackable", "enables": []any{"credential"}, "custom": 1}
	out, err := NormalizeNodePayload(KindFact, in)
	if err != nil {
		t.Fatal(err)
	}
	if out["schema_version"] != NodePayloadSchemaVersion {
		t.Fatalf("schema_version=%v", out["schema_version"])
	}
	if _, exists := in["schema_version"]; exists {
		t.Fatal("normalize must not mutate the caller's map")
	}
	if out["custom"] != 1 || out["summary"] != "hash crackable" {
		t.Fatalf("fields lost: %+v", out)
	}
}

func TestNormalizeNodePayloadRejectsBadShapes(t *testing.T) {
	if _, err := NormalizeNodePayload(KindFact, map[string]any{"schema_version": 2}); err == nil {
		t.Fatal("future schema version must be rejected")
	}
	if _, err := NormalizeNodePayload(KindFact, map[string]any{"summary": 42}); err == nil {
		t.Fatal("non-string summary must be rejected")
	}
	if _, err := NormalizeNodePayload(KindFact, map[string]any{"polarity": 3}); err == nil {
		t.Fatal("non-string polarity must be rejected")
	}
}

func TestParseCorePayloadVersion(t *testing.T) {
	raw, _ := json.Marshal(map[string]any{"schema_version": 1, "summary": "ok", "confidence": "observed"})
	p, err := ParseCorePayload(raw)
	if err != nil || p.Summary != "ok" || p.Confidence != "observed" {
		t.Fatalf("parse failed: %+v err=%v", p, err)
	}
	raw, _ = json.Marshal(map[string]any{"schema_version": 9})
	if _, err := ParseCorePayload(raw); err == nil {
		t.Fatal("unknown schema version must fail")
	}
}
