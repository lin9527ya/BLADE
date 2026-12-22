package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lin9527ya/blade/db"
)

func TestToExecStatusDeduplicatesHeadAndTail(t *testing.T) {
	dir := t.TempDir()

	// Case 1: total output <= execTailBytes -> Tail keeps full output, Head must be omitted.
	smallPath := filepath.Join(dir, "small.log")
	smallBody := "line1\r\nprogress 10%\rprogress 100%\r\nline2\n"
	if err := os.WriteFile(smallPath, []byte(smallBody), 0o600); err != nil {
		t.Fatal(err)
	}
	st := toExecStatus(&db.ToolExecution{
		ID: 1, Status: "completed", OutputPath: smallPath,
		OutputBytes: int64(len(smallBody)), PartialTail: smallBody,
	}, nil)
	if st.Head != "" {
		t.Fatalf("expected empty Head when Tail covers full output, got %q", st.Head)
	}
	if strings.Contains(st.Tail, "progress 10%") || !strings.Contains(st.Tail, "progress 100%") {
		t.Fatalf("expected CR progress frames resolved in Tail, got %q", st.Tail)
	}

	// Case 2: overlapping output (execTailBytes < total < execHeadBytes + execTailBytes)
	overlapPath := filepath.Join(dir, "overlap.log")
	overlapBody := strings.Repeat("H", 1024) + strings.Repeat("T", execTailBytes)
	if err := os.WriteFile(overlapPath, []byte(overlapBody), 0o600); err != nil {
		t.Fatal(err)
	}
	st2 := toExecStatus(&db.ToolExecution{
		ID: 2, Status: "completed", OutputPath: overlapPath,
		OutputBytes: int64(len(overlapBody)),
		PartialTail: overlapBody[len(overlapBody)-execTailBytes:],
	}, nil)
	if len(st2.Head) != 1024 || st2.Head != strings.Repeat("H", 1024) {
		t.Fatalf("expected non-overlapping head of 1024 'H's, got len=%d", len(st2.Head))
	}
	if len(st2.Tail) != execTailBytes {
		t.Fatalf("tail len=%d want %d", len(st2.Tail), execTailBytes)
	}

	// Case 3: large output (> execHeadBytes + execTailBytes) keeps both head and tail intact.
	largePath := filepath.Join(dir, "large.log")
	largeBody := strings.Repeat("A", execHeadBytes) + strings.Repeat("M", 4096) + strings.Repeat("Z", execTailBytes)
	if err := os.WriteFile(largePath, []byte(largeBody), 0o600); err != nil {
		t.Fatal(err)
	}
	st3 := toExecStatus(&db.ToolExecution{
		ID: 3, Status: "completed", OutputPath: largePath,
		OutputBytes: int64(len(largeBody)),
		PartialTail: largeBody[len(largeBody)-execTailBytes:],
	}, nil)
	if len(st3.Head) != execHeadBytes || len(st3.Tail) != execTailBytes {
		t.Fatalf("large output truncated wrongly: head=%d tail=%d", len(st3.Head), len(st3.Tail))
	}
}
