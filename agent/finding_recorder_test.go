package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/lin9527ya/blade/db"
	"github.com/lin9527ya/blade/evidence"
)

type failingFindingRecorder struct{}

func (failingFindingRecorder) Record(context.Context, db.RecordFindingInput, []db.TrafficRef) (*db.RecordedFinding, error) {
	return nil, errors.New("fixture persistence failed")
}

func TestReportFindingOptionalTrafficWithoutCapture(t *testing.T) {
	d := testDB(t)
	t.Cleanup(func() { d.Close() })
	task, err := d.CreateTask("TCP evidence", "fixture", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)
	ts := NewToolSet(nil, "")
	ts.ts, ts.taskID = d.Exploration(task.ExplorationID), task.ID
	ts.SetFindingRecorder(evidence.New(d, nil, t.TempDir()))
	notices := 0
	ts.notifyFinding = func(int64, string) { notices++ }
	for i, refs := range []string{"", `,"traffic_refs":[]`, `,"traffic_refs":null`} {
		// 每次用不同摘要：本用例验证的是 traffic_refs 的三种写法，不是重复登记语义。
		res, err := ts.addFinding().Call(t.Context(), json.RawMessage(fmt.Sprintf(`{"vulnclass":"TCP","severity":"low","confidence":"high","summary":"verified TCP fixture %d","evidence":"command output proves the finding"%s}`, i, refs)), nil)
		if err != nil || !strings.HasPrefix(res.Flatten(), "finding recorded: ") {
			t.Fatalf("optional traffic rejected: %v %s", err, res.Flatten())
		}
		var out db.RecordedFinding
		if err := json.NewDecoder(strings.NewReader(strings.SplitN(res.Flatten(), "\n", 2)[1])).Decode(&out); err != nil {
			t.Fatal(err)
		}
		f, err := d.GetFinding(out.FindingID)
		if err != nil || f == nil || len(out.Traffic.Bindings) != 0 || f.Evidence != "command output proves the finding" {
			t.Fatalf("lost non-HTTP evidence: %+v %v", f, err)
		}
	}
	if notices != 3 {
		t.Fatalf("successful reports notified %d times", notices)
	}
}

func TestReportFindingAtomicContract(t *testing.T) {
	old := FindingTrafficBindingEnabled
	FindingTrafficBindingEnabled = func() bool { return true }
	t.Cleanup(func() { FindingTrafficBindingEnabled = old })
	d := testDB(t)
	t.Cleanup(func() { d.Close() })
	task, err := d.CreateTask("report contract", "fixture", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)
	ts := NewToolSet(nil, "")
	ts.ts = d.Exploration(task.ExplorationID)
	ts.taskID = task.ID
	ts.worker = "fixture"
	notices := 0
	ts.notifyFinding = func(int64, string) { notices++ }
	call := func(body string) string {
		t.Helper()
		res, err := ts.addFinding().Call(t.Context(), json.RawMessage(body), nil)
		if err != nil {
			t.Fatal(err)
		}
		return res.Flatten()
	}
	ts.SetFindingRecorder(failingFindingRecorder{})
	if got := call(`{"vulnclass":"TEST","summary":"fail","severity":"low","traffic_refs":[{"traffic_id":"x"}]}`); !strings.Contains(got, "persistence failed") {
		t.Fatal(got)
	}
	if notices != 0 || ts.writes.Findings != 0 {
		t.Fatal("notified before commit")
	}
	ts.SetFindingRecorder(nil)
	got := call(`{"vulnclass":"TEST","summary":"legacy report","severity":"low","confidence":"high"}`)
	lines := strings.SplitN(got, "\n", 2)
	if len(lines) != 2 {
		t.Fatal(got)
	}
	var out db.RecordedFinding
	if err = json.Unmarshal([]byte(lines[1]), &out); err != nil {
		t.Fatal(err)
	}
	if lines[0] != fmt.Sprintf("finding recorded: %d", out.NodeID) || out.FindingID <= 0 || notices != 1 {
		t.Fatal(got)
	}
	f, err := d.GetFinding(out.FindingID)
	if err != nil || f == nil || f.NodeID == nil || *f.NodeID != out.NodeID {
		t.Fatalf("wrong finding/node mapping: %+v %v", f, err)
	}
	if got = call(`{"vulnclass":"TEST","summary":"no storage","severity":"low","traffic_refs":[{"traffic_id":"x"}]}`); !strings.Contains(got, "未登记") {
		t.Fatal(got)
	}
	if notices != 1 {
		t.Fatal("failed tool triggered reporter")
	}
}

// report_finding must not promote every newly recorded row to an immediate
// planner wake: pending low/medium candidates join the candidate stream; only
// confirmed-display status or high confidence takes the immediate finding path.
func TestReportFindingRoutesCandidateToLowPriorityStream(t *testing.T) {
	tools, _, intent := newToolWorker(t)
	var findingCalls, candidateCalls int
	tools.SetNotifyFinding(func(int64, string) { findingCalls++ })
	tools.SetNotifyFact(func(kind string, _, _ int64, _ string, _ []int64) {
		if kind == "candidate_finding" {
			candidateCalls++
		}
	})
	report := tools.addFinding()
	call := func(body string) string {
		t.Helper()
		res, err := report.Call(context.Background(), json.RawMessage(body), nil)
		if err != nil || !strings.HasPrefix(res.Flatten(), "finding recorded: ") {
			t.Fatalf("report rejected: %v %s", err, res.Flatten())
		}
		return res.Flatten()
	}
	call(fmt.Sprintf(`{"vulnclass":"xss","severity":"low","confidence":"low","summary":"候选 XSS 待复现","intent_id":%d}`, intent))
	if findingCalls != 0 || candidateCalls != 1 {
		t.Fatalf("candidate routing: finding=%d candidate=%d", findingCalls, candidateCalls)
	}
	call(fmt.Sprintf(`{"vulnclass":"sqli","severity":"low","confidence":"high","summary":"已复现 SQLi","intent_id":%d}`, intent))
	if findingCalls != 1 || candidateCalls != 1 {
		t.Fatalf("confirmed/high routing: finding=%d candidate=%d", findingCalls, candidateCalls)
	}
}
