package intel

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestRegisteredIntelProvidersAndKeyPolicy(t *testing.T) {
	names := Names()
	for _, want := range []string{"crtsh", "fofa", "hunter", "quake", "shodan"} {
		if !slices.Contains(names, want) {
			t.Fatalf("expected provider %q in Names()=%v", want, names)
		}
	}
	if DefaultProvider != "fofa" {
		t.Fatalf("DefaultProvider=%q want fofa", DefaultProvider)
	}
	if RequiresKey("crtsh") {
		t.Fatal("crtsh must not require an API key")
	}
	for _, p := range []string{"fofa", "quake", "hunter", "shodan"} {
		if !RequiresKey(p) {
			t.Fatalf("provider %q should require an API key", p)
		}
	}
}

func TestQuakeSearchAndInfo(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-QuakeToken") != "qk-secret" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/v3/search/quake_service":
			if r.Method != http.MethodPost {
				http.Error(w, "method", http.StatusMethodNotAllowed)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":    0,
				"message": "Successful.",
				"meta":    map[string]any{"pagination": map[string]any{"total": 42}},
				"data": []map[string]any{
					{
						"ip": "1.2.3.4", "port": 443, "domain": "example.com",
						"service": map[string]any{
							"name": "http/ssl",
							"http": map[string]any{
								"host": "api.example.com", "title": "Admin", "server": "nginx",
								"icp": map[string]any{"main_licence": map[string]any{"licence": "京ICP备12345号"}},
							},
						},
					},
				},
			})
		case "/api/v3/user/info":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{"credit": 999, "user": map[string]any{"username": "tester"}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	p, err := New("quake", Config{Key: "qk-secret", BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	res, err := p.Search(context.Background(), Query{Expr: `domain:"example.com"`, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if res.Provider != "quake" || res.Total != 42 || len(res.Assets) != 1 {
		t.Fatalf("unexpected quake result: %+v", res)
	}
	if res.Assets[0].Host != "api.example.com" || res.Assets[0].ICP != "京ICP备12345号" {
		t.Fatalf("unexpected quake asset: %+v", res.Assets[0])
	}
	info, err := p.Info(context.Background())
	if err != nil || info["credit"] != float64(999) {
		t.Fatalf("unexpected quake info: %+v err=%v", info, err)
	}
}

func TestHunterSearchAndInfo(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/openApi/search" || r.URL.Query().Get("api-key") != "hk-secret" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code":    200,
			"message": "success",
			"data": map[string]any{
				"total":      5,
				"rest_quota": "今日剩余积分：180",
				"arr": []map[string]any{
					{
						"url": "https://portal.example.com", "ip": "5.6.7.8", "port": 443,
						"domain": "example.com", "web_title": "Portal", "protocol": "https",
						"number": "沪ICP备888号", "company": "Example Corp",
					},
				},
			},
		})
	}))
	defer srv.Close()

	p, err := New("hunter", Config{Key: "hk-secret", BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	res, err := p.Search(context.Background(), Query{Expr: `domain="example.com"`, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if res.Provider != "hunter" || res.Total != 5 || len(res.Assets) != 1 || res.Assets[0].Host != "https://portal.example.com" {
		t.Fatalf("unexpected hunter result: %+v", res)
	}
	info, err := p.Info(context.Background())
	if err != nil || !strings.Contains(info["rest_quota"].(string), "180") {
		t.Fatalf("unexpected hunter info: %+v err=%v", info, err)
	}
}

func TestShodanSearchAndInfo(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("key") != "sh-secret" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/shodan/host/search":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"total": 12,
				"matches": []map[string]any{
					{
						"ip_str": "9.9.9.9", "port": 443, "transport": "tcp",
						"hostnames": []string{"edge.example.com"},
						"domains":   []string{"example.com"},
						"http":      map[string]any{"host": "edge.example.com", "title": "Edge", "server": "cloudflare"},
					},
					{
						"ip_str": "9.9.9.10", "port": 22, "transport": "tcp", "product": "OpenSSH",
					},
				},
			})
		case "/api-info":
			_ = json.NewEncoder(w).Encode(map[string]any{"query_credits": 100, "plan": "dev"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	p, err := New("shodan", Config{Key: "sh-secret", BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	res, err := p.Search(context.Background(), Query{Expr: "hostname:example.com", Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 12 || len(res.Assets) != 1 || res.Assets[0].Protocol != "https" || res.Assets[0].Server != "cloudflare" {
		t.Fatalf("unexpected shodan result: %+v", res)
	}
	info, err := p.Info(context.Background())
	if err != nil || info["query_credits"] != float64(100) {
		t.Fatalf("unexpected shodan info: %+v err=%v", info, err)
	}
}

func TestCrtshSearchDeduplicatesAndAcceptsDomainForms(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("q") != "%.example.com" || r.URL.Query().Get("output") != "json" {
			http.Error(w, "bad query: "+r.URL.RawQuery, http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"name_value": "*.api.example.com\nadmin.example.com", "common_name": "api.example.com", "not_after": "2027-01-01"},
			{"name_value": "api.example.com\ndev.example.com", "common_name": "dev.example.com"},
		})
	}))
	defer srv.Close()

	p, err := New("crtsh", Config{BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	res, err := p.Search(context.Background(), Query{Expr: `domain="example.com"`, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 3 || len(res.Assets) != 3 {
		t.Fatalf("expected 3 deduplicated hosts, got total=%d len=%d assets=%+v", res.Total, len(res.Assets), res.Assets)
	}
	if res.Assets[0].Host != "admin.example.com" || res.Assets[1].Host != "api.example.com" || res.Assets[2].Host != "dev.example.com" {
		t.Fatalf("unexpected sorted crtsh hosts: %+v", res.Assets)
	}
}
