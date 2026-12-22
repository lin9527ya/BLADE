package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/lin9527ya/blade/agent"
	"github.com/lin9527ya/blade/intel"
)

// P21 情报源的两个小接口：测试连接（设置页按钮）与台账（用量/排障）。

// testIntelSource 用当前设置打一次 provider 的 Info：验证 key 与端点是否可用，
// 并回显账号信息与剩余额度。**不回显 key 本身**。
func (s *Server) testIntelSource(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Provider  string `json:"provider"`
		AccountID string `json:"account_id"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	name := strings.ToLower(strings.TrimSpace(req.Provider))
	if name == "" {
		name = intel.DefaultProvider
	}
	if _, err := intel.New(name, intel.Config{}); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	accounts := s.intelAccountsFor(name)
	if id := strings.TrimSpace(req.AccountID); id != "" {
		filtered := accounts[:0]
		for _, a := range accounts {
			if a.ID == id {
				filtered = append(filtered, a)
			}
		}
		accounts = filtered
		if len(accounts) == 0 {
			writeErr(w, 404, "指定的情报源账号不存在或未启用")
			return
		}
	}
	if len(accounts) == 0 {
		writeErr(w, 400, "还没配 API Key：先填入 key 再测试")
		return
	}
	type accountProbe struct {
		AccountID string         `json:"account_id"`
		Name      string         `json:"name,omitempty"`
		BaseURL   string         `json:"base_url,omitempty"`
		Email     string         `json:"email,omitempty"`
		OK        bool           `json:"ok"`
		Error     string         `json:"error,omitempty"`
		Info      map[string]any `json:"info,omitempty"`
	}
	results := make([]accountProbe, 0, len(accounts))
	allOK := true
	for _, acct := range accounts {
		res := accountProbe{AccountID: acct.ID, Name: acct.Name, BaseURL: acct.BaseURL, Email: acct.Email}
		cfg := s.intelConfigForAccount(acct)
		prov, err := intel.New(name, cfg)
		if err != nil {
			res.Error = err.Error()
		} else {
			ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
			info, ierr := prov.Info(ctx)
			cancel()
			if ierr != nil {
				res.Error = ierr.Error()
			} else {
				res.OK = true
				res.Info = info
				if res.Email == "" {
					if em, ok := info["email"].(string); ok {
						res.Email = em
					}
				}
			}
		}
		if !res.OK {
			allOK = false
		}
		results = append(results, res)
	}
	used, quota := s.intelUsageToday(r.Context())
	resp := map[string]any{
		"ok":          allOK,
		"results":     results,
		"used_today":  used,
		"daily_quota": quota,
	}
	if len(results) == 1 {
		// 兼容旧接口：单账号时保留顶层 ok/info/error 字段（验收与旧前端都依赖它）。
		resp["ok"] = results[0].OK
		resp["account_id"] = results[0].AccountID
		if results[0].OK {
			resp["info"] = results[0].Info
		} else {
			resp["error"] = results[0].Error
		}
	}
	writeJSON(w, 200, resp)
}

// searchIntelAssets 是资产页「FOFA 搜索」的后端：与 agent 的 intel_search 工具
// **同一条执行路径**（同配额、同台账、同落盘），只是回执是结构化 JSON。
// 无任务上下文（人手工查）时结果落 <数据目录>/intel/。
//
// 状态码分两类：改配置就能解决的（没配 key / 配额用尽 / 表达式为空 / 未知源）→ 400；
// 上游失败、应答解析失败 → 502（可重试）。混成一个码会让前端无法给出正确的下一步。
func (s *Server) searchIntelAssets(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Provider string   `json:"provider"`
		Expr     string   `json:"expr"`
		Limit    int      `json:"limit"`
		Fields   []string `json:"fields"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	res, spool, used, quota, note, err := s.intelSearch(r.Context(), agent.RunInfo{}, intelSearchRequest{
		Provider: req.Provider, Expr: req.Expr, Limit: req.Limit, Fields: req.Fields,
	})
	if err != nil {
		var ue intelUserError
		if errors.As(err, &ue) {
			writeErr(w, http.StatusBadRequest, err.Error()+note)
			return
		}
		writeErr(w, http.StatusBadGateway, err.Error()+note)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"provider":    res.Provider,
		"expr":        res.Expr,
		"fields":      res.Fields,
		"total":       res.Total,
		"returned":    len(res.Assets),
		"assets":      res.Assets,
		"spool":       spool,
		"used_today":  used + 1,
		"daily_quota": quota,
		"note":        note,
	})
}

// listIntelQueries 返回最近的查询台账（设置页展示"今日用量"与排障用）。
func (s *Server) listIntelQueries(w http.ResponseWriter, r *http.Request) {
	rows, err := s.m.pg.ListIntelQueries(r.Context(), 50)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	used, quota := s.intelUsageToday(r.Context())
	writeJSON(w, 200, map[string]any{"queries": rows, "used_today": used, "daily_quota": quota})
}
