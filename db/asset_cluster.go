package db

import (
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"
)

// AssetCluster is one deterministic folded bucket of high-fanout assets projected
// into Planner's graph_overview so thousands of raw endpoints/subdomains never flood context.
type AssetCluster struct {
	Host        string  `json:"host"`
	StatusCode  int     `json:"status_code,omitempty"`
	TechStack   string  `json:"tech_stack,omitempty"`
	URLTemplate string  `json:"url_template,omitempty"`
	Count       int     `json:"count"`
	SampleIDs   []int64 `json:"sample_ids,omitempty"`
	Label       string  `json:"label"`
}

func assetClusterHost(a *Asset) string {
	if a == nil {
		return ""
	}
	if a.URL != "" {
		if u, err := url.Parse(a.URL); err == nil && u.Hostname() != "" {
			host := strings.ToLower(u.Hostname())
			if p := u.Port(); p != "" && !((u.Scheme == "http" && p == "80") || (u.Scheme == "https" && p == "443")) {
				return host + ":" + p
			}
			return host
		}
	}
	host := strings.ToLower(strings.TrimSpace(a.Domain))
	if host == "" {
		host = strings.TrimSpace(a.IP)
	}
	if host != "" {
		if a.Port != nil && *a.Port > 0 && *a.Port != 80 && *a.Port != 443 && !strings.Contains(host, ":") {
			return fmt.Sprintf("%s:%d", host, *a.Port)
		}
		return host
	}
	if app := strings.TrimSpace(a.AppName); app != "" {
		return app
	}
	return strings.ToLower(strings.TrimSpace(a.RootDomain))
}

func assetClusterTech(techs []string) string {
	if len(techs) == 0 {
		return ""
	}
	seen := make(map[string]bool, len(techs))
	norm := make([]string, 0, len(techs))
	for _, t := range techs {
		t = strings.ToLower(strings.TrimSpace(t))
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		norm = append(norm, t)
	}
	sort.Strings(norm)
	if len(norm) > 4 {
		norm = norm[:4]
	}
	return strings.Join(norm, ",")
}

func assetClusterTemplate(a *Asset) string {
	if a == nil {
		return ""
	}
	if a.URL != "" {
		if u, err := url.Parse(a.URL); err == nil {
			path := u.Path
			if path == "" {
				path = "/"
			}
			tpl := TemplatePath(path)
			if m := strings.ToUpper(strings.TrimSpace(a.Method)); m != "" {
				return m + " " + tpl
			}
			return tpl
		}
	}
	if a.ServiceName != "" && a.Port != nil && *a.Port > 0 {
		return fmt.Sprintf("%s:%d", strings.ToLower(a.ServiceName), *a.Port)
	}
	if a.Port != nil && *a.Port > 0 {
		return fmt.Sprintf("%s:%d", a.Type, *a.Port)
	}
	return a.Type
}

func formatClusterLabel(c AssetCluster) string {
	parts := make([]string, 0, 3)
	if c.StatusCode > 0 {
		parts = append(parts, fmt.Sprintf("%d", c.StatusCode))
	}
	if c.TechStack != "" {
		parts = append(parts, c.TechStack)
	}
	if c.URLTemplate != "" {
		parts = append(parts, c.URLTemplate)
	}
	base := c.Host
	if len(parts) > 0 {
		base = fmt.Sprintf("%s [%s]", c.Host, strings.Join(parts, " | "))
	}
	if c.Count > 1 {
		return fmt.Sprintf("%s x%d", base, c.Count)
	}
	return base
}

// ClusterAssets deterministically folds assets by (host, status_code, tech_stack,
// url_template). When the number of clusters exceeds maxClusters, it performs
// deterministic round-robin selection across distinct hosts first so rare edge
// hosts (e.g. an admin subdomain at row #412) are never starved out by a single
// high-volume host, then sorts the selected clusters lexicographically for
// KV-cache-friendly projection.
func ClusterAssets(assets []*Asset, maxClusters int) (clusters []AssetCluster, totalClusters int) {
	if len(assets) == 0 {
		return nil, 0
	}
	if maxClusters <= 0 {
		maxClusters = 40
	}
	byKey := map[string]*AssetCluster{}
	for _, a := range assets {
		host := assetClusterHost(a)
		if host == "" {
			continue
		}
		sc := 0
		if a.StatusCode != nil {
			sc = *a.StatusCode
		}
		tech := assetClusterTech(a.Technologies)
		tpl := assetClusterTemplate(a)
		key := fmt.Sprintf("%s\x00%d\x00%s\x00%s", host, sc, tech, tpl)
		c := byKey[key]
		if c == nil {
			c = &AssetCluster{
				Host:        host,
				StatusCode:  sc,
				TechStack:   tech,
				URLTemplate: tpl,
			}
			byKey[key] = c
		}
		c.Count++
		if a.ID > 0 && len(c.SampleIDs) < 3 {
			c.SampleIDs = append(c.SampleIDs, a.ID)
		}
	}
	totalClusters = len(byKey)
	if totalClusters == 0 {
		return nil, 0
	}

	byHost := map[string][]AssetCluster{}
	hosts := make([]string, 0)
	for _, c := range byKey {
		c.Label = formatClusterLabel(*c)
		if _, exists := byHost[c.Host]; !exists {
			hosts = append(hosts, c.Host)
		}
		byHost[c.Host] = append(byHost[c.Host], *c)
	}
	sort.Strings(hosts)
	for _, h := range hosts {
		sort.Slice(byHost[h], func(i, j int) bool {
			if byHost[h][i].Count != byHost[h][j].Count {
				return byHost[h][i].Count > byHost[h][j].Count
			}
			return byHost[h][i].Label < byHost[h][j].Label
		})
	}

	selected := make([]AssetCluster, 0, min(totalClusters, maxClusters))
	for round := 0; len(selected) < maxClusters; round++ {
		progressed := false
		for _, h := range hosts {
			list := byHost[h]
			if round < len(list) {
				selected = append(selected, list[round])
				progressed = true
				if len(selected) >= maxClusters {
					break
				}
			}
		}
		if !progressed {
			break
		}
	}
	sort.Slice(selected, func(i, j int) bool {
		return selected[i].Label < selected[j].Label
	})
	return selected, totalClusters
}

// ClusteredTaskAssets loads a bounded snapshot of assets belonging to taskID (via
// task_ids or task_scope) and returns deterministic folded clusters for Planner.
func (s *AssetStore) ClusteredTaskAssets(taskID int64, maxClusters int) ([]AssetCluster, int, error) {
	if s == nil || s.db == nil || taskID <= 0 {
		return nil, 0, nil
	}
	rows, err := s.db.Query(`
SELECT DISTINCT a.id, a.type, COALESCE(a.domain,''), COALESCE(a.root_domain,''),
       COALESCE(a.ip,''), a.port, COALESCE(a.app_name,''), COALESCE(a.url,''),
       COALESCE(a.service_name,''), a.status_code, COALESCE(a.method,''),
       COALESCE(array_to_json(a.technologies), '[]'::json)::text
FROM assets a
WHERE $1 = ANY(a.task_ids)
   OR EXISTS (
     SELECT 1 FROM task_scope ts
     WHERE ts.task_id = $1 AND (
          (ts.kind='company'     AND a.company_id = ts.company_id)
       OR (ts.kind='root_domain' AND a.root_domain = ts.domain)
       OR (ts.kind='subdomain'   AND a.domain = ts.domain)
       OR (ts.kind IN ('ip','cidr') AND ts.net >>= try_inet(a.ip))
     )
   )
ORDER BY a.id ASC
LIMIT 5000`, taskID)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var assets []*Asset
	for rows.Next() {
		var a Asset
		var port, sc *int
		var techJSON string
		if err := rows.Scan(
			&a.ID, &a.Type, &a.Domain, &a.RootDomain, &a.IP, &port,
			&a.AppName, &a.URL, &a.ServiceName, &sc, &a.Method, &techJSON,
		); err != nil {
			return nil, 0, err
		}
		a.Port = port
		a.StatusCode = sc
		_ = json.Unmarshal([]byte(techJSON), &a.Technologies)
		assets = append(assets, &a)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	clusters, total := ClusterAssets(assets, maxClusters)
	return clusters, total, nil
}
