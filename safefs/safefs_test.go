package safefs

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestSafeFileOpsRejectSymlinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink semantics differ on windows")
	}
	root := t.TempDir()
	prev := DataRoot()
	SetDataRoot(root)
	t.Cleanup(func() { SetDataRoot(prev) })

	if err := MkdirAll(filepath.Join(root, "tasks", "1"), 0o775); err != nil {
		t.Fatal(err)
	}
	// Normal write/read/rename path works.
	p := filepath.Join(root, "tasks", "1", "ok.txt")
	if err := WriteFile(p, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadFile(p); err != nil || string(got) != "hello" {
		t.Fatalf("read back = %q, %v", got, err)
	}
	f, tp, err := CreateTemp(filepath.Join(root, "tasks", "1"), "resp-*.bin")
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := Rename(tp, filepath.Join(root, "tasks", "1", "ok2.txt")); err != nil {
		t.Fatal(err)
	}

	// Final-component symlink: writing must not touch the target.
	victim := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(victim, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "tasks", "1", "log.txt")
	if err := os.Symlink(victim, link); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if err := WriteFile(link, []byte("pwned"), 0o600); err == nil {
		t.Fatal("WriteFile through symlink must fail")
	}
	if got, _ := os.ReadFile(victim); string(got) != "secret" {
		t.Fatalf("victim was modified: %q", got)
	}
	if _, err := OpenFile(link, os.O_RDONLY, 0); err == nil {
		t.Fatal("OpenFile through symlink must fail")
	}

	// Directory component symlink: neither mkdir nor create may follow it.
	realDir := filepath.Join(root, "tasks", "1", "real")
	if err := MkdirAll(realDir, 0o775); err != nil {
		t.Fatal(err)
	}
	dirLink := filepath.Join(root, "tasks", "1", "executions")
	if err := os.Symlink(realDir, dirLink); err != nil {
		t.Fatal(err)
	}
	if err := MkdirAll(filepath.Join(dirLink, "sub"), 0o775); err == nil {
		t.Fatal("MkdirAll through dir symlink must fail")
	}
	if err := WriteFile(filepath.Join(dirLink, "x.log"), []byte("x"), 0o600); err == nil {
		t.Fatal("WriteFile through dir symlink must fail")
	}
	if _, err := os.Stat(filepath.Join(realDir, "x.log")); !os.IsNotExist(err) {
		t.Fatalf("symlink target was written: %v", err)
	}

	// Rename must refuse replacing a symlink.
	dstLink := filepath.Join(root, "tasks", "1", "dst")
	if err := os.Symlink(victim, dstLink); err != nil {
		t.Fatal(err)
	}
	if err := Rename(filepath.Join(root, "tasks", "1", "ok2.txt"), dstLink); err == nil {
		t.Fatal("Rename over symlink must fail")
	}
	// Escapes via an absolute path outside the configured root still reject
	// symlink traversal (the root is not a hard jail for non-symlink paths; callers
	// that take untrusted paths validate them before calling).
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.Symlink(victim, outside); err != nil {
		t.Fatal(err)
	}
	if err := WriteFile(outside, []byte("x"), 0o600); err == nil {
		t.Fatal("WriteFile over outside symlink must fail")
	}

}
