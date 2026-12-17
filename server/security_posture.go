package server

// securityPosture returns non-secret runtime hardening flags for the settings UI.
// It never includes key material or DSN values.
func (s *Server) securityPosture() map[string]any {
	out := map[string]any{
		"agent_user_isolation": map[string]any{"enabled": agentIso.enabled, "user": agentIso.user},
		"file_guard":           map[string]any{"installed": fileGuard.installed, "roots": len(fileGuard.roots)},
		"env_scrub_enabled":    agentEnvGuardInstalled,
		"model_platform_admin": false,
		"runtime_sandbox":      CheckRuntimeSandboxPosture(),
		"agent_exec_sandbox":   VerifyAgentSandbox(),
	}
	if s != nil && s.m != nil && s.m.interceptor != nil {
		out["scope_mode"] = s.m.interceptor.ScopeMode()
	}
	return out
}
