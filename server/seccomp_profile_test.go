package server

import (
	"encoding/json"
	"os"
	"testing"
)

func TestBladeSeccompProfileBlocksDangerousSyscalls(t *testing.T) {
	raw, err := os.ReadFile("../deploy/seccomp-blade.json")
	if err != nil {
		t.Fatal(err)
	}
	var p struct {
		DefaultAction string `json:"defaultAction"`
		Syscalls      []struct {
			Names  []string `json:"names"`
			Action string   `json:"action"`
		} `json:"syscalls"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatalf("invalid seccomp profile JSON: %v", err)
	}
	if p.DefaultAction != "SCMP_ACT_ALLOW" {
		t.Fatalf("defaultAction=%q want SCMP_ACT_ALLOW", p.DefaultAction)
	}
	blocked := map[string]bool{}
	for _, s := range p.Syscalls {
		if s.Action != "SCMP_ACT_ERRNO" {
			t.Fatalf("syscall group action=%q", s.Action)
		}
		for _, n := range s.Names {
			blocked[n] = true
		}
	}
	for _, want := range []string{"ptrace", "mount", "bpf", "unshare", "keyctl", "io_uring_setup", "userfaultfd"} {
		if !blocked[want] {
			t.Errorf("seccomp profile should block %s", want)
		}
	}
}
