package server

import (
	"fmt"
	"strconv"
	"strings"
)

// compactorLLMProfileID returns the optional independent LLM profile used for
// context/cold-node summaries. 0 = follow the task chain / role binding.
func (s *Server) compactorLLMProfileID() int64 {
	if s == nil || s.m == nil || s.m.pg == nil {
		return 0
	}
	raw, ok, err := s.m.pg.GetSetting(settingCompactorLLMProfile)
	if err != nil || !ok {
		return 0
	}
	id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || id <= 0 {
		return 0
	}
	return id
}

// credentialPlaintextEnabled controls whether credential node DTOs and the loot
// ledger carry the secret. Default on (the operator explicitly asked for
// plaintext fidelity so credentials can be inspected and verified by hand);
// turning it off restores fingerprint-only views plus the audited reveal API.
func (s *Server) credentialPlaintextEnabled() bool {
	if s == nil || s.m == nil || s.m.pg == nil {
		return false
	}
	return s.m.pg.GetBool(settingCredentialPlaintext, true)
}

// attackChainContinuationEnabled controls the non-blocking planner hint emitted
// after a new high/critical finding (default on). It never creates intents or
// gates completion; the planner still decides the next hop.
func (s *Server) attackChainContinuationEnabled() bool {
	if s == nil || s.m == nil || s.m.pg == nil {
		return false
	}
	return s.m.pg.GetBool(settingAttackChainContinuation, true)
}

// emptyReportPatrolEnabled controls the optional reporter patrol for confirmed
// findings whose detailed report is still empty (default off: it spends LLM tokens).
func (s *Server) emptyReportPatrolEnabled() bool {
	if s == nil || s.m == nil || s.m.pg == nil {
		return false
	}
	return s.m.pg.GetBool(settingEmptyReportPatrol, false)
}

// observerProjectorLLMEnabled controls the optional fast-model async projector
// that distills zero-yield terminal intents using compactor_llm_profile_id.
// Default off: the 0-token deterministic observer always runs.
func (s *Server) observerProjectorLLMEnabled() bool {
	if s == nil || s.m == nil || s.m.pg == nil {
		return false
	}
	return s.m.pg.GetBool(settingObserverProjectorLLM, false)
}

// retestTriadBlockEnabled reports whether missing baseline/proof/control
// triad evidence blocks saving a reproduced/fixed retest verdict.
// Default false ("warn" mode): saves with triad_status="partial_warn" and warns.
func (s *Server) retestTriadBlockEnabled() bool {
	if s == nil || s.m == nil || s.m.pg == nil {
		return false
	}
	raw, ok, err := s.m.pg.GetSetting(settingRetestTriadGateMode)
	if err != nil || !ok {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(raw), "block")
}

// validateCompactorProfile rejects a stale/invalid profile id before it is
// persisted; clearing the setting is always allowed.
func (s *Server) validateCompactorProfile(id int64) error {
	if id <= 0 || s == nil || s.m == nil || s.m.pg == nil {
		return nil
	}
	p, err := s.m.pg.ProfileByID(id)
	if err != nil {
		return err
	}
	if p == nil {
		return fmt.Errorf("压缩器 LLM 配置不存在")
	}
	if strings.TrimSpace(p.APIKey) == "" {
		return fmt.Errorf("压缩器 LLM 配置未设置 API Key")
	}
	return nil
}
