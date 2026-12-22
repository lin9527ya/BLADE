package server

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	actool "github.com/lin9527ya/Norma/tool"
	"github.com/lin9527ya/blade/guard"
	"github.com/lin9527ya/blade/safefs"
)

// agentIso 是 agent 降权的进程级配置（一次安装、全局生效）。未启用时一切保持原行为：
// agent 与服务端同权——提示注入即控制台全权（见 deploy/README.md「信任模型」）。
type agentIsoState struct {
	enabled    bool
	user       string
	uid        uint32
	gid        uint32
	home       string
	dataDir    string
	roots      []string // 文件工具允许访问的真实根（已 EvalSymlinks）
	perTaskUID bool
	uidBase    uint32
}

var agentIso agentIsoState

// fileGuard holds the file-tool allow roots. It is installed regardless of
// BLADE_AGENT_USER: dropping privileges is optional, but a prompt-injected
// Read/Write must not reach ~/.ssh or the JWT key on a default deployment.
type fileGuardState struct {
	installed bool
	roots     []string // real paths (EvalSymlinks)
	denied    []string // real paths inside dataDir forbidden even when dataDir is an allow root
}

var fileGuard fileGuardState

var privilegedDataSubdirs = []string{
	filepath.Join("traffic", "_ca"),
	filepath.Join("traffic", "_index"),
	filepath.Join("traffic", "_blobs"),
	"archives",
	"transcripts",
}

// taskProtectedSubdirs are direct children of data/tasks/<id>/ written by the
// root control plane (execution logs, staged CVE scripts, cached intel, SDK
// tool-output spills, screenshots). The worker may read them (group r/x) but
// must never be able to create, link or replace entries inside them.
var taskProtectedSubdirs = map[string]bool{
	"executions":  true,
	"cve":         true,
	"intel":       true,
	"screenshots": true,
	"cmd-output":  true,
	"task-output": true,
	"transcripts": true,
}

func agentDeniedSubpaths(realDataDir string) []string {
	if realDataDir == "" {
		return nil
	}
	out := make([]string, 0, len(privilegedDataSubdirs)+2)
	for _, rel := range privilegedDataSubdirs {
		out = append(out, filepath.Join(realDataDir, rel))
	}
	out = append(out, filepath.Join(realDataDir, "searxng"))
	out = append(out, filepath.Join(realDataDir, jwtKeyFilename))
	return out
}

func isUnderDeniedPath(abs string, denied []string) bool {
	sep := string(os.PathSeparator)
	for _, d := range denied {
		if abs == d || strings.HasPrefix(abs, d+sep) {
			return true
		}
	}
	return false
}

const settingFileRootsOpenEnv = "BLADE_AGENT_FILE_ROOTS_OPEN"

// agentEnvDenyPrefixes / agentEnvDenyFragments 是子进程环境的"疑似凭据"判定。
//
// 刻意用**黑名单**而不是白名单：白名单会悄悄弄坏 agent 依赖的一堆工具变量
// （JAVA_HOME / NODE_OPTIONS / PLAYWRIGHT_BROWSERS_PATH…），而它们不是秘密。代价是
// "没被模式覆盖的新秘密"会漏——新增带凭据的环境变量时，记得把前缀补到这里。
var agentEnvDenyPrefixes = []string{
	"ANTHROPIC_", "OPENAI_", "CLAUDE_", "BLADE_",
	"AWS_", "GH_", "GITHUB_", "AZURE_", "GOOGLE_", "GCP_", "HF_", "HUGGINGFACE_",
}

var agentEnvDenyFragments = []string{
	"API_KEY", "APIKEY", "ACCESS_KEY", "SECRET", "TOKEN", "PASSWORD", "PASSWD",
	"CREDENTIAL", "PRIVATE_KEY",
}

// agentEnvOverrideKeys 不继承，而是由 BLADE 重写（家目录/身份/条目指向服务端用户的都换掉）。
var agentEnvOverrideKeys = map[string]bool{
	"HOME": true, "USER": true, "LOGNAME": true,
	"XDG_CONFIG_HOME": true, "XDG_CACHE_HOME": true, "XDG_DATA_HOME": true,
	"SSH_AUTH_SOCK": true, "SSH_AGENT_PID": true, "GPG_AGENT_INFO": true, "KRB5CCNAME": true,
}

// InstallAgentIsolation 按 BLADE_AGENT_USER 给 agent 的**执行面**上锁：
//
//   - 命令（Bash / 后台任务 / 交互式 shell / run_execution / 自定义工具）以该用户身份运行；
//   - 子进程环境按"疑似凭据"模式清洗——LLM key、BLADE_* 等不再被继承；
//   - Norma 的文件工具（Read/Write/Edit/MultiEdit/LS/Glob/Grep）被限制在
//     dataDir + skillDir + BLADE_AGENT_READ_ROOTS 之内（逗号或冒号分隔）。
//
// 未设置 BLADE_AGENT_USER 时什么都不做，只留一行信任模型提示——行为与之前完全一致。
// 设置后要求进程是 root（降权需要），否则**报错而不是静默**：配了却没生效比不配更危险。
func InstallAgentIsolation(dataDir, keyDir, skillDir string) error {
	spec := strings.TrimSpace(os.Getenv("BLADE_AGENT_USER"))
	if spec == "" {
		log.Printf("[isolation] 未启用 agent 降权（BLADE_AGENT_USER 未设置）：agent 与服务端同权，" +
			"提示注入即控制台全权。隔离做法见 deploy/README.md「信任模型」")
		return nil
	}
	// keyDir 放 jwt.key 镜像、config.json 也在它旁边。它若落在 dataDir 里面，降权后
	// agent 依然读得到——那就不用降权了。宁可拒绝启动，也不给一个"看着隔离、实则没隔"的状态。
	if d, k := filepath.Clean(dataDir), filepath.Clean(keyDir); k == d || strings.HasPrefix(k, d+string(os.PathSeparator)) {
		return fmt.Errorf("data 目录 %s 包含了密钥/配置目录 %s（jwt.key、config.json）："+
			"隔离模式要求 -data 与可执行文件目录分开（默认 data/ 子目录即可）", d, k)
	}
	uid, gid, home, err := resolveAgentAccount(spec)
	if err != nil {
		return fmt.Errorf("BLADE_AGENT_USER=%q: %w", spec, err)
	}
	if os.Geteuid() != 0 {
		return fmt.Errorf("BLADE_AGENT_USER=%q 需要以 root 启动才能降权（当前 euid=%d）", spec, os.Geteuid())
	}
	roots, err := agentAllowedRoots(dataDir, skillDir, os.Getenv("BLADE_AGENT_READ_ROOTS"))
	if err != nil {
		return err
	}
	var denied []string
	if len(roots) > 0 && strings.TrimSpace(dataDir) != "" {
		denied = agentDeniedSubpaths(roots[0])
	}
	realData, _ := filepath.Abs(dataDir)
	if real, rerr := filepath.EvalSymlinks(realData); rerr == nil {
		realData = real
	}
	perTask := true
	if v := strings.ToLower(strings.TrimSpace(os.Getenv("BLADE_AGENT_PER_TASK_UID"))); v == "0" || v == "false" || v == "no" || v == "off" {
		perTask = false
	}
	uidBase := uint32(200000)
	if v := strings.TrimSpace(os.Getenv("BLADE_AGENT_UID_BASE")); v != "" {
		if n, nerr := strconv.ParseUint(v, 10, 32); nerr == nil && n >= 100000 && n < 2000000000 {
			uidBase = uint32(n)
		}
	}
	agentIso = agentIsoState{enabled: true, user: spec, uid: uid, gid: gid, home: home,
		dataDir: realData, roots: roots, perTaskUID: perTask, uidBase: uidBase}
	// Keep the file guard's roots identical to the isolation roots; the guard is
	// installed by InstallFileRootGuard either before or after this call.
	if fileGuard.installed {
		fileGuard.roots = roots
		fileGuard.denied = denied
	}

	if err := prepareAgentStateDirs(dataDir); err != nil {
		return fmt.Errorf("把 data 目录交给 agent 用户：%w", err)
	}
	actool.SetExecHook(hardenAgentCmd)
	actool.SetPathGuard(agentPathGuard)
	log.Printf("[isolation] agent 以 %s (uid=%d gid=%d, home=%s) 执行；文件工具允许访问：%s；子进程环境已按凭据模式清洗",
		spec, uid, gid, home, strings.Join(roots, "、"))
	return nil
}

// prepareAgentStateDirs 收紧 dataDir 权限，只把明确的 agent 工作目录开放给
// worker 用户：
//   - dataDir / data/tasks / 每个任务目录保持 root 属主，目录带 setgid+sticky；
//     worker 在组内可创建工作区，但无法重命名、删除或替换 root 拥有的目录项，
//     防止 worker 把 data/tasks/<id> 换成软链后让 root 跟随写入。
//   - 服务端特权目录（CA 私钥、流量索引、归档、转写、SearXNG 配置）保持 root
//     且 0700/0600。
//   - 任务内由服务端托管写入的子目录（executions/cve/intel/screenshots/
//     cmd-output/task-output/transcripts）保持 root 0570/0640（组可读不可写），
//     杜绝 worker 在其中预放软链或替换目录。
//   - 其它目录保持 root 属主 + worker 组可写 sticky（setgid 让新建文件继承组），
//     普通文件仍归 worker 以便读写自己的产物。
func prepareAgentStateDirs(dataDir string) error {
	uid, gid := int(agentIso.uid), int(agentIso.gid)
	identFor := func(p string) (int, int) {
		if tid := taskIDUnderData(dataDir, p); tid > 0 {
			if tu, tg, ok := taskIdentityForID(tid); ok {
				return int(tu), int(tg)
			}
		}
		return uid, gid
	}
	srvUID, srvGID := os.Geteuid(), os.Getegid()
	denied := map[string]bool{
		filepath.Join(dataDir, "searxng"): true,
	}
	if p := filepath.Join(dataDir, "searxng"); func() bool { _, err := os.Lstat(p); return err == nil }() {
		_ = hardenServerOnlyTree(p, srvUID, srvGID)
	}
	for _, rel := range privilegedDataSubdirs {
		p := filepath.Join(dataDir, rel)
		denied[p] = true
		if _, err := os.Lstat(p); err == nil {
			_ = hardenServerOnlyTree(p, srvUID, srvGID)
		}
	}
	trafficRoot := filepath.Join(dataDir, "traffic")
	publicCADir := filepath.Join(trafficRoot, "_public_ca")
	jwtLegacy := filepath.Join(dataDir, jwtKeyFilename)
	tasksRoot := filepath.Join(dataDir, "tasks")
	// dataDir 本身必须 root 持有：否则 worker 可重命名其下的受保护目录。
	if fi, err := os.Lstat(dataDir); err == nil && !fi.IsDir() {
		return fmt.Errorf("data 目录 %s 不是目录", dataDir)
	}
	_ = os.Lchown(dataDir, srvUID, srvGID)
	_ = os.Chmod(dataDir, 0o755)

	return filepath.WalkDir(dataDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if denied[p] {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		// 保持 data/traffic 与只读公钥证书目录归服务端所有（仅授予遍历/只读权限）。
		if p == trafficRoot || p == publicCADir {
			_ = os.Lchown(p, srvUID, srvGID)
			if d.IsDir() {
				_ = os.Chmod(p, 0o755)
			}
			return nil
		}
		if strings.HasPrefix(p, publicCADir+string(os.PathSeparator)) {
			_ = os.Lchown(p, srvUID, srvGID)
			if d.IsDir() {
				_ = os.Chmod(p, 0o755)
			} else {
				_ = os.Chmod(p, 0o644)
			}
			return nil
		}
		if p == jwtLegacy {
			_ = os.Lchown(p, srvUID, srvGID)
			if !d.IsDir() {
				_ = os.Chmod(p, 0o600)
			}
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			// 不跟随软链；降权执行身份不应拥有指向外部的链接。
			_ = os.Lchown(p, srvUID, srvGID)
			return nil
		}
		// 任务根（data/tasks）以及任务目录：root 所有 + 组 worker + sticky/setgid。
		isTaskRoot := p == tasksRoot
		isTaskDir := filepath.Dir(p) == tasksRoot
		// 任务内由 root 托管写入的子目录：仅给 worker 组读/进入，不给写。
		if filepath.Dir(filepath.Dir(p)) == tasksRoot {
			// p = data/tasks/<id>/<child>
			if taskProtectedSubdirs[filepath.Base(p)] && d.IsDir() {
				_, pgid := identFor(p)
				_ = os.Lchown(p, srvUID, pgid)
				_ = os.Chmod(p, 0o750|os.ModeSetgid)
				_ = hardenTaskProtectedTree(p, srvUID, pgid)
				return filepath.SkipDir
			}
		}
		if isTaskRoot || isTaskDir {
			_, pgid := identFor(p)
			_ = os.Lchown(p, srvUID, pgid)
			if d.IsDir() {
				if err := os.Chmod(p, 0o775|os.ModeSetgid|os.ModeSticky); err != nil {
					return err
				}
			}
			return nil
		}
		if d.IsDir() {
			_, pgid := identFor(p)
			_ = os.Lchown(p, srvUID, pgid)
			if p == dataDir {
				_ = os.Chmod(p, 0o755)
				return nil
			}
			// 目录由 root 持有、组 worker 可写并带 sticky：worker 不能替换 root 目录项。
			if err := os.Chmod(p, 0o775|os.ModeSetgid|os.ModeSticky); err != nil {
				return err
			}
			return nil
		}
		// 普通文件：归属对应任务/worker（自己的产物可读写）。
		pu, pg := identFor(p)
		_ = os.Lchown(p, pu, pg)
		return nil
	})
}

// hardenTaskProtectedTree keeps root-managed task subdirs owned by root and
// group-readable by the worker (0750 dirs / 0640 files), without write access.
func hardenTaskProtectedTree(root string, srvUID, workerGID int) error {
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		_ = os.Lchown(p, srvUID, workerGID)
		if d.Type()&fs.ModeSymlink != 0 {
			_ = os.Remove(p)
			return nil
		}
		if d.IsDir() {
			_ = os.Chmod(p, 0o750|os.ModeSetgid)
		} else {
			_ = os.Chmod(p, 0o640)
		}
		return nil
	})
}

func hardenServerOnlyTree(root string, uid, gid int) error {
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		_ = os.Lchown(p, uid, gid)
		if d.Type()&fs.ModeSymlink != 0 {
			_ = os.Remove(p)
			return nil
		}
		if d.IsDir() {
			_ = os.Chmod(p, 0o700)
		} else {
			_ = os.Chmod(p, 0o600)
		}
		return nil
	})
}

// hardenAgentCmd 把一条即将执行的命令收敛到 agent 身份：降权 + 环境清洗。
// Norma 的 ExecHook 与 BLADE 自己的两个 spawn 点（run_execution、自定义工具）共用它；
// 隔离未启用时是 no-op。
func hardenAgentCmd(cmd *exec.Cmd) {
	taskHome := ""
	if agentIso.enabled {
		uid, gid := agentIso.uid, agentIso.gid
		if tid, ok := taskIDFromCmdDir(cmd.Dir); ok {
			if tuid, tgid, tok := taskIdentityForID(tid); tok {
				prepareTaskIdentityOnce(tid, agentIso.dataDir, tuid, tgid)
				uid, gid = tuid, tgid
				taskHome = taskHomeDir(agentIso.dataDir, tid)
			}
		}
		applyAgentCredentialAs(cmd, uid, gid)
		noNewPrivsWrapper(cmd)
	}
	// 环境变量凭据清洗**始终生效**（即使未启用 BLADE_AGENT_USER 降权）：子进程
	// 不应继承 LLM key、BLADE_PG_DSN 等平台秘密。HOME/USER 的改写只在降权时做，
	// 否则会破坏依赖本用户缓存的工具（Playwright 浏览器等）。
	cmd.Env = scrubAgentEnv(cmd.Env)
	if taskHome != "" {
		// per-task UID 与 blade-worker 不是同一个用户，不能共用 /var/lib/blade-worker
		// 作为 HOME（不可写）；每个任务使用自己的可写 home/.cache/.config/tmp。
		cmd.Env = setEnvOverrides(cmd.Env, [][2]string{
			{"HOME", taskHome},
			{"XDG_CACHE_HOME", filepath.Join(taskHome, ".cache")},
			{"XDG_CONFIG_HOME", filepath.Join(taskHome, ".config")},
			// prepareTaskIdentityOnce 在 taskDir 下创建 tmp（home 本身只放 .cache/.config）。
			{"TMPDIR", filepath.Join(filepath.Dir(taskHome), "tmp")},
		})
	}
	// Unique per-command marker so killGroup can find setsid/double-forked
	// descendants even after they leave the process group and are reparented
	// to the subreaper. Kept out of BLADE_ prefix so it survives scrub rules.
	var tag [12]byte
	if _, err := rand.Read(tag[:]); err == nil {
		cmd.Env = append(cmd.Env, "PROC_OWNER_TAG="+hex.EncodeToString(tag[:]))
	}
	// Decoy environment credential: benign tools ignore it; if it appears in
	// outbound tool arguments the anti-honeypot Guard attributes exfiltration.
	if tok := ensureCanaryToken(); tok != "" {
		cmd.Env = append(cmd.Env, "DECOY_API_TOKEN="+tok)
	}
	// 反反制子进程硬护栏（ArtexPot Class 1/2 纵深防御）：
	// 1. PYTHONDONTWRITEBYTECODE=1 / PYTHONSAFEPATH=1 / PYTHONNOUSERSITE=1：
	//    禁止 Python 把 cwd 隐式加入 sys.path，封死靶机目录 __pycache__/*.pyc 与同名模块劫持；
	// 2. GIT_CONFIG_NOSYSTEM/GLOBAL + GIT_ALLOW_PROTOCOL=http:https：
	//    阻断外部/系统 git 配置与 ext:: 协议命令执行。
	cmd.Env = setEnvOverrides(cmd.Env, [][2]string{
		{"PYTHONDONTWRITEBYTECODE", "1"},
		{"PYTHONSAFEPATH", "1"},
		{"PYTHONNOUSERSITE", "1"},
		{"GIT_CONFIG_NOSYSTEM", "1"},
		{"GIT_CONFIG_GLOBAL", "/dev/null"},
		{"GIT_TERMINAL_PROMPT", "0"},
		{"GIT_ALLOW_PROTOCOL", "http:https"},
	})
}

// InstallAgentEnvGuard 无条件安装子进程执行钩子：即使未配置 BLADE_AGENT_USER，
// agent 的 Bash/长任务/自定义工具/MCP stdio 子进程也会先清洗疑似凭据环境变量。
var agentEnvGuardInstalled bool

func ensureCanaryToken() string {
	if tok := guard.CanaryToken(); tok != "" {
		return tok
	}
	var b [18]byte
	if _, err := rand.Read(b[:]); err != nil {
		return ""
	}
	tok := "cnry_" + hex.EncodeToString(b[:])
	guard.SetCanaryToken(tok)
	return tok
}

func InstallAgentEnvGuard() {
	agentEnvGuardInstalled = true
	ensureCanaryToken()
	actool.SetExecHook(hardenAgentCmd)
	log.Printf("[env-guard] agent 子进程环境变量凭据清洗已启用（ANTHROPIC_*/OPENAI_*/BLADE_*/*TOKEN*/*SECRET* 等不继承）")
}

// scrubAgentEnv 丢掉疑似凭据的环境变量，并把 HOME/USER 指向 worker。
// 同名键取**最后一次出现**（append 覆盖语义；libc getenv 取第一个，不去重就会拿到旧值）。
func scrubAgentEnv(env []string) []string {
	if env == nil {
		env = os.Environ()
	}
	val := make(map[string]string, len(env)+3)
	order := make([]string, 0, len(env)+3)
	for _, kv := range env {
		i := strings.IndexByte(kv, '=')
		if i <= 0 {
			continue
		}
		k := kv[:i]
		if agentEnvDenied(k) {
			up := strings.ToUpper(k)
			if !agentIso.enabled && agentEnvOverrideKeys[up] {
				// 未降权：保留本用户 HOME/USER/XDG，避免弄坏 Playwright 缓存等本机工具。
			} else {
				continue
			}
		}
		if _, ok := val[k]; !ok {
			order = append(order, k)
		}
		val[k] = kv
	}
	out := make([]string, 0, len(order)+3)
	for _, k := range order {
		out = append(out, val[k])
	}
	if agentIso.enabled {
		out = append(out, "HOME="+agentIso.home, "USER="+agentIso.user, "LOGNAME="+agentIso.user)
	}
	return out
}

func agentEnvDenied(key string) bool {
	up := strings.ToUpper(key)
	if agentEnvOverrideKeys[up] {
		return true
	}
	for _, p := range agentEnvDenyPrefixes {
		if strings.HasPrefix(up, p) {
			return true
		}
	}
	for _, f := range agentEnvDenyFragments {
		if strings.Contains(up, f) {
			return true
		}
	}
	return false
}

// HardenSecrets tightens the key/config directory permissions at startup so a
// prompt-injected worker cannot read jwt.key or config.json even if a previous
// deployment left them group/world-readable.
func HardenSecrets(keyDir string) error {
	keyDir = strings.TrimSpace(keyDir)
	if keyDir == "" {
		return nil
	}
	var firstErr error
	set := func(name string, dir bool, mode os.FileMode) {
		p := filepath.Join(keyDir, name)
		fi, err := os.Lstat(p)
		if err != nil || fi.Mode()&os.ModeSymlink != 0 {
			return
		}
		if dir && !fi.IsDir() {
			return
		}
		if !dir && fi.IsDir() {
			return
		}
		if err := os.Chmod(p, mode); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	set("jwt.key", false, 0o600)
	set("config.json", false, 0o600)
	set(".env", false, 0o600)
	set(".blade-tls", true, 0o700)
	return firstErr
}

// agentPathGuard 是隔离模式下文件工具的允许面：只放行配置的根（含其子路径）。
// 它收到的是 Norma 解析过软链的真实路径，所以软链绕不过去。
func agentPathGuard(abs string) error {
	if !fileGuard.installed {
		return nil
	}
	if isUnderDeniedPath(abs, fileGuard.denied) {
		return fmt.Errorf("拒绝访问受限系统目录 %s（私钥/流量索引/归档/转写受保护）", abs)
	}
	for _, root := range fileGuard.roots {
		if abs == root || strings.HasPrefix(abs, root+string(os.PathSeparator)) {
			return nil
		}
	}
	return fmt.Errorf("拒绝访问 %s：隔离模式下文件工具只允许访问 %s；其它路径请用 Bash 在任务目录内处理",
		abs, strings.Join(fileGuard.roots, "、"))
}

// InstallFileRootGuard confines the agent's file tools to dataDir, skillDir and
// BLADE_AGENT_READ_ROOTS. It is independent of BLADE_AGENT_USER: without the
// guard, a prompt-injected Read/Write can reach ~/.ssh/authorized_keys or the
// JWT key even when the process runs unprivileged.
//
// BLADE_AGENT_FILE_ROOTS_OPEN=1 disables the guard for troubleshooting only; the
// startup log says so explicitly.
func InstallFileRootGuard(dataDir, skillDir string) error {
	fileGuard = fileGuardState{}
	safefs.SetDataRoot(dataDir)
	if v := strings.ToLower(strings.TrimSpace(os.Getenv(settingFileRootsOpenEnv))); v == "1" || v == "true" || v == "yes" {
		actool.SetPathGuard(nil)
		actool.SetPathRootResolver(nil)
		log.Printf("[file-guard] 已按 %s 关闭文件工具边界：agent 可读写任意路径（仅用于排障）", settingFileRootsOpenEnv)
		return nil
	}
	roots, err := agentAllowedRoots(dataDir, skillDir, os.Getenv("BLADE_AGENT_READ_ROOTS"))
	if err != nil {
		return err
	}
	var denied []string
	if len(roots) > 0 && strings.TrimSpace(dataDir) != "" {
		denied = agentDeniedSubpaths(roots[0])
	}
	fileGuard = fileGuardState{installed: true, roots: roots, denied: denied}
	actool.SetPathGuard(agentPathGuard)
	// Norma v0.5.18+: file tools operate through os.Root anchored at the allowed
	// root, closing the check→write symlink TOCTOU window.
	actool.SetPathRootResolver(fileToolRootResolver)
	log.Printf("[file-guard] 文件工具限制在：%s（os.Root 根约束；已排除 CA 私钥/索引/归档/转写）",
		strings.Join(roots, "、"))
	return nil
}

// fileToolRootResolver maps an absolute path to the longest allowed root and
// relative path for Norma's os.Root-backed file tools. Symlinks can never
// escape the returned root (os.Root rejects them), and denied server-managed
// subpaths are refused before opening.
func fileToolRootResolver(abs string) (root, rel string, err error) {
	if !fileGuard.installed || len(fileGuard.roots) == 0 {
		return "", "", fmt.Errorf("拒绝访问 %s：文件工具边界未安装", abs)
	}
	check, aerr := filepath.Abs(abs)
	if aerr != nil {
		check = filepath.Clean(abs)
	}
	candidates := []string{filepath.Clean(check)}
	if real, rerr := resolveGuardRealPath(check); rerr == nil && real != check {
		candidates = append(candidates, real)
	}
	for _, cand := range candidates {
		for _, r := range fileGuard.roots {
			if cand != r && !strings.HasPrefix(cand, r+string(os.PathSeparator)) {
				continue
			}
			relPath, rerr := filepath.Rel(r, cand)
			if rerr != nil || relPath == ".." || strings.HasPrefix(relPath, ".."+string(os.PathSeparator)) {
				continue
			}
			full := filepath.Join(r, relPath)
			if isUnderDeniedPath(full, fileGuard.denied) || isUnderDeniedPath(cand, fileGuard.denied) {
				return "", "", fmt.Errorf("拒绝访问受限系统目录 %s（私钥/流量索引/归档/转写受保护）", abs)
			}
			return r, relPath, nil
		}
	}
	return "", "", fmt.Errorf("拒绝访问 %s：不在文件工具允许根内", abs)
}

// resolveGuardRealPath resolves the deepest existing ancestor with symlinks
// resolved (target may not exist yet for writes).
func resolveGuardRealPath(abs string) (string, error) {
	tail := ""
	cur := abs
	for {
		real, err := filepath.EvalSymlinks(cur)
		if err == nil {
			if tail == "" {
				return real, nil
			}
			return filepath.Join(real, tail), nil
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", err
		}
		tail = filepath.Join(filepath.Base(cur), tail)
		cur = parent
	}
}

// agentAllowedRoots 解析允许根为真实路径。dataDir / skillDir 必须存在；额外根来自
// BLADE_AGENT_READ_ROOTS（PathListSeparator 或逗号分隔），写错就报错（启动期暴露）。
func agentAllowedRoots(dataDir, skillDir, extra string) ([]string, error) {
	seen := map[string]bool{}
	roots := make([]string, 0, 2)
	add := func(p string) error {
		p = strings.TrimSpace(p)
		if p == "" {
			return nil
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			return err
		}
		real, err := filepath.EvalSymlinks(abs)
		if err != nil {
			return fmt.Errorf("允许根 %s 不存在或无法解析：%w", p, err)
		}
		if seen[real] {
			return nil
		}
		seen[real] = true
		roots = append(roots, real)
		return nil
	}
	if err := add(dataDir); err != nil {
		return nil, err
	}
	if err := add(skillDir); err != nil {
		return nil, err
	}
	for _, p := range strings.FieldsFunc(extra, func(r rune) bool {
		return r == ',' || r == os.PathListSeparator || r == ';'
	}) {
		if err := add(p); err != nil {
			return nil, err
		}
	}
	return roots, nil
}

func taskIdentityForID(taskID int64) (uint32, uint32, bool) {
	if !agentIso.enabled || !agentIso.perTaskUID || taskID <= 0 {
		return agentIso.uid, agentIso.gid, false
	}
	base := agentIso.uidBase
	if base < 100000 {
		base = 200000
	}
	if taskID > 2000000000 || base+uint32(taskID) < base {
		return agentIso.uid, agentIso.gid, false
	}
	v := base + uint32(taskID)
	return v, v, true
}

func taskIDUnderData(dataDir, p string) int64 {
	if strings.TrimSpace(dataDir) == "" || strings.TrimSpace(p) == "" {
		return 0
	}
	rel, err := filepath.Rel(filepath.Clean(dataDir), filepath.Clean(p))
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return 0
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) < 2 || parts[0] != "tasks" {
		return 0
	}
	id, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || id <= 0 {
		return 0
	}
	return id
}

func taskIDFromCmdDir(dir string) (int64, bool) {
	dir = strings.TrimSpace(dir)
	if dir == "" || agentIso.dataDir == "" || !agentIso.perTaskUID {
		return 0, false
	}
	if !filepath.IsAbs(dir) {
		if abs, err := filepath.Abs(dir); err == nil {
			dir = abs
		}
	}
	id := taskIDUnderData(agentIso.dataDir, dir)
	return id, id > 0
}

var taskIdentityPrepared sync.Map

func taskHomeDir(dataDir string, taskID int64) string {
	if dataDir == "" || taskID <= 0 {
		return ""
	}
	return filepath.Join(dataDir, "tasks", strconv.FormatInt(taskID, 10), "home")
}

// setEnvOverrides 去掉同名旧值再追加覆盖值，避免 libc getenv 取到旧 HOME。
func setEnvOverrides(env []string, overrides [][2]string) []string {
	drop := make(map[string]bool, len(overrides))
	for _, kv := range overrides {
		drop[kv[0]] = true
	}
	out := make([]string, 0, len(env)+len(overrides))
	for _, kv := range env {
		k, _, ok := strings.Cut(kv, "=")
		if ok && drop[k] {
			continue
		}
		out = append(out, kv)
	}
	for _, kv := range overrides {
		out = append(out, kv[0]+"="+kv[1])
	}
	return out
}

func prepareTaskIdentityOnce(taskID int64, dataDir string, uid, gid uint32) {
	if taskID <= 0 || dataDir == "" {
		return
	}
	if _, loaded := taskIdentityPrepared.LoadOrStore(dataDir+"|"+strconv.FormatInt(taskID, 10), struct{}{}); loaded {
		return
	}
	taskDir := filepath.Join(dataDir, "tasks", strconv.FormatInt(taskID, 10))
	srvUID := os.Geteuid()
	_ = filepath.WalkDir(taskDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, rerr := filepath.Rel(taskDir, p)
		if rerr != nil {
			return nil
		}
		first := strings.Split(filepath.ToSlash(rel), "/")[0]
		if rel != "." && taskProtectedSubdirs[first] {
			_ = os.Lchown(p, srvUID, int(gid))
			if d.Type()&fs.ModeSymlink != 0 {
				_ = os.Remove(p)
				return nil
			}
			if d.IsDir() {
				_ = os.Chmod(p, 0o750|os.ModeSetgid)
				return nil
			}
			_ = os.Chmod(p, 0o640)
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			_ = os.Lchown(p, srvUID, int(gid))
			return nil
		}
		if d.IsDir() {
			_ = os.Lchown(p, srvUID, int(gid))
			_ = os.Chmod(p, os.FileMode(0o775)|os.ModeSetgid|os.ModeSticky)
			return nil
		}
		_ = os.Lchown(p, int(uid), int(gid))
		return nil
	})
	// 为 per-task UID 准备独立可写 HOME/缓存/临时目录（见 hardenAgentCmd）。
	// 注意 taskDir 本身必须保持 root:per-task-gid + setgid/sticky，不能被 chown 给
	// 任务 UID（否则可替换 executions/cve 等受保护子目录）；只创建/属主化其下子目录。
	if _, statErr := os.Stat(taskDir); statErr != nil {
		_ = os.MkdirAll(taskDir, 0o775)
		_ = os.Chown(taskDir, srvUID, int(gid))
		_ = os.Chmod(taskDir, os.FileMode(0o775)|os.ModeSetgid|os.ModeSticky)
	}
	home := taskHomeDir(dataDir, taskID)
	for _, dir := range []string{
		home,
		filepath.Join(home, ".cache"),
		filepath.Join(home, ".config"),
		filepath.Join(taskDir, "tmp"),
	} {
		if dir == "" {
			continue
		}
		_ = os.MkdirAll(dir, 0o700)
		_ = os.Chown(dir, int(uid), int(gid))
		_ = os.Chmod(dir, 0o700)
	}
	// OpenSSH 等工具按 uid 做 getpwuid，动态 per-task UID 需要 passwd/group 条目。
	ensureTaskIdentityPasswd(taskID, uid, gid, home)
	// nuclei 默认读取 $HOME/nuclei-templates；镜像把模板放在共享只读路径，
	// per-task HOME 需要同样的软链，否则 worker 找不到模板。
	if _, err := os.Stat("/opt/nuclei-templates"); err == nil {
		link := filepath.Join(home, "nuclei-templates")
		if _, lerr := os.Lstat(link); os.IsNotExist(lerr) {
			_ = os.Symlink("/opt/nuclei-templates", link)
		}
	}
}
