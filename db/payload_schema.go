package db

import (
	"encoding/json"
	"fmt"
)

// Node payload schema contract for the core blackboard kinds. Payloads stay
// JSONB for forward compatibility with older writers, but every row written
// through the store now carries schema_version=1 and shared semantic fields
// are type-checked at the write boundary instead of defensively re-parsed in
// every projection. The SQL trigger in blackboard.sql stamps the version for
// raw/low-level inserts that bypass these helpers.
const NodePayloadSchemaVersion = 1

// CorePayload is the typed view of the semantic fields shared across node
// kinds. Kind-specific data stays in the remaining JSON keys.
type CorePayload struct {
	SchemaVersion int      `json:"schema_version"`
	Summary       string   `json:"summary,omitempty"`
	Detail        string   `json:"detail,omitempty"`
	Hypothesis    string   `json:"hypothesis,omitempty"`
	Confidence    string   `json:"confidence,omitempty"`
	Polarity      string   `json:"polarity,omitempty"`
	Route         string   `json:"route,omitempty"`
	Enables       []string `json:"enables,omitempty"`
	AssetIDs      []int64  `json:"asset_ids,omitempty"`
}

// ParseCorePayload decodes and validates a stored payload. A missing
// schema_version is treated as the legacy/unversioned form (0), which callers
// must not mutate through this struct.
func ParseCorePayload(raw []byte) (CorePayload, error) {
	var p CorePayload
	if len(raw) == 0 {
		return p, nil
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return p, fmt.Errorf("invalid node payload: %w", err)
	}
	if p.SchemaVersion != 0 && p.SchemaVersion != NodePayloadSchemaVersion {
		return p, fmt.Errorf("unsupported node payload schema_version %d (want %d)", p.SchemaVersion, NodePayloadSchemaVersion)
	}
	return p, nil
}

// NormalizeNodePayload returns a copy of payload with schema_version stamped
// and the shared semantic fields type-checked. It never rejects unknown keys:
// kind-specific extensions are still the caller's contract.
func NormalizeNodePayload(kind string, payload map[string]any) (map[string]any, error) {
	out := make(map[string]any, len(payload)+1)
	for k, v := range payload {
		out[k] = v
	}
	if v, ok := out["schema_version"]; ok && v != nil {
		n, ok := payloadInt(v)
		if !ok || (n != 0 && n != NodePayloadSchemaVersion) {
			return nil, fmt.Errorf("unsupported node payload schema_version %v (want %d)", v, NodePayloadSchemaVersion)
		}
		if n == 0 {
			out["schema_version"] = NodePayloadSchemaVersion
		}
	} else {
		out["schema_version"] = NodePayloadSchemaVersion
	}
	for _, field := range []string{"summary", "detail", "hypothesis", "confidence", "polarity", "route"} {
		if v, ok := out[field]; ok && v != nil {
			if _, isString := v.(string); !isString {
				return nil, fmt.Errorf("node %s payload.%s must be a string", kind, field)
			}
		}
	}
	return out, nil
}

func payloadInt(v any) (int, bool) {
	switch x := v.(type) {
	case int:
		return x, true
	case int64:
		return int(x), true
	case float64:
		if x == float64(int(x)) {
			return int(x), true
		}
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return int(n), true
		}
	}
	return 0, false
}

func marshalNodePayload(kind string, payload map[string]any) ([]byte, error) {
	normalized, err := NormalizeNodePayload(kind, payload)
	if err != nil {
		return nil, err
	}
	return json.Marshal(normalized)
}
