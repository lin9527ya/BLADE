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

// TestPerTaskHomeToolingRoot 以真实 task UID 在容器内验证 npm / pip --user / git / ssh
// 在新任务 HOME 下都能落盘（不依赖网络：pip 安装本地最小包，npm/git/ssh 本地写配置）。
func TestPerTaskHomeToolingRoot(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires root to chown per-task home")
	}
	for _, bin := range []string{"npm", "git", "ssh-keygen", "python3"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("requires %s in PATH", bin)
		}
	}
	dataDir, err := os.MkdirTemp("", "blade-tools-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dataDir) })
	if err := os.Chmod(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	const taskID int64 = 1235
	uid := uint32(200000 + taskID)
	gid := uid
	prepareTaskIdentityOnce(taskID, dataDir, uid, gid)
	home := taskHomeDir(dataDir, taskID)
	taskDir := filepath.Join(dataDir, "tasks", strconv.FormatInt(taskID, 10))

	script := `set -eu
npm config set update-notifier false
test -f "$HOME/.npmrc"
npm cache verify >/dev/null 2>&1 || true

mkdir -p "$HOME/pip-probe/blade_home_probe"
cat > "$HOME/pip-probe/setup.py" <<'PY'
from setuptools import setup
setup(name="blade-home-probe", version="0.0.1", py_modules=["blade_home_probe"])
PY
cat > "$HOME/pip-probe/blade_home_probe.py" <<'PY'
VALUE = "ok"
PY
python3 -m pip install --user --no-build-isolation --no-index --no-deps "$HOME/pip-probe" >/dev/null
python3 -c 'import blade_home_probe; assert blade_home_probe.VALUE == "ok"'
test -d "$HOME/.local"

git config --global user.name "BLADE Task"
git config --global user.email "task@example.invalid"
test -f "$HOME/.gitconfig"
git init -q "$HOME/git-probe"
git -C "$HOME/git-probe" commit -q --allow-empty -m ok

id -un | grep -qx "blade-task-1235"
ssh -V 2>&1 | grep -q OpenSSH
mkdir -p "$HOME/.ssh" && chmod 700 "$HOME/.ssh"
ssh-keygen -q -t ed25519 -N "" -f "$HOME/.ssh/id_ed25519"
test -f "$HOME/.ssh/id_ed25519"
printf '[127.0.0.1]:1 ssh-ed25519 AAAA\n' > "$HOME/.ssh/known_hosts"
test -s "$HOME/.ssh/known_hosts"

if command -v nxc >/dev/null 2>&1; then
  nxc --version >/dev/null 2>&1 || true
  test -d "$HOME/.nxc"
fi
`
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Dir = home
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uid, Gid: gid, Groups: []uint32{gid}}}
	cmd.Env = setEnvOverrides(os.Environ(), [][2]string{
		{"HOME", home},
		{"XDG_CACHE_HOME", filepath.Join(home, ".cache")},
		{"XDG_CONFIG_HOME", filepath.Join(home, ".config")},
		{"TMPDIR", filepath.Join(taskDir, "tmp")},
		{"NPM_CONFIG_UPDATE_NOTIFIER", "false"},
	})
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("task tooling failed: %v\n%s", err, out)
	}

	for _, rel := range []string{
		".npmrc",
		".gitconfig",
		".ssh/id_ed25519",
		".ssh/known_hosts",
	} {
		fi, err := os.Stat(filepath.Join(home, rel))
		if err != nil {
			t.Fatalf("missing %s: %v", rel, err)
		}
		sys, ok := fi.Sys().(*syscall.Stat_t)
		if !ok || sys.Uid != uid || sys.Gid != gid {
			t.Fatalf("%s owner=%v, want %d:%d", rel, fi.Sys(), uid, gid)
		}
	}
	// pip --user 安装到任务 HOME 的 .local 下。
	matches, _ := filepath.Glob(filepath.Join(home, ".local", "lib", "python*", "site-packages", "blade_home_probe.py"))
	if len(matches) == 0 {
		t.Fatalf("pip --user did not install under task HOME: %s", home)
	}
}
