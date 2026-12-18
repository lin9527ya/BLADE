//go:build linux

package server

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// TestPrepareTaskIdentityHomeRoot 在容器内以 root 运行时验证真实 chown/权限/子进程写入。
// 普通用户（CI）跳过；容器验证用编译出的 server.test 以 root 执行。
func TestPrepareTaskIdentityHomeRoot(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires root to chown per-task home")
	}
	dataDir, err := os.MkdirTemp("", "blade-home-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dataDir) })
	if err := os.Chmod(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	const taskID int64 = 1234
	uid := uint32(200000 + taskID)
	gid := uid
	prepareTaskIdentityOnce(taskID, dataDir, uid, gid)

	taskDir := filepath.Join(dataDir, "tasks", strconv.FormatInt(taskID, 10))
	home := taskHomeDir(dataDir, taskID)
	for _, dir := range []string{
		home,
		filepath.Join(home, ".cache"),
		filepath.Join(home, ".config"),
		filepath.Join(taskDir, "tmp"),
	} {
		fi, err := os.Stat(dir)
		if err != nil {
			t.Fatalf("stat %s: %v", dir, err)
		}
		if !fi.IsDir() {
			t.Fatalf("%s is not a directory", dir)
		}
		if fi.Mode().Perm() != 0o700 {
			t.Fatalf("%s perm=%o, want 700", dir, fi.Mode().Perm())
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok || st.Uid != uid || st.Gid != gid {
			t.Fatalf("%s owner=%v, want %d:%d", dir, fi.Sys(), uid, gid)
		}
	}
	fi, err := os.Stat(taskDir)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode()&os.ModeSetgid == 0 || fi.Mode()&os.ModeSticky == 0 {
		t.Fatalf("taskDir mode=%v, want setgid+sticky", fi.Mode())
	}
	if _, err := os.Stat("/opt/nuclei-templates"); err == nil {
		link := filepath.Join(home, "nuclei-templates")
		target, err := os.Readlink(link)
		if err != nil || target != "/opt/nuclei-templates" {
			t.Fatalf("nuclei-templates link=%q err=%v", target, err)
		}
	}

	// 以任务 UID 子进程验证 HOME/.cache/.config/TMPDIR 实际可写。
	cmd := exec.Command("/bin/sh", "-c", `set -eu; printf ok > "$HOME/.cache/probe"; printf ok > "$TMPDIR/probe"; printf ok > "$XDG_CONFIG_HOME/probe"`)
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uid, Gid: gid, Groups: []uint32{gid}}}
	cmd.Env = []string{
		"PATH=/usr/bin:/bin",
		"HOME=" + home,
		"TMPDIR=" + filepath.Join(taskDir, "tmp"),
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("task uid write failed: %v: %s", err, out)
	}
	for _, p := range []string{
		filepath.Join(home, ".cache", "probe"),
		filepath.Join(home, ".config", "probe"),
		filepath.Join(taskDir, "tmp", "probe"),
	} {
		st, err := os.Stat(p)
		if err != nil {
			t.Fatalf("probe %s: %v", p, err)
		}
		sys := st.Sys().(*syscall.Stat_t)
		if sys.Uid != uid || sys.Gid != gid {
			t.Fatalf("probe %s owner=%d:%d, want %d:%d", p, sys.Uid, sys.Gid, uid, gid)
		}
	}

	// hardenAgentCmd 应把 HOME/XDG/TMPDIR 指向任务目录且保留浏览器共享路径。
	snapshotIso(t)
	agentIso = agentIsoState{
		enabled: true, dataDir: dataDir, perTaskUID: true,
		uid: 999, gid: 999, uidBase: 200000,
		home: "/var/lib/blade-worker", user: "blade-worker",
	}
	c := exec.Command("true")
	c.Dir = taskDir
	c.Env = []string{"PATH=/usr/bin:/bin", "HOME=/root", "PLAYWRIGHT_BROWSERS_PATH=/ms-playwright"}
	hardenAgentCmd(c)
	env := strings.Join(c.Env, "\n")
	for _, want := range []string{
		"HOME=" + home,
		"XDG_CACHE_HOME=" + filepath.Join(home, ".cache"),
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
		"TMPDIR=" + filepath.Join(taskDir, "tmp"),
		"PLAYWRIGHT_BROWSERS_PATH=/ms-playwright",
	} {
		if !strings.Contains(env, want) {
			t.Fatalf("hardenAgentCmd env missing %q:\n%s", want, env)
		}
	}
	if c.SysProcAttr == nil || c.SysProcAttr.Credential == nil ||
		c.SysProcAttr.Credential.Uid != uid || c.SysProcAttr.Credential.Gid != gid {
		t.Fatalf("hardenAgentCmd credential=%+v, want %d:%d", c.SysProcAttr, uid, gid)
	}
}
