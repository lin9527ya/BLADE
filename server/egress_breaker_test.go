package server

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lin9527ya/blade/db"
)

type breakerFeed struct {
	t   *testing.T
	b   *egressBreaker
	id  string
	now *time.Time
}

func (f *breakerFeed) call(tool, input, detail string, isError bool) (warn *db.Activity, pause bool) {
	f.t.Helper()
	tuid := "tu-" + strconv.FormatInt(f.now.UnixNano(), 10)
	w1, p1 := f.b.observe(f.id, db.Activity{Kind: "tool_use", Tool: tool, ToolUseID: tuid, Detail: input})
	if w1 != nil || p1 {
		f.t.Fatalf("tool_use should not trigger warn/pause: %v %v", w1, p1)
	}
	return f.b.observe(f.id, db.Activity{Kind: "tool_result", Tool: tool, ToolUseID: tuid, Detail: detail, IsError: isError})
}

func TestEgressBreakerThresholds(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	b := newEgressBreaker()
	b.now = func() time.Time { return now }
	f := &breakerFeed{t: t, b: b, id: "task-1", now: &now}
	timeout := "curl: (28) Failed to connect to https://t.example/ port 443 after 21000 ms: Connection timed out"

	// 4 failures: no warn, no pause.
	for i := 0; i < 4; i++ {
		if w, p := f.call("Bash", `{"command":"curl https://t.example/"}`, timeout, true); w != nil || p {
			t.Fatalf("fail #%d should not warn/pause: warn=%v pause=%v", i+1, w, p)
		}
	}
	// 5th warns, does not pause yet.
	w, p := f.call("Bash", `{"command":"curl https://t.example/"}`, timeout, true)
	if w == nil || p {
		t.Fatalf("5th failure: want warn, no pause; got warn=%v pause=%v", w, p)
	}
	if !strings.Contains(w.Summary, "目标连续不可达") || !strings.Contains(w.Summary, "t.example") {
		t.Fatalf("warning summary: %s", w.Summary)
	}
	// Advance past 5 min and add 5 more failures: pause.
	now = now.Add(5 * time.Minute)
	for i := 0; i < 4; i++ {
		if _, p := f.call("Bash", `{"command":"curl https://t.example/"}`, timeout, true); p {
			t.Fatalf("pause too early at +%d", i+6)
		}
	}
	if _, p := f.call("Bash", `{"command":"curl https://t.example/"}`, timeout, true); !p {
		t.Fatal("10th failure with 5m span and no success should pause")
	}
}

func TestEgressBreakerIgnoresResponsesAndRefused(t *testing.T) {
	now := time.Unix(2_000_000, 0)
	b := newEgressBreaker()
	b.now = func() time.Time { return now }
	f := &breakerFeed{t: t, b: b, id: "task-2", now: &now}
	// HTTP 403/500 and connection refused are not connect-stage failures.
	responses := []struct {
		detail string
		isErr  bool
	}{
		{"HTTP 403 https://t.example/ Just a moment... cloudflare", false},
		{"HTTP 500 Internal Server Error", false},
		{"curl: (7) Failed to connect to 10.0.0.5 port 80 after 0 ms: Connection refused", true},
		{"curl: (7) Failed to connect to 127.0.0.1 port 9 after 0 ms: Couldn't connect to server", true},
		{"200 OK\nnormal body", false},
	}
	for i := 0; i < 20; i++ {
		r := responses[i%len(responses)]
		now = now.Add(time.Second)
		if w, p := f.call("Bash", `{"command":"curl https://t.example/"}`, r.detail, r.isErr); w != nil || p {
			t.Fatalf("response/refused should not warn/pause (i=%d): warn=%v pause=%v", i, w, p)
		}
	}
	// A success resets accumulated failures.
	timeout := "connect to t.example port 443: connection timed out"
	for i := 0; i < 8; i++ {
		now = now.Add(10 * time.Second)
		f.call("Bash", `{"command":"curl https://t.example/"}`, timeout, true)
	}
	now = now.Add(10 * time.Second)
	f.call("Bash", `{"command":"curl https://t.example/"}`, "HTTP/1.1 200 OK", false)
	now = now.Add(5 * time.Minute)
	for i := 0; i < 4; i++ {
		now = now.Add(10 * time.Second)
		if w, p := f.call("Bash", `{"command":"curl https://t.example/"}`, timeout, true); w != nil || p {
			t.Fatalf("post-success failures should restart window: warn=%v pause=%v", w, p)
		}
	}
}

func TestEgressBreakerBulkAndHold(t *testing.T) {
	now := time.Unix(3_000_000, 0)
	b := newEgressBreaker()
	b.now = func() time.Time { return now }
	f := &breakerFeed{t: t, b: b, id: "task-3", now: &now}
	timeout := "curl: (28) Connection timed out"
	// One tool result containing 10 failed lines must NOT pause immediately
	// (single bulk scan of dead targets counts as 1 observation and still requires >=5m span).
	bulk := strings.Repeat(timeout+"\n", 10)
	if _, p := f.call("Bash", `{"command":"for u in ...; do curl $u; done"}`, bulk, true); p {
		t.Fatal("single bulk scan result must not auto-pause task without >=5m span")
	}

	// Hold clears/ignores failures during an exit rotation.
	now = time.Unix(4_000_000, 0)
	f2 := &breakerFeed{t: t, b: b, id: "task-4", now: &now}
	for i := 0; i < 8; i++ {
		now = now.Add(time.Minute)
		f2.call("Bash", `{"command":"curl https://t.example/"}`, timeout, true)
	}
	b.hold("task-4", egressBreakerRotateHold)
	for i := 0; i < 12; i++ {
		now = now.Add(10 * time.Second)
		if _, p := f2.call("Bash", `{"command":"curl https://t.example/"}`, timeout, true); p {
			t.Fatal("hold should suppress pause while exit is rotating")
		}
	}
	now = now.Add(egressBreakerRotateHold + time.Second)
	// After hold expires, accumulate to threshold again (span from new firstFail).
	pausedAfterHold := false
	for i := 0; i < 10; i++ {
		now = now.Add(40 * time.Second)
		if _, p := f2.call("Bash", `{"command":"curl https://t.example/"}`, timeout, true); p {
			pausedAfterHold = true
		}
	}
	if !pausedAfterHold {
		t.Fatal("after hold expires, 10 failures over >=5m should pause")
	}
}

func TestEgressBreakerEngineWiring(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) - skipping", err)
	}
	defer m.Close()
	task, err := m.CreateTask("egress breaker", "x", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	tid, _ := strconv.ParseInt(task.ID, 10, 64)
	defer m.pg.DeleteTask(tid)
	e := NewEngine(m)
	now := time.Unix(5_000_000, 0)
	e.egressBreaker.now = func() time.Time { return now }
	paused := 0
	e.egressPause = func(*Task) error { paused++; return nil }
	timeout := "curl: (28) Failed to connect to https://t.example/ port 443: Connection timed out"
	for i := 0; i < 10; i++ {
		now = now.Add(40 * time.Second)
		tuid := "tu-" + strconv.Itoa(i)
		e.emitActivity(task, db.Activity{Kind: "tool_use", Tool: "Bash", ToolUseID: tuid, Detail: `{"command":"curl https://t.example/"}`})
		e.emitActivity(task, db.Activity{Kind: "tool_result", Tool: "Bash", ToolUseID: tuid, Detail: timeout, IsError: true})
	}
	if paused != 1 {
		t.Fatalf("engine should invoke egress pause handler once, got %d", paused)
	}
	acts, _, err := task.Store.ActivityList(nil, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var warned, pauseNotice bool
	for _, a := range acts {
		if strings.Contains(a.Summary, "目标连续不可达：") {
			warned = true
		}
		if strings.Contains(a.Summary, "目标连续不可达，任务已暂停") {
			pauseNotice = true
		}
	}
	if !warned || !pauseNotice {
		t.Fatalf("missing breaker activities: warned=%v pause=%v acts=%+v", warned, pauseNotice, acts)
	}
}

func TestEgressResumeBackoffAndCancel(t *testing.T) {
	if got := egressResumeDelay(1); got != 5*time.Minute {
		t.Fatalf("level1=%v", got)
	}
	if got := egressResumeDelay(2); got != 15*time.Minute {
		t.Fatalf("level2=%v", got)
	}
	if got := egressResumeDelay(3); got != 30*time.Minute {
		t.Fatalf("level3=%v", got)
	}
	if got := egressResumeDelay(4); got != time.Hour {
		t.Fatalf("level4=%v", got)
	}
	if got := egressResumeDelay(5); got != 2*time.Hour {
		t.Fatalf("level5=%v", got)
	}
	if got := egressResumeDelay(99); got != 2*time.Hour {
		t.Fatalf("level99 should cap at 2h, got %v", got)
	}
	if !pausedByEgress(egressUnreachableReason) {
		t.Fatal("pausedByEgress should recognize stable reason")
	}
	if pausedByEgress("用户手动暂停") || pausedByEgress("") {
		t.Fatal("pausedByEgress must not match manual pauses")
	}

	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) - skipping", err)
	}
	defer m.Close()
	task, err := m.CreateTask("egress resume", "x", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	tid, _ := strconv.ParseInt(task.ID, 10, 64)
	defer m.pg.DeleteTask(tid)
	s := &Server{m: m, engine: NewEngine(m)}
	delay, level := s.scheduleEgressResume(task.ID)
	if delay != 5*time.Minute || level != 1 {
		t.Fatalf("first schedule = %v level %d", delay, level)
	}
	if delay2, level2 := s.scheduleEgressResume(task.ID); delay2 != 15*time.Minute || level2 != 2 {
		t.Fatalf("second schedule = %v level %d", delay2, level2)
	}
	// Fire on a non-paused task: must cancel the pending state rather than resume.
	s.fireEgressResume(task.ID, 2)
	s.egressMu.Lock()
	_, exists := s.egressResume[task.ID]
	s.egressMu.Unlock()
	if exists {
		t.Fatal("fire on non-paused task should cancel egress resume state")
	}
	s.stopAllEgressResumes()
}
