//go:build !linux

package server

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

func CheckRuntimeSandboxPosture() SandboxPosture {
	return SandboxPosture{Checked: false, Issues: []string{"当前平台不支持 /proc/self/status 沙箱校验"}}
}

func VerifyAgentSandbox() SandboxPosture {
	return SandboxPosture{Checked: false, Issues: []string{"当前平台不支持 worker 沙箱运行态校验"}}
}
