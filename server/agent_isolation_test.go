package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// snapshotIso 保存/恢复进程级隔离状态，避免测试之间互相污染（InstallAgentIsolation
// 写的就是这个全局变量）。
func snapshotIso(t *testing.T) {
	t.Helper()
	old := agentIso
	t.Cleanup(func() { agentIso = old })
}

func TestScrubAgentEnvDropsCredentialsKeepsToolchain(t *testing.T) {
	snapshotIso(t)
	agentIso = agentIsoState{enabled: true, user: "blade-worker", home: "/home/blade-worker"}

	in := []string{
		"PATH=/usr/bin:/bin",
		"JAVA_HOME=/usr/lib/jvm/default",
		"NODE_OPTIONS=--max-old-space-size=2048",
		"ANTHROPIC_API_KEY=sk-ant-xxx",
		"OPENAI_API_KEY=sk-xxx",
		"BLADE_PG_DSN=postgres://blade:secret@127.0.0.1/blade",
		"AWS_SECRET_ACCESS_KEY=xxx",
		"GITHUB_TOKEN=ghp_xxx",
		"GPG_AGENT_INFO=/run/user/0/gpg",
		"SSH_AUTH_SOCK=/tmp/ssh-agent.sock",
		"HOME=/root",
		"USER=root",
		"LOGNAME=root",
		"DB_PASSWORD=hunter2",
		"MY_CREDENTIALS=xxx",
		"TOKENIZERS_PARALLELISM=false",
	}
	out := scrubAgentEnv(in)
	joined := strings.Join(out, "\n")

	for _, keep := range []string{"PATH=", "JAVA_HOME=", "NODE_OPTIONS="} {
		if !strings.Contains(joined, keep) {
			t.Errorf("工具链变量 %s 被误删：agent 的常规命令会坏", keep)
		}
	}
	for _, drop := range []string{"ANTHROPIC_API_KEY", "OPENAI_API_KEY", "BLADE_PG_DSN",
		"AWS_SECRET_ACCESS_KEY", "GITHUB_TOKEN", "GPG_AGENT_INFO", "SSH_AUTH_SOCK",
		"DB_PASSWORD", "MY_CREDENTIALS"} {
		if strings.Contains(joined, drop+"=") {
			t.Errorf("凭据类变量 %s 泄漏给子进程", drop)
		}
	}
	if !strings.Contains(joined, "HOME=/home/blade-worker") || !strings.Contains(joined, "USER=blade-worker") {
		t.Errorf("HOME/USER 没改写成 worker：\n%s", joined)
	}
}

// TestScrubAgentEnvLastWins 钉住去重语义：BLADE 在 os.Environ() 之后 append 覆盖项
// （如代理 env），libc getenv 取第一个，所以必须保留**最后一次**出现的值。
func TestScrubAgentEnvLastWins(t *testing.T) {
	snapshotIso(t)
	agentIso = agentIsoState{enabled: true, user: "w", home: "/home/w"}
	out := scrubAgentEnv([]string{"HTTP_PROXY=http://old:1", "HTTP_PROXY=http://new:2", "HTTP_PROXY=http://newest:3"})
	got := strings.Join(out, ",")
	if strings.Count(got, "HTTP_PROXY=") != 1 || !strings.Contains(got, "http://newest:3") {
		t.Fatalf("去重结果 = %q，要保留最后一次出现", got)
	}
}

func TestAgentEnvDenied(t *testing.T) {
	for _, k := range []string{"ANTHROPIC_API_KEY", "blade_agent_user", "GH_TOKEN", "SSH_AUTH_SOCK", "HOME", "some_secret"} {
		if !agentEnvDenied(k) {
			t.Errorf("%s 应当被清洗", k)
		}
	}
	for _, k := range []string{"PATH", "JAVA_HOME", "LANG", "TERM", "PLAYWRIGHT_BROWSERS_PATH", "http_proxy"} {
		if agentEnvDenied(k) {
			t.Errorf("%s 不该被清洗", k)
		}
	}
}

func TestAgentPathGuardAllowsRootsOnly(t *testing.T) {
	oldGuard := fileGuard
	t.Cleanup(func() { fileGuard = oldGuard })
	root := t.TempDir()
	fileGuard = fileGuardState{installed: true, roots: []string{root}}

	if err := agentPathGuard(root); err != nil {
		t.Fatalf("根目录本身被拒：%v", err)
	}
	if err := agentPathGuard(filepath.Join(root, "tasks", "1", "a.txt")); err != nil {
		t.Fatalf("子路径被拒：%v", err)
	}
	// 前缀相同但不是子目录（/x/data 与 /x/database）不能被放行。
	sibling := root + "base"
	if err := agentPathGuard(sibling); err == nil {
		t.Fatalf("%s 只是前缀相同，不该被当成根内路径", sibling)
	}
	if err := agentPathGuard("/etc/passwd"); err == nil {
		t.Fatal("/etc/passwd 应被拒")
	}

	// 未安装边界（显式排障开关）= 不设限。
	fileGuard = fileGuardState{}
	if err := agentPathGuard("/etc/passwd"); err != nil {
		t.Fatalf("未安装边界时不该拦截：%v", err)
	}
}

func TestAgentAllowedRootsResolvesSymlinksAndRejectsMissing(t *testing.T) {
	dir := t.TempDir()
	data := filepath.Join(dir, "data")
	skill := filepath.Join(dir, "skills")
	for _, d := range []string{data, skill} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(dir, "data-link")
	if err := os.Symlink(data, link); err != nil {
		t.Fatal(err)
	}

	roots, err := agentAllowedRoots(data, skill, link)
	if err != nil {
		t.Fatal(err)
	}
	realData, _ := filepath.EvalSymlinks(data)
	// data、skills、软链（解析后等于 data）→ 去重后 2 个，且都是真实路径。
	if len(roots) != 2 {
		t.Fatalf("roots = %v，期望 2 个（软链去重后）", roots)
	}
	for _, r := range roots {
		if r == link {
			t.Fatalf("允许根没解析成真实路径：%s", r)
		}
	}
	found := false
	for _, r := range roots {
		if r == realData {
			found = true
		}
	}
	if !found {
		t.Fatalf("roots = %v，缺少真实 data 根 %s", roots, realData)
	}

	if _, err := agentAllowedRoots(data, skill, filepath.Join(dir, "nope")); err == nil {
		t.Fatal("不存在的额外根应当报错（启动期暴露，而不是运行时静默失效）")
	}
}

func TestInstallAgentIsolationDisabledByDefault(t *testing.T) {
	snapshotIso(t)
	t.Setenv("BLADE_AGENT_USER", "")
	agentIso = agentIsoState{}
	if err := InstallAgentIsolation(t.TempDir(), t.TempDir(), t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if agentIso.enabled {
		t.Fatal("未设置 BLADE_AGENT_USER 时不该启用隔离")
	}
}

// TestInstallAgentIsolationRejectsDataDirContainingKeyDir 钉住一条 fail-closed 检查：
// -data 指向可执行文件目录时，jwt.key/config.json 就落在 agent 的可写树里，降权等于没降。
func TestInstallAgentIsolationRejectsDataDirContainingKeyDir(t *testing.T) {
	snapshotIso(t)
	dir := t.TempDir()
	t.Setenv("BLADE_AGENT_USER", "root") // 用 root 绕开"找不到用户"，让检查先命中
	err := InstallAgentIsolation(filepath.Join(dir, "data"), dir, filepath.Join(dir, "skills"))
	if err == nil {
		t.Fatal("key 目录在 data 目录里应当拒绝启动")
	}
}

// TestPrepareAgentStateDirsHandsTreeToAgent 用当前 uid/gid 代替 worker（测试进程不是
// root，chown 到别人会失败）：验证整棵 data 树的属主与目录模式（setgid + 组可写）。
func TestPrepareAgentStateDirsHandsTreeToAgent(t *testing.T) {
	snapshotIso(t)
	root := t.TempDir()
	run := filepath.Join(root, "tasks", "1", "i2")
	if err := os.MkdirAll(run, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(run, "artifacts.txt")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	agentIso = agentIsoState{enabled: true, uid: uint32(os.Getuid()), gid: uint32(os.Getgid())}
	if err := prepareAgentStateDirs(root); err != nil {
		t.Fatal(err)
	}
	// data 根由 root 持有且不可组写，防止 worker 替换其下的受保护目录；
	// tasks/任务目录/工作目录保持 setgid + 组可写（任务目录还带 sticky）。
	if fi, err := os.Stat(root); err != nil {
		t.Fatal(err)
	} else if fi.Mode().Perm()&0o002 != 0 || fi.Mode().Perm() != 0o755 {
		t.Errorf("data 根应固定为 0755（无组写），got %o", fi.Mode().Perm())
	}
	for _, d := range []string{filepath.Join(root, "tasks"), run} {
		fi, err := os.Stat(d)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode()&os.ModeSetgid == 0 {
			t.Errorf("%s 没有 setgid：之后服务端新建的子目录不会继承 worker 组", d)
		}
		if fi.Mode().Perm()&0o020 == 0 {
			t.Errorf("%s 组不可写：降权后的 agent 写不进自己的产物目录", d)
		}
	}
	if fi, err := os.Stat(file); err != nil || fi.Mode().Perm() != 0o644 {
		t.Errorf("普通文件的权限不该被改动：%v %v", fi.Mode(), err)
	}
}

func TestPrepareAgentStateDirsProtectsPrivilegedTreesAndGuardBlocksThem(t *testing.T) {
	snapshotIso(t)
	oldGuard := fileGuard
	t.Cleanup(func() { fileGuard = oldGuard })

	data := t.TempDir()
	skills := t.TempDir()
	caKey := filepath.Join(data, "traffic", "_ca", "mitmproxy-ca.pem")
	pubCert := filepath.Join(data, "traffic", "_public_ca", "mitmproxy-ca-cert.pem")
	idxFile := filepath.Join(data, "traffic", "_index", "index.sqlite")
	arcFile := filepath.Join(data, "archives", "tasks", "task-1.tar.zst")
	trFile := filepath.Join(data, "transcripts", "exp1-main.jsonl")
	legacyJWT := filepath.Join(data, jwtKeyFilename)
	taskFile := filepath.Join(data, "tasks", "1", "i1", "note.txt")

	for _, f := range []string{caKey, pubCert, idxFile, arcFile, trFile, legacyJWT, taskFile} {
		if err := os.MkdirAll(filepath.Dir(f), 0o775); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte("fixture"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	agentIso = agentIsoState{enabled: true, uid: uint32(os.Getuid()), gid: uint32(os.Getgid())}
	if err := prepareAgentStateDirs(data); err != nil {
		t.Fatal(err)
	}

	for _, dir := range []string{
		filepath.Join(data, "traffic", "_ca"),
		filepath.Join(data, "traffic", "_index"),
		filepath.Join(data, "archives"),
		filepath.Join(data, "transcripts"),
	} {
		fi, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o700 {
			t.Errorf("特权目录 %s 权限必须收敛为 0700，got %o", dir, fi.Mode().Perm())
		}
	}
	for _, privFile := range []string{caKey, idxFile, arcFile, trFile, legacyJWT} {
		fi, err := os.Stat(privFile)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Errorf("特权文件 %s 权限必须收敛为 0600，got %o", privFile, fi.Mode().Perm())
		}
	}
	if fi, err := os.Stat(pubCert); err != nil || fi.Mode().Perm() != 0o644 {
		t.Errorf("公开证书 %s 应保持只读可读 0644：perm=%o err=%v", pubCert, fi.Mode().Perm(), err)
	}

	if err := InstallFileRootGuard(data, skills); err != nil {
		t.Fatal(err)
	}
	realCAKey, _ := filepath.EvalSymlinks(caKey)
	realPubCert, _ := filepath.EvalSymlinks(pubCert)
	realArc, _ := filepath.EvalSymlinks(arcFile)
	realTr, _ := filepath.EvalSymlinks(trFile)
	realTask, _ := filepath.EvalSymlinks(taskFile)

	for _, denied := range []string{realCAKey, realArc, realTr} {
		if err := agentPathGuard(denied); err == nil {
			t.Errorf("agentPathGuard 应阻止访问 %s", denied)
		}
	}
	for _, allowed := range []string{realPubCert, realTask} {
		if err := agentPathGuard(allowed); err != nil {
			t.Errorf("agentPathGuard 不应误拦截 %s：%v", allowed, err)
		}
	}
}

func TestScrubAgentEnvAlwaysStripsSecretsWithoutDowngrade(t *testing.T) {
	snapshotIso(t)
	agentIso = agentIsoState{enabled: false}
	out := strings.Join(scrubAgentEnv([]string{
		"HOME=/home/kali", "USER=kali", "ANTHROPIC_API_KEY=sk-ant", "OPENAI_API_KEY=sk",
		"BLADE_PG_DSN=postgres://blade:secret@127.0.0.1/blade", "PATH=/usr/bin:/bin",
	}), "\n")
	if strings.Contains(out, "ANTHROPIC_API_KEY") || strings.Contains(out, "OPENAI_API_KEY") || strings.Contains(out, "BLADE_PG_DSN") {
		t.Fatalf("secrets leaked without downgrade: %s", out)
	}
	if !strings.Contains(out, "HOME=/home/kali") || !strings.Contains(out, "USER=kali") || !strings.Contains(out, "PATH=/usr/bin:/bin") {
		t.Fatalf("non-secret user env should be preserved when isolation disabled: %s", out)
	}
}
