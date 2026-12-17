package server

import (
	"path/filepath"
	"testing"
)

func TestPerTaskUIDIdentityDerivation(t *testing.T) {
	old := agentIso
	t.Cleanup(func() { agentIso = old })
	data := t.TempDir()
	agentIso = agentIsoState{
		enabled: true, uid: 1000, gid: 1000, dataDir: data,
		perTaskUID: true, uidBase: 200000,
	}
	dir := filepath.Join(data, "tasks", "7", "i3")
	id, ok := taskIDFromCmdDir(dir)
	if !ok || id != 7 {
		t.Fatalf("taskID = %d ok=%v, want 7", id, ok)
	}
	uid, gid, ok := taskIdentityForID(7)
	if !ok || uid != 200007 || gid != 200007 {
		t.Fatalf("identity = %d:%d ok=%v", uid, gid, ok)
	}
	if _, _, ok := taskIdentityForID(0); ok {
		t.Fatal("task 0 must use base worker identity")
	}
	if id, ok := taskIDFromCmdDir(filepath.Join(data, "sessions", "x")); ok || id != 0 {
		t.Fatalf("non-task dir resolved as task %d", id)
	}
	agentIso.perTaskUID = false
	if _, ok := taskIDFromCmdDir(dir); ok {
		t.Fatal("per-task uid disabled but dir still resolved")
	}
}
