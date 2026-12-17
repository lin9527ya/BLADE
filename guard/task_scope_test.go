package guard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTaskFileScopeBlocksCrossTaskAccess(t *testing.T) {
	data := t.TempDir()
	ConfigureSelfGuard(SelfGuardConfig{DataDir: data})
	own := filepath.Join(data, "tasks", "1")
	other := filepath.Join(data, "tasks", "2")
	for _, d := range []string{own, other} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(other, "secret.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(own, "mine.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		in   string
		hit  bool
	}{
		{"own abs", `{"file_path":"` + filepath.Join(own, "mine.txt") + `"}`, false},
		{"own rel", `{"file_path":"mine.txt"}`, false},
		{"other abs", `{"file_path":"` + filepath.Join(other, "secret.txt") + `"}`, true},
		{"other rel traversal", `{"file_path":"../2/secret.txt"}`, true},
		{"other ls", `{"path":"` + other + `"}`, true},
		{"skill outside tasks", `{"file_path":"/opt/skills/foo/SKILL.md"}`, false},
	}
	for _, c := range cases {
		reason, hit := selfGuardTaskFileScope(1, "Read", []byte(c.in))
		if hit != c.hit {
			t.Fatalf("%s: hit=%v want %v reason=%s", c.name, hit, c.hit, reason)
		}
		if hit && !strings.Contains(reason, "跨任务") {
			t.Fatalf("%s: unexpected reason %s", c.name, reason)
		}
	}
	// A symlink inside our workspace pointing at another task must be blocked.
	link := filepath.Join(own, "link.txt")
	if err := os.Symlink(filepath.Join(other, "secret.txt"), link); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if _, hit := selfGuardTaskFileScope(1, "Read", []byte(`{"file_path":"`+link+`"}`)); !hit {
		t.Fatal("symlink to another task must be blocked")
	}
}

func TestOutboundDestinationRejectsSelfAndMetadata(t *testing.T) {
	ConfigureSelfGuard(SelfGuardConfig{ListenAddr: "127.0.0.1:9898", ProxyAddr: "127.0.0.1:9899"})
	for _, c := range []struct {
		host, port string
		block      bool
	}{
		{"127.0.0.1", "9898", true},
		{"localhost", "9899", true},
		{"169.254.169.254", "80", true},
		{"metadata.google.internal", "80", true},
		{"postgres", "5432", true},
		{"127.0.0.1", "12345", false},
		{"example.com", "443", false},
	} {
		reason, hit := CheckOutboundDestination(c.host, c.port, nil)
		if hit != c.block {
			t.Fatalf("%s:%s hit=%v want %v (%s)", c.host, c.port, hit, c.block, reason)
		}
	}
}
