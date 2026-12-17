package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/lin9527ya/blade/agent"
	"github.com/lin9527ya/blade/db"
)

type fakeFofaAccountServer struct {
	srv   *httptest.Server
	mu    sync.Mutex
	keys  []string
	total int
	fail  atomic.Bool
}

func newFakeFofaAccountServer(t *testing.T, total int) *fakeFofaAccountServer {
	t.Helper()
	f := &fakeFofaAccountServer{total: total}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.URL.Query().Get("key")
		f.mu.Lock()
		f.keys = append(f.keys, key)
		f.mu.Unlock()
		switch r.URL.Path {
		case "/api/v1/search/all":
			if f.fail.Load() {
				_, _ = w.Write([]byte(`{"error":true,"errmsg":"Invalid key"}`))
				return
			}
			_, _ = fmt.Fprintf(w, `{"error":false,"size":%d,"page":1,"results":[["https://t%d.example.com","1.2.3.%d","443","https","example.com","t%d","nginx"]]}`, f.total, total, total, total)
		case "/api/v1/info/my":
			if f.fail.Load() {
				_, _ = w.Write([]byte(`{"error":true,"errmsg":"Invalid key"}`))
				return
			}
			_, _ = fmt.Fprintf(w, `{"error":false,"email":"acct-%d@example.com","remain_free_point":%d}`, total, total)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeFofaAccountServer) keysSeen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := append([]string(nil), f.keys...)
	return out
}

func (f *fakeFofaAccountServer) resetKeys() {
	f.mu.Lock()
	f.keys = nil
	f.mu.Unlock()
}

func saveSettingsForTest(t *testing.T, pg *db.DB, keys ...string) {
	t.Helper()
	type saved struct {
		v  string
		ok bool
	}
	old := map[string]saved{}
	for _, k := range keys {
		v, ok, _ := pg.GetSetting(k)
		old[k] = saved{v, ok}
	}
	t.Cleanup(func() {
		for k, s := range old {
			if s.ok {
				_ = pg.SetSetting(k, s.v)
			} else {
				_, _ = pg.Exec(`DELETE FROM settings WHERE key=$1`, k)
			}
		}
	})
}

func TestFofaMultiAccountSettingsRotationAndFailover(t *testing.T) {
	s, _, request := trafficEvidenceServer(t)
	pg := s.m.pg
	saveSettingsForTest(t, pg, settingIntelAccounts, settingIntelKey, settingIntelEmail, settingIntelBaseURL, settingIntelProxy, settingIntelDailyQuota)

	a := newFakeFofaAccountServer(t, 11)
	b := newFakeFofaAccountServer(t, 22)

	// 校验：新账号缺 key、非法端点都应 400。
	badBodies := []string{
		`{"fofa_accounts":[{"id":"new","name":"no-key","base_url":` + fmt.Sprintf("%q", a.srv.URL) + `}]}`,
		`{"fofa_accounts":[{"name":"bad-url","key":"k","base_url":"ftp://bad"}]}`,
	}
	for _, body := range badBodies {
		rec := request(http.MethodPut, "/api/settings", body)
		if rec.Code != 400 {
			t.Fatalf("invalid accounts should 400: %s -> %d %s", body, rec.Code, rec.Body.String())
		}
	}

	accountsBody := fmt.Sprintf(`{"fofa_accounts":[
		{"id":"a","name":"主账号","key":"key-a","base_url":%q,"enabled":true},
		{"id":"b","name":"备用","key":"key-b","email":"b@example.com","base_url":%q,"proxy":""}
	],"intel_daily_quota":0}`, a.srv.URL, b.srv.URL)
	rec := request(http.MethodPut, "/api/settings", accountsBody)
	if rec.Code != 200 {
		t.Fatalf("save accounts: %d %s", rec.Code, rec.Body.String())
	}

	// GET 回显脱敏：有账号列表、key_set=true，但绝不含明文 key。
	rec = request(http.MethodGet, "/api/settings", "")
	if rec.Code != 200 {
		t.Fatalf("get settings: %d", rec.Code)
	}
	body := rec.Body.String()
	for _, leak := range []string{"key-a", "key-b"} {
		if strings.Contains(body, leak) {
			t.Fatalf("settings leaked key %q: %s", leak, body)
		}
	}
	var payload struct {
		FofaKeySet   bool              `json:"fofa_key_set"`
		FofaAccounts []fofaAccountView `json:"fofa_accounts"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if !payload.FofaKeySet || len(payload.FofaAccounts) != 2 {
		t.Fatalf("accounts not echoed/sanitized: %+v", payload)
	}
	for _, acc := range payload.FofaAccounts {
		if !acc.KeySet || !acc.Enabled {
			t.Fatalf("account view wrong: %+v", acc)
		}
	}

	// 轮询：两次调用依次使用 A、B，再回到 A、B（按总命中数区分）。
	search := func() int {
		t.Helper()
		res, _, _, _, _, err := s.intelSearch(context.Background(), agent.RunInfo{}, intelSearchRequest{
			Provider: "fofa", Expr: `domain="example.com"`, Limit: 1,
		})
		if err != nil {
			t.Fatalf("intelSearch: %v", err)
		}
		return res.Total
	}
	gotTotals := []int{search(), search(), search(), search()}
	wantTotals := []int{11, 22, 11, 22}
	for i := range wantTotals {
		if gotTotals[i] != wantTotals[i] {
			t.Fatalf("rotation order = %v, want %v", gotTotals, wantTotals)
		}
	}
	if keys := a.keysSeen(); len(keys) != 2 || keys[0] != "key-a" || keys[1] != "key-a" {
		t.Fatalf("account A keys = %v", keys)
	}
	if keys := b.keysSeen(); len(keys) != 2 || keys[0] != "key-b" || keys[1] != "key-b" {
		t.Fatalf("account B keys = %v", keys)
	}

	// 保存时同 id 留空 key = 沿用旧 key；不丢失已配置状态。
	updateBody := fmt.Sprintf(`{"fofa_accounts":[
		{"id":"a","name":"主账号改名","key":"","base_url":%q,"enabled":true},
		{"id":"b","name":"备用","key":"","email":"b@example.com","base_url":%q}
	],"intel_daily_quota":0}`, a.srv.URL, b.srv.URL)
	if rec := request(http.MethodPut, "/api/settings", updateBody); rec.Code != 200 {
		t.Fatalf("update with blank keys: %d %s", rec.Code, rec.Body.String())
	}
	// 保存会重置轮询游标；仍应成功使用旧 key。
	if got := search(); got != 11 {
		t.Fatalf("blank key should preserve stored key, got total=%d", got)
	}

	// 失败转移：A 失效（key/额度类错误）时自动切到 B 成功。
	a.resetKeys()
	b.resetKeys()
	a.fail.Store(true)
	rec = request(http.MethodPut, "/api/settings", accountsBody)
	if rec.Code != 200 {
		t.Fatalf("reset accounts: %d %s", rec.Code, rec.Body.String())
	}
	if got := search(); got != 22 {
		t.Fatalf("failover should return B result (22), got %d", got)
	}
	if ak, bk := a.keysSeen(), b.keysSeen(); len(ak) != 1 || len(bk) != 1 {
		t.Fatalf("failover attempts wrong: A=%v B=%v", ak, bk)
	}
	a.fail.Store(false)

	// 测试连接：多账号返回每个账号的结果。
	rec = request(http.MethodPost, "/api/settings/intel/test", `{"provider":"fofa"}`)
	if rec.Code != 200 {
		t.Fatalf("test intel: %d %s", rec.Code, rec.Body.String())
	}
	var probe struct {
		OK      bool `json:"ok"`
		Results []struct {
			AccountID string         `json:"account_id"`
			OK        bool           `json:"ok"`
			Info      map[string]any `json:"info"`
		} `json:"results"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &probe); err != nil {
		t.Fatal(err)
	}
	if !probe.OK || len(probe.Results) != 2 || !probe.Results[0].OK || !probe.Results[1].OK {
		t.Fatalf("test intel results wrong: %s", rec.Body.String())
	}

	// 清空账号后回落 legacy 单账号（旧接口兼容）。
	if rec := request(http.MethodPut, "/api/settings", `{"fofa_accounts":[]}`); rec.Code != 200 {
		t.Fatalf("clear accounts: %d %s", rec.Code, rec.Body.String())
	}
	rec = request(http.MethodPut, "/api/settings", fmt.Sprintf(`{"fofa_key":"legacy-key","fofa_base_url":%q,"intel_daily_quota":0}`, a.srv.URL))
	if rec.Code != 200 {
		t.Fatalf("legacy settings: %d %s", rec.Code, rec.Body.String())
	}
	a.resetKeys()
	rec = request(http.MethodGet, "/api/settings", "")
	if strings.Contains(rec.Body.String(), "legacy-key") {
		t.Fatalf("legacy key leaked: %s", rec.Body.String())
	}
	var legacyView struct {
		Accounts []fofaAccountView `json:"fofa_accounts"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &legacyView); err != nil || len(legacyView.Accounts) != 1 || !legacyView.Accounts[0].KeySet {
		t.Fatalf("legacy account view wrong: %s err=%v", rec.Body.String(), err)
	}
	if got := search(); got != 11 {
		t.Fatalf("legacy fallback search failed: total=%d", got)
	}
	if keys := a.keysSeen(); len(keys) != 1 || keys[0] != "legacy-key" {
		t.Fatalf("legacy key not sent: %v", keys)
	}
}
