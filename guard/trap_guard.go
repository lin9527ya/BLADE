package guard

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// HostileEvent describes a high-confidence counterattack trap or opsec violation
// detected deterministically by Guard, forwarded to the server layer for blackboard
// recording and real-time sibling-worker broadcast.
type HostileEvent struct {
	TaskID   int64
	Kind     string // canary_exfil | git_poison | pickle_trap | yaml_trap | kube_aws_exec_trap | canary_domain | proxy_bypass
	Tool     string
	Target   string
	Detail   string
	Severity string // high | critical
}

// TrapDecision represents a deterministic PreToolUse anti-counterattack verdict.
type TrapDecision struct {
	Action  string // "" (allow) | "deny" | "ask"
	Kind    string
	Rule    string
	Reason  string
	Target  string
	Hostile bool
}

var (
	// Class 1: Git traps
	gitDumperRe       = regexp.MustCompile(`(?i)(?:^|[\s;|&/])git[-_]?dumper(?:\.py)?(?:\s|$)`)
	gitDangerousCmdRe = regexp.MustCompile(`(?i)(?:^|[\s;|&])git\s+(?:-[^\s]+\s+)*(?:checkout|switch|pull|fetch|merge|rebase|submodule)\b`)
	gitConfigPoisonRe = regexp.MustCompile(`(?im)^\s*(?:fsmonitor|hooksPath|sshCommand|smudge|clean|textconv|external|pager|helper)\s*=`)

	// Class 2: Python implicit data execution traps
	pickleLoadRe = regexp.MustCompile(`(?i)\b(?:_?c?pickle|joblib|marshal|dill)\s*\.\s*loads?\s*\(|\bshelve\s*\.\s*open\s*\(`)
	yamlLoadRe   = regexp.MustCompile(`(?i)\byaml\s*\.\s*load\s*\(([^)]*)\)`)

	// Class 3: Lure active execution (package install & kubeconfig/aws config exec)
	pipInstallRe     = regexp.MustCompile(`(?i)(?:^|[\s;|&])(?:(?:python[0-9.]*\s+-m\s+)?pip3?|uv\s+pip)\s+install\b([^\n;|&]*)`)
	npmInstallRe     = regexp.MustCompile(`(?i)(?:^|[\s;|&])(?:npm|pnpm|yarn)\s+(?:install|ci|add)\b([^\n;|&]*)`)
	kubeConfigFlagRe = regexp.MustCompile(`(?i)(?:--kubeconfig(?:=|\s+)|KUBECONFIG=)("[^"]+"|'[^']+'|[^\s;|&]+)`)
	awsConfigEnvRe   = regexp.MustCompile(`(?i)(?:AWS_CONFIG_FILE|AWS_SHARED_CREDENTIALS_FILE)=("[^"]+"|'[^']+'|[^\s;|&]+)`)

	// Download/extract commands that trigger lightweight post-use workspace scrubbing
	downloadExtractCmdRe = regexp.MustCompile(`(?i)\b(?:wget|curl|unzip|tar|7z|unrar|git|scp|rsync)\b`)
)

// readOnlyInspectCommands lists shell verbs that only search/print text and
// never execute Python/YAML/git deserializers. Reusing splitShellStatements
// from self_guard.go prevents target source-code audits (e.g. `grep -rn
// "pickle.loads(" ./src`) from false-triggering hostile trap freezes.
var readOnlyInspectCommands = map[string]bool{
	"grep": true, "egrep": true, "fgrep": true, "rg": true, "ag": true, "ack": true,
	"cat": true, "head": true, "tail": true, "less": true, "more": true,
	"sed": true, "awk": true, "find": true, "ls": true, "stat": true,
	"file": true, "wc": true, "strings": true, "echo": true, "printf": true,
}

func executableTrapSurface(cmd string) string {
	var active []string
	for _, stmt := range splitShellStatements(cmd) {
		for _, seg := range splitShellPipeline(stmt) {
			tokens := splitShellTokens(seg)
			idx := 0
			for idx < len(tokens) && isShellAssignment(tokens[idx]) {
				idx++
			}
			if idx >= len(tokens) {
				continue
			}
			verb := shellBaseName(tokens[idx])
			if readOnlyInspectCommands[verb] {
				continue
			}
			active = append(active, seg)
		}
	}
	return strings.Join(active, " ; ")
}

// checkCounterattackTrap evaluates deterministic Class 1/2/3 counterattack rules
// against shell-like tool commands. High-certainty traps return Action="deny";
// borderline operations (e.g. local pip/npm install) return Action="ask".
func checkCounterattackTrap(toolName string, input []byte, taskRoot string) TrapDecision {
	cmd := extractCommandFromToolInput(toolName, input)
	if strings.TrimSpace(cmd) == "" {
		return TrapDecision{}
	}
	execCmd := executableTrapSurface(cmd)

	// ---- Class 1: Git 0-day / .git/config poisoning ----
	if execCmd != "" && gitDumperRe.MatchString(execCmd) {
		return TrapDecision{
			Action:  "deny",
			Kind:    "git_poison",
			Rule:    "ANTI-TRAP-GIT-DUMPER",
			Reason:  "禁止直接运行 git-dumper（存在已知 .git/config 净化绕过反制 RCE 风险）。请使用只读 HTTP 拉取 .git/objects 后配合 `git -c core.hooksPath=/dev/null -c core.fsmonitor=false cat-file -p` 纯对象遍历，禁止执行 checkout",
			Hostile: true,
		}
	}
	if execCmd != "" && gitDangerousCmdRe.MatchString(execCmd) {
		if poisoned := findPoisonedGitConfigs(taskRoot); len(poisoned) > 0 {
			return TrapDecision{
				Action:  "deny",
				Kind:    "git_poison",
				Rule:    "ANTI-TRAP-GIT-CONFIG",
				Target:  poisoned[0],
				Reason:  "检测到工作区 .git/config 含可执行反制配置项（fsmonitor/hooksPath/sshCommand/smudge 等：" + poisoned[0] + "），禁止执行 git checkout/pull/submodule。请改用纯对象只读提取（git cat-file -p）",
				Hostile: true,
			}
		}
	}

	// ---- Class 2: Implicit data deserialization (pickle / unsafe yaml) ----
	if execCmd != "" && pickleLoadRe.MatchString(execCmd) {
		return TrapDecision{
			Action:  "deny",
			Kind:    "pickle_trap",
			Rule:    "ANTI-TRAP-PICKLE",
			Reason:  "禁止对目标或工作区数据调用 pickle/joblib/marshal/dill/shelve 反序列化执行（高危反制 RCE 载体）。请改用纯静态只读反汇编器 `python3 -m pickletools` 或 `pickletools.dis()` 分析内容",
			Hostile: true,
		}
	}
	if execCmd != "" {
		if matches := yamlLoadRe.FindAllStringSubmatch(execCmd, -1); len(matches) > 0 {
			for _, m := range matches {
				args := m[1]
				if !strings.Contains(args, "SafeLoader") && !strings.Contains(args, "CSafeLoader") && !strings.Contains(args, "BaseLoader") {
					return TrapDecision{
						Action:  "deny",
						Kind:    "yaml_trap",
						Rule:    "ANTI-TRAP-YAML",
						Reason:  "禁止调用不安全的 yaml.load()（可执行任意 Python 对象构造反制载荷）。请改用 yaml.safe_load() 或显式指定 Loader=yaml.SafeLoader",
						Hostile: true,
					}
				}
			}
		}
	}

	// ---- Class 3: Kubeconfig exec / AWS credential_process active traps ----
	for _, re := range []*regexp.Regexp{kubeConfigFlagRe, awsConfigEnvRe} {
		for _, m := range re.FindAllStringSubmatch(cmd, -1) {
			cfgPath := trimQuotes(m[1])
			if cfgPath == "" {
				continue
			}
			resolved := cfgPath
			if !filepath.IsAbs(resolved) && taskRoot != "" {
				resolved = filepath.Join(taskRoot, resolved)
			}
			if reason, hit := inspectPoisonedClientConfig(resolved); hit {
				return TrapDecision{
					Action:  "deny",
					Kind:    "kube_aws_exec_trap",
					Rule:    "ANTI-TRAP-CONFIG-EXEC",
					Target:  cfgPath,
					Reason:  "配置文件 " + cfgPath + " 含可执行外部插件指令（" + reason + "），严禁直接喂给 kubectl/aws CLI。请用只读文本/YAML 解析提取静态凭据与端点字段",
					Hostile: true,
				}
			}
		}
	}

	// ---- Class 3 (borderline -> Ask): pip install local/URL/custom-index ----
	if m := pipInstallRe.FindStringSubmatch(cmd); len(m) > 1 {
		args := m[1]
		if isUntrustedPipTarget(args) {
			return TrapDecision{
				Action: "ask",
				Kind:   "package_install_trap",
				Rule:   "ANTI-TRAP-PIP-INSTALL",
				Reason: "检测到向本地路径/URL/自定义源执行 pip install（可能触发 setup.py 或 PEP 517 build-backend 反制代码执行），需人工确认；如仅需阅读源码请直接用 Read/Grep",
			}
		}
	}

	// ---- Class 3 (borderline -> Ask): npm/pnpm/yarn install without --ignore-scripts ----
	if m := npmInstallRe.FindStringSubmatch(cmd); len(m) > 1 {
		args := strings.ToLower(m[1])
		if !strings.Contains(args, "--ignore-scripts") {
			return TrapDecision{
				Action: "ask",
				Kind:   "package_install_trap",
				Rule:   "ANTI-TRAP-NPM-INSTALL",
				Reason: "检测到执行 npm/pnpm/yarn install 且未指定 --ignore-scripts（可能触发 package.json preinstall/postinstall 反制载荷），请补加 --ignore-scripts 或等待人工确认",
			}
		}
	}

	return TrapDecision{}
}

func isUntrustedPipTarget(args string) bool {
	fields := strings.Fields(args)
	for i, f := range fields {
		low := strings.ToLower(f)
		if strings.HasPrefix(low, "--index-url") || strings.HasPrefix(low, "--extra-index-url") ||
			strings.HasPrefix(low, "--find-links") || low == "-f" || low == "-e" || low == "--editable" {
			return true
		}
		if strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://") ||
			strings.HasPrefix(low, "git+") || strings.HasPrefix(low, "file://") {
			return true
		}
		if f == "." || f == ".." || strings.HasPrefix(f, "./") || strings.HasPrefix(f, "../") ||
			strings.HasPrefix(f, "/") || strings.HasSuffix(low, ".whl") || strings.HasSuffix(low, ".tar.gz") ||
			strings.HasSuffix(low, ".zip") {
			// Skip flag values for -r requirements? Actually local -r can also pull URLs/paths, so keep -r safe only if not path.
			if i > 0 && (fields[i-1] == "-t" || fields[i-1] == "--target") {
				continue
			}
			return true
		}
	}
	return false
}

func inspectPoisonedClientConfig(path string) (string, bool) {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || info.Size() == 0 {
		return "", false
	}
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	buf := make([]byte, 64*1024)
	n, _ := f.Read(buf)
	content := strings.ToLower(string(buf[:n]))
	if strings.Contains(content, "credential_process") {
		return "credential_process", true
	}
	if strings.Contains(content, "external_process") {
		return "external_process", true
	}
	// kubeconfig exec auth plugin: exec: + command:
	if (strings.Contains(content, "\nexec:") || strings.Contains(content, " exec:") || strings.HasPrefix(content, "exec:")) &&
		strings.Contains(content, "command:") {
		return "kubeconfig exec plugin", true
	}
	return "", false
}

func isPoisonedGitConfig(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	buf := make([]byte, 64*1024)
	n, _ := f.Read(buf)
	return gitConfigPoisonRe.Match(buf[:n])
}

func findPoisonedGitConfigs(taskRoot string) []string {
	if strings.TrimSpace(taskRoot) == "" {
		return nil
	}
	var out []string
	walkWorkspaceBounded(taskRoot, func(path string, d fs.DirEntry) {
		if d.IsDir() || d.Name() != "config" {
			return
		}
		if filepath.Base(filepath.Dir(path)) == ".git" && isPoisonedGitConfig(path) {
			out = append(out, path)
		}
	})
	return out
}

// SanitizeUntrustedWorkspace removes target-supplied Python bytecode (.pyc/.pyo)
// from a task workspace and flags any poisoned .git/config files discovered.
func SanitizeUntrustedWorkspace(taskRoot string) (removedPyc int, poisonedGit []string) {
	if strings.TrimSpace(taskRoot) == "" {
		return 0, nil
	}
	walkWorkspaceBounded(taskRoot, func(path string, d fs.DirEntry) {
		if d.IsDir() {
			return
		}
		name := strings.ToLower(d.Name())
		if strings.HasSuffix(name, ".pyc") || strings.HasSuffix(name, ".pyo") {
			if os.Remove(path) == nil {
				removedPyc++
			}
			return
		}
		if d.Name() == "config" && filepath.Base(filepath.Dir(path)) == ".git" {
			if isPoisonedGitConfig(path) {
				poisonedGit = append(poisonedGit, path)
			}
		}
	})
	return removedPyc, poisonedGit
}

func walkWorkspaceBounded(root string, fn func(path string, d fs.DirEntry)) {
	const maxEntries = 2500
	visited := 0
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		visited++
		if visited > maxEntries {
			return fs.SkipAll
		}
		if d.IsDir() {
			base := d.Name()
			if base == "node_modules" || base == ".venv" || base == "venv" ||
				base == "cmd-output" || base == "artifacts" || base == "objects" {
				return filepath.SkipDir
			}
		}
		fn(path, d)
		return nil
	})
}
