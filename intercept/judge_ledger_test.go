package intercept

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestReviewInputIncludesPlatformLedger(t *testing.T) {
	ctx := WithReviewLedger(context.Background(), &ReviewLedger{
		Complete:    true,
		Invocations: []ReviewLedgerInvocation{{CallID: 7, ToolUseID: "tu_1", Tool: "Bash", Status: "succeeded", ArgsDigest: "abc"}},
		Artifacts:   []ReviewLedgerArtifact{{ArtifactID: "execution:3", ExecutionID: 3, Tool: "run_execution", Status: "completed", OutputSHA256: strings.Repeat("a", 64)}},
	})
	in, err := BuildReviewInput(ctx, "Bash", json.RawMessage(`{"command":"id"}`))
	if err != nil {
		t.Fatal(err)
	}
	if in.Ledger == nil || !in.Ledger.Complete || len(in.Ledger.Invocations) != 1 || len(in.Ledger.Artifacts) != 1 {
		t.Fatalf("ledger not attached: %+v", in.Ledger)
	}
	if in.Ledger.Invocations[0].CallID != 7 || in.Ledger.Artifacts[0].ArtifactID != "execution:3" {
		t.Fatalf("ledger refs mismatch: %+v", in.Ledger)
	}
	if !strings.Contains(JudgeContextBoundary, "platform_ledger") {
		t.Fatal("judge boundary must document platform_ledger")
	}
}
