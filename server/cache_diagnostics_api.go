package server

import (
	"github.com/lin9527ya/blade/db"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/lin9527ya/blade/agent"
)

func (s *Server) getCacheDiagnostics(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	task := strings.TrimSpace(q.Get("task"))
	if task != "" {
		n, err := strconv.ParseInt(task, 10, 64)
		if err != nil || n <= 0 {
			writeErr(w, 400, "任务 ID 无效")
			return
		}
		task = strconv.FormatInt(n, 10)
	}
	worker := q.Get("worker")
	if worker != "" && worker != "planner" && worker != "worker" && worker != "goals" && worker != "mainagent" {
		writeErr(w, 400, "角色无效")
		return
	}
	cache := q.Get("cache")
	if cache != "" && cache != "zero" && cache != "low" {
		writeErr(w, 400, "缓存筛选无效")
		return
	}
	before := int64(0)
	if raw := q.Get("before"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < 0 {
			writeErr(w, 400, "游标无效")
			return
		}
		before = n
	}
	session := q.Get("session")
	if len(session) > 256 {
		writeErr(w, 400, "会话 ID 过长")
		return
	}
	surfaces := []db.RequestSurfaceSummary{}
	var err error
	if task != "" {
		surfaces, err = s.m.PG().RequestSurfaceSummary(task)
		if err != nil {
			writeErr(w, 503, "请求结构归因读取失败，请查看服务端日志")
			return
		}
	}
	rows, err := s.m.PG().UsageDiagnostics(r.Context(), task, worker, cache, session, before, 100)
	if err != nil {
		writeErr(w, 503, "调用计量读取失败，请查看服务端日志")
		return
	}
	economics, err := s.m.PG().CacheEconomics(r.Context(), task, 24)
	if err != nil {
		writeErr(w, 503, "缓存成本归因读取失败，请查看服务端日志")
		return
	}
	next := int64(0)
	if len(rows) == 100 {
		next = rows[len(rows)-1].ID
	}
	writeJSON(w, 200, map[string]any{
		"state":        agent.CacheTraceState(),
		"requests":     agent.CacheDiagnosticSnapshot(task, session, 100),
		"calls":        rows,
		"surfaces":     surfaces,
		"economics":    economics,
		"prefix_guard": agent.DefaultPrefixGuard().Snapshot(),
		"prefix_pacer": agent.DefaultPrefixPacer().Snapshot(),
		"next_before":  next,
		"window_hours": 24,
	})
}

func (s *Server) probeCacheStickiness(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ProfileID string `json:"profile_id"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if err := decode(r, &body); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
	}
	var (
		cfg         agent.Config
		profileID   string
		profileName string
	)
	pidStr := strings.TrimSpace(body.ProfileID)
	if pidStr != "" {
		pg := s.pg(w)
		if pg == nil {
			return
		}
		pid, err := strconv.ParseInt(pidStr, 10, 64)
		if err != nil || pid <= 0 {
			writeErr(w, 400, "Profile ID 无效")
			return
		}
		prof, err := pg.ProfileByID(pid)
		if err != nil || prof == nil {
			writeErr(w, 404, "未找到指定的 LLM 配置")
			return
		}
		cfg = s.profileToAgentConfig(prof)
		profileID = strconv.FormatInt(prof.ID, 10)
		profileName = prof.Name
	} else {
		if pg := s.m.PG(); pg != nil {
			if prof, err := pg.ActiveProfile(); err == nil && prof != nil {
				cfg = s.profileToAgentConfig(prof)
				profileID = strconv.FormatInt(prof.ID, 10)
				profileName = prof.Name
			}
		}
		if cfg.APIKey == "" {
			s.llm.mu.Lock()
			cfg = s.llm.cfg
			s.llm.mu.Unlock()
		}
	}
	if strings.TrimSpace(cfg.APIKey) == "" {
		writeErr(w, 400, "未找到可用的 LLM 配置或 API Key")
		return
	}
	res, err := agent.ProbeCacheStickiness(r.Context(), cfg)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	res.ProfileID = profileID
	res.ProfileName = profileName
	writeJSON(w, 200, res)
}

func (s *Server) setCacheDiagnostics(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled *bool `json:"enabled"`
		Seconds int   `json:"seconds"`
		Clear   bool  `json:"clear"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if body.Enabled != nil {
		if !*body.Enabled && agent.CacheTraceState().Environment {
			writeErr(w, 409, "诊断由环境变量启用，需调整环境并重启后关闭")
			return
		}
		if *body.Enabled {
			if body.Seconds == 0 {
				body.Seconds = 600
			}
			if body.Seconds < 30 || body.Seconds > 1800 {
				writeErr(w, 400, "诊断窗口应为 30–1800 秒")
				return
			}
			agent.SetCacheTraceWindow(time.Duration(body.Seconds) * time.Second)
		} else {
			agent.SetCacheTraceWindow(0)
		}
	}
	if body.Clear {
		agent.ClearCacheDiagnostics()
	}
	writeJSON(w, 200, agent.CacheTraceState())
}
