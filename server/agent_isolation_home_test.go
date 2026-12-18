package server

import (
	"path/filepath"
	"testing"
)

func TestSetEnvOverridesReplacesHome(t *testing.T) {
	env := []string{"PATH=/usr/bin", "HOME=/var/lib/blade-worker", "HOME=/old", "LANG=C"}
	out := setEnvOverrides(env, [][2]string{{"HOME", "/data/tasks/7/home"}, {"TMPDIR", "/data/tasks/7/tmp"}})
	wantHome := "HOME=" + filepath.Join("/data/tasks/7/home")
	homes := 0
	for _, kv := range out {
		if len(kv) >= 5 && kv[:5] == "HOME=" {
			homes++
			if kv != wantHome {
				t.Fatalf("HOME=%q, want %q (all=%v)", kv, wantHome, out)
			}
		}
		if len(kv) >= 7 && kv[:7] == "TMPDIR=" && kv != "TMPDIR=/data/tasks/7/tmp" {
			t.Fatalf("TMPDIR=%q (all=%v)", kv, out)
		}
	}
	if homes != 1 {
		t.Fatalf("want exactly one HOME, got %d: %v", homes, out)
	}
	if out[0] != "PATH=/usr/bin" || out[len(out)-1] != "TMPDIR=/data/tasks/7/tmp" {
		t.Fatalf("unexpected env order/content: %v", out)
	}
	if got := taskHomeDir("/data", 7); got != filepath.Join("/data", "tasks", "7", "home") {
		t.Fatalf("taskHomeDir=%q", got)
	}
	if got := taskHomeDir("", 7); got != "" {
		t.Fatalf("empty dataDir should yield empty home, got %q", got)
	}
}
