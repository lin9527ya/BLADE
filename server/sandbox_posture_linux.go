//go:build linux

package server

import (
	"bufio"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

// SandboxPosture is the measured runtime sandbox state (never inferred from
// configuration alone). Checked=false means isolation is disabled/unavailable.
type SandboxPosture struct {
	Checked    bool     `json:"checked"`
	OK         bool     `json:"ok"`
	UID        int      `json:"uid,omitempty"`
	CapEff     string   `json:"cap_eff,omitempty"`
	CapPrm     string   `json:"cap_prm,omitempty"`
	CapAmb     string   `json:"cap_amb,omitempty"`
	NoNewPrivs int      `json:"no_new_privs"`
	Seccomp    int      `json:"seccomp"`
	Issues     []string `json:"issues,omitempty"`
}

func parseProcStatus(text string) SandboxPosture {
	var p SandboxPosture
	sc := bufio.NewScanner(strings.NewReader(text))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		switch k {
		case "CapEff":
			p.CapEff = v
		case "CapPrm":
			p.CapPrm = v
		case "CapAmb":
			p.CapAmb = v
		case "NoNewPrivs":
			p.NoNewPrivs, _ = strconv.Atoi(v)
		case "Seccomp":
			p.Seccomp, _ = strconv.Atoi(v)
		}
	}
	return p
}

// CheckRuntimeSandboxPosture reads the current process status. It is reported
// via security posture; control plane may intentionally hold root caps for
// setuid/ownership work, so this is informational unless require mode checks
// worker child posture below.
func CheckRuntimeSandboxPosture() SandboxPosture {
	raw, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return SandboxPosture{Checked: false, Issues: []string{"无法读取 /proc/self/status: " + err.Error()}}
	}
	p := parseProcStatus(string(raw))
	p.Checked = true
	p.UID = os.Geteuid()
	// For the control-plane process, verdict is whether no_new_privs and a
	// seccomp filter are active. Capability sets are reported for audit.
	if p.NoNewPrivs != 1 {
		p.Issues = append(p.Issues, "NoNewPrivs 未启用（期望 1）")
	}
	if p.Seccomp != 2 {
		p.Issues = append(p.Issues, "Seccomp 未处于 filter 模式（期望 2）")
	}
	p.OK = len(p.Issues) == 0
	return p
}

var childPostureCache struct {
	sync.Once
	p SandboxPosture
}

// VerifyAgentSandbox probes an actual worker child (same hardenAgentCmd hook as
// Bash/run_execution) and reads its /proc/self/status. Fail-closed when
// BLADE_REQUIRE_SANDBOX_HARDENING=1 and capabilities/no-new-privs/seccomp do
// not meet the sandbox contract.
func VerifyAgentSandbox() SandboxPosture {
	childPostureCache.Once.Do(func() {
		p := SandboxPosture{Checked: true}
		p.UID = int(agentIso.uid)
		if !agentIso.enabled {
			p.Issues = append(p.Issues, "agent 用户降权未启用（BLADE_AGENT_USER 未设置）")
			childPostureCache.p = p
			return
		}
		if os.Geteuid() != 0 {
			p.Issues = append(p.Issues, "非 root 启动，无法验证降权子进程")
			childPostureCache.p = p
			return
		}
		cmd := exec.Command("/bin/sh", "-c", "grep -E '^(CapEff|CapPrm|CapAmb|NoNewPrivs|Seccomp):' /proc/self/status")
		startDetached(cmd)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		hardenAgentCmd(cmd)
		out, err := cmd.Output()
		if err != nil {
			p.Issues = append(p.Issues, "worker 沙箱探针执行失败: "+err.Error())
			childPostureCache.p = p
			return
		}
		measured := parseProcStatus(string(out))
		p.CapEff, p.CapPrm, p.CapAmb = measured.CapEff, measured.CapPrm, measured.CapAmb
		p.NoNewPrivs, p.Seccomp = measured.NoNewPrivs, measured.Seccomp
		zero := func(v string) bool {
			v = strings.TrimLeft(strings.ToLower(strings.TrimSpace(v)), "0")
			return v == ""
		}
		if !zero(p.CapEff) || !zero(p.CapPrm) || !zero(p.CapAmb) {
			p.Issues = append(p.Issues, "worker 子进程仍持有 capabilities（CapEff/CapPrm/CapAmb 非零）")
		}
		if p.NoNewPrivs != 1 {
			p.Issues = append(p.Issues, "worker 子进程 NoNewPrivs 未启用（期望 1）")
		}
		if p.Seccomp != 2 {
			p.Issues = append(p.Issues, "worker 子进程 Seccomp 未处于 filter 模式（期望 2）")
		}
		p.OK = len(p.Issues) == 0
		childPostureCache.p = p
	})
	return childPostureCache.p
}
