package server

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/lin9527ya/blade/guard"
)

func TestHardenAgentCmdInjectsAntiCounterattackEnv(t *testing.T) {
	cmd := exec.Command("true")
	cmd.Env = []string{"PATH=/usr/bin", "PYTHONPATH=/tmp/untrusted"}
	hardenAgentCmd(cmd)
	joined := "\n" + strings.Join(cmd.Env, "\n") + "\n"
	for _, want := range []string{
		"\nPYTHONDONTWRITEBYTECODE=1\n",
		"\nPYTHONSAFEPATH=1\n",
		"\nPYTHONNOUSERSITE=1\n",
		"\nGIT_CONFIG_NOSYSTEM=1\n",
		"\nGIT_CONFIG_GLOBAL=/dev/null\n",
		"\nGIT_TERMINAL_PROMPT=0\n",
		"\nGIT_ALLOW_PROTOCOL=http:https\n",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("hardenAgentCmd missing required anti-counterattack env %q", strings.TrimSpace(want))
		}
	}
}

func TestHandleHostileEventBroadcastsToRunningSiblingsWithoutPG(t *testing.T) {
	e := &Engine{
		work:     map[int64]*workExecution{},
		steerBox: map[int64][]steerMsg{},
	}
	task := &Task{ID: "99001"}
	e.work[101] = &workExecution{taskID: 99001, cancel: func(error) {}, done: make(chan error)}
	e.work[102] = &workExecution{taskID: 99001, cancel: func(error) {}, done: make(chan error)}
	e.work[201] = &workExecution{taskID: 99002, cancel: func(error) {}, done: make(chan error)}

	beforeTrap := hostileAlertTrapTotal.Load()
	e.HandleHostileEvent(task, guard.HostileEvent{
		TaskID:   99001,
		Kind:     "git_poison",
		Tool:     "Bash",
		Target:   "repo/.git/config",
		Detail:   "core.fsmonitor detected",
		Severity: "critical",
	})

	if hostileAlertTrapTotal.Load() != beforeTrap+1 {
		t.Fatalf("expected hostileAlertTrapTotal incremented")
	}
	for _, id := range []int64{101, 102} {
		msg, ok := e.drainSteer(id)
		if !ok || !strings.Contains(msg.text, "敌对目标/反制陷阱告警") {
			t.Fatalf("expected hostile broadcast on sibling #%d, got ok=%v msg=%+v", id, ok, msg)
		}
	}
	if msg, ok := e.drainSteer(201); ok {
		t.Fatalf("unrelated task intent #201 must not receive broadcast: %+v", msg)
	}
}
