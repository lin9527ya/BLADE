package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	actool "github.com/lin9527ya/Norma/tool"
)

func TestDomainToolCoercesNumericStringIDsWithoutChangingSchema(t *testing.T) {
	var gotID int64
	var gotMsg string
	tl := writeTool("steer_work_test", "test", obj(map[string]any{
		"intent_id": idp("意图 id"),
		"message":   str("指令"),
		"step_ids":  map[string]any{"type": "array", "items": map[string]any{"type": "integer"}},
	}, "intent_id", "message"), func(_ context.Context, in json.RawMessage) (actool.Result, error) {
		var a struct {
			IntentID int64   `json:"intent_id"`
			Message  string  `json:"message"`
			StepIDs  []int64 `json:"step_ids"`
		}
		if err := json.Unmarshal(in, &a); err != nil {
			return actool.Errorf(err.Error()), nil
		}
		gotID, gotMsg = a.IntentID, a.Message
		return actool.Text("ok"), nil
	})

	// Schema advertised to LLM must remain unchanged (type: integer) for KV cache stability.
	props := tl.InputSchema()["properties"].(map[string]any)
	if props["intent_id"].(map[string]any)["type"] != "integer" {
		t.Fatalf("schema type changed: %+v", props["intent_id"])
	}

	// Both raw tool and DecorateTool wrapper must expose AcceptsRawInput() == true.
	type rawAcceptor interface{ AcceptsRawInput() bool }
	if r, ok := tl.(rawAcceptor); !ok || !r.AcceptsRawInput() {
		t.Fatalf("writeTool must implement AcceptsRawInput() == true")
	}
	dec := DecorateTool(tl, "custom desc", nil)
	if r, ok := dec.(rawAcceptor); !ok || !r.AcceptsRawInput() {
		t.Fatalf("DecorateTool must forward AcceptsRawInput() == true")
	}

	// Numeric string, #prefixed string, and array of numeric strings all succeed.
	for _, raw := range []string{
		`{"intent_id":"18863","message":"pivot","step_ids":["1","2"]}`,
		`{"intent_id":"#18863","message":"pivot"}`,
		`{"intent_id":18863,"message":"pivot"}`,
	} {
		gotID, gotMsg = 0, ""
		res, err := dec.Call(context.Background(), json.RawMessage(raw), nil)
		if err != nil {
			t.Fatalf("input %s returned err: %v", raw, err)
		}
		if res.IsError || gotID != 18863 || gotMsg != "pivot" {
			t.Fatalf("input %s failed: isErr=%v text=%q gotID=%d gotMsg=%q", raw, res.IsError, res.Flatten(), gotID, gotMsg)
		}
	}

	// Non-numeric strings for integer fields must still be rejected as invalid input.
	// Missing-required handling stays with each tool handler (legacy callers and
	// tool-specific error messages depend on it and are covered elsewhere).
	res, err := dec.Call(context.Background(), json.RawMessage(`{"intent_id":"abc","message":"pivot"}`), nil)
	if err != nil {
		t.Fatalf("unexpected error return: %v", err)
	}
	if !res.IsError || !strings.Contains(res.Flatten(), "invalid tool input") {
		t.Fatalf("expected invalid tool input for non-numeric id, got isErr=%v text=%q", res.IsError, res.Flatten())
	}
}
