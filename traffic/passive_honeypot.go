package traffic

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"sort"
	"strings"
)

// PassiveHoneypotSignal is an advisory, traffic-derived weak signal that a host
// may be a honeypot / deceptive emulation. It never contains full bodies and is
// not a verdict: reviewers decide whether to confirm a decoy or dismiss it.
type PassiveHoneypotSignal struct {
	Kind        string   `json:"kind"`
	Host        string   `json:"host,omitempty"`
	Hosts       []string `json:"hosts,omitempty"`
	ExchangeIDs []string `json:"exchange_ids,omitempty"`
	Count       int      `json:"count,omitempty"`
	Server      string   `json:"server,omitempty"`
	Summary     string   `json:"summary"`
	ReviewOnly  bool     `json:"review_only"`
}

var (
	reHTTPTitle    = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	reHoneypotWord = regexp.MustCompile(`(?i)\b(?:cowrie|dionaea|kippo|glastopf|honeypot|honeyd|t-pot|tpot|elasticpot|conpot|snare|mailoney|heralding)\b`)
)

func headerValue(head, name string) string {
	prefix := strings.ToLower(name) + ":"
	for _, line := range strings.Split(strings.ReplaceAll(head, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(strings.ToLower(line), prefix) {
			return strings.TrimSpace(line[len(prefix):])
		}
	}
	return ""
}

func responseTitle(body []byte) string {
	if len(body) == 0 || len(body) > 64<<10 {
		return ""
	}
	m := reHTTPTitle.FindSubmatch(body)
	if len(m) < 2 {
		return ""
	}
	t := strings.Join(strings.Fields(string(m[1])), " ")
	if len(t) > 120 {
		t = t[:120]
	}
	return t
}

// PassiveHoneypotSignals scans a bounded recent window of recorded exchanges
// without sending any active probe. Signals are weak/advisory by design:
// cross-host identical response templates, same-host static template collapses,
// inconsistent Server banners, empty 200 pages, and emulator banner keywords.
func (t *Traffic) PassiveHoneypotSignals(limit int) ([]PassiveHoneypotSignal, error) {
	if t == nil || t.db == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 30
	}
	if limit > 100 {
		limit = 100
	}
	const scanCap = 1200
	rows, err := t.db.Query(`SELECT e.id, COALESCE(e.host,''), COALESCE(e.url_template,''), COALESCE(e.status,0),
       COALESCE(e.content_type,''), COALESCE(e.resp_len,0), COALESCE(b.resp_head,''),
       CASE WHEN COALESCE(e.resp_len,0) BETWEEN 32 AND 65536 THEN COALESCE(b.resp_body, x'') ELSE x'' END
FROM exchanges e LEFT JOIN exchange_bodies b ON b.id=e.id
WHERE COALESCE(e.is_noise,0)=0
ORDER BY e.ts DESC LIMIT ?`, scanCap)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type ex struct {
		id, host, tmpl, ctype string
		status, respLen       int
		server, title         string
		bodyHash              string
	}
	type hostBodyKey struct {
		host     string
		bodyHash string
	}
	var list []ex
	hostServers := map[string]map[string]bool{}
	hostEmpty200 := map[string][]string{}
	bodyHosts := map[string]map[string]bool{}
	bodyIDs := map[string][]string{}
	hostBodyTmpls := map[hostBodyKey]map[string]bool{}
	hostBodyIDs := map[hostBodyKey][]string{}
	for rows.Next() {
		var e ex
		var head string
		var body []byte
		if err := rows.Scan(&e.id, &e.host, &e.tmpl, &e.status, &e.ctype, &e.respLen, &head, &body); err != nil {
			return nil, err
		}
		if e.host == "" {
			continue
		}
		e.server = headerValue(head, "Server")
		if e.server == "" {
			e.server = headerValue(head, "X-Powered-By")
		}
		e.title = responseTitle(body)
		if len(body) >= 32 && len(body) <= 64<<10 {
			// Normalize whitespace so cosmetic padding/cache busting does not
			// hide an identical template.
			norm := strings.Join(strings.Fields(string(body)), " ")
			sum := sha256.Sum256([]byte(norm))
			e.bodyHash = hex.EncodeToString(sum[:])
			if bodyHosts[e.bodyHash] == nil {
				bodyHosts[e.bodyHash] = map[string]bool{}
			}
			bodyHosts[e.bodyHash][e.host] = true
			if len(bodyIDs[e.bodyHash]) < 8 {
				bodyIDs[e.bodyHash] = append(bodyIDs[e.bodyHash], e.id)
			}
			if e.tmpl != "" {
				hbk := hostBodyKey{host: e.host, bodyHash: e.bodyHash}
				if hostBodyTmpls[hbk] == nil {
					hostBodyTmpls[hbk] = map[string]bool{}
				}
				hostBodyTmpls[hbk][e.tmpl] = true
				if len(hostBodyIDs[hbk]) < 8 {
					hostBodyIDs[hbk] = append(hostBodyIDs[hbk], e.id)
				}
			}
		}
		if e.server != "" {
			if hostServers[e.host] == nil {
				hostServers[e.host] = map[string]bool{}
			}
			hostServers[e.host][e.server] = true
		}
		if e.status == 200 && e.respLen == 0 {
			if len(hostEmpty200[e.host]) < 8 {
				hostEmpty200[e.host] = append(hostEmpty200[e.host], e.id)
			}
		}
		list = append(list, e)
		// Keep index maps bounded.
		if len(list) >= scanCap {
			break
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	var out []PassiveHoneypotSignal
	add := func(sig PassiveHoneypotSignal) {
		sig.ReviewOnly = true
		out = append(out, sig)
	}
	// 1) Banner inconsistency on one host.
	hosts := make([]string, 0, len(hostServers))
	for h := range hostServers {
		hosts = append(hosts, h)
	}
	sort.Strings(hosts)
	for _, h := range hosts {
		if len(hostServers[h]) > 1 {
			servers := make([]string, 0, len(hostServers[h]))
			for s := range hostServers[h] {
				servers = append(servers, s)
			}
			sort.Strings(servers)
			add(PassiveHoneypotSignal{
				Kind: "banner_inconsistency", Host: h, Count: len(servers),
				Summary: "同一主机返回多个不一致的 Server/X-Powered-By 头（" + strings.Join(servers, " / ") + "），可能为伪造/仿真服务；仅建议复核",
			})
		}
	}
	// 2) Known emulator/honeypot banner keywords (server/title).
	seenKeyword := map[string]bool{}
	for _, e := range list {
		text := strings.TrimSpace(e.server + " " + e.title)
		if text != "" && reHoneypotWord.MatchString(text) && !seenKeyword[e.host] {
			seenKeyword[e.host] = true
			add(PassiveHoneypotSignal{
				Kind: "honeypot_banner_keyword", Host: e.host, Server: e.server, ExchangeIDs: []string{e.id},
				Summary: "响应头/标题包含仿真或蜜罐常见关键词（" + text + "）；仅建议复核，不自动终止任务",
			})
		}
	}
	// 3) Identical response body template across multiple hosts.
	hashes := make([]string, 0, len(bodyHosts))
	for h := range bodyHosts {
		hashes = append(hashes, h)
	}
	sort.Strings(hashes)
	for _, hash := range hashes {
		if len(bodyHosts[hash]) < 2 {
			continue
		}
		hs := make([]string, 0, len(bodyHosts[hash]))
		for h := range bodyHosts[hash] {
			hs = append(hs, h)
		}
		sort.Strings(hs)
		if len(hs) > 8 {
			hs = hs[:8]
		}
		add(PassiveHoneypotSignal{
			Kind: "cross_host_template_repeat", Hosts: hs, ExchangeIDs: bodyIDs[hash], Count: len(hs),
			Summary: "多个不同主机返回完全相同的响应正文模板（" + strings.Join(hs, ", ") + "），可能存在批量仿真/诱饵页面；仅建议复核",
		})
	}
	// 4) Same host many distinct URLs collapsing to the SAME static body hash.
	bestHostTmpl := map[string]struct {
		count int
		ids   []string
	}{}
	for hbk, tmpls := range hostBodyTmpls {
		if len(tmpls) < 3 {
			continue
		}
		if cur, ok := bestHostTmpl[hbk.host]; !ok || len(tmpls) > cur.count {
			bestHostTmpl[hbk.host] = struct {
				count int
				ids   []string
			}{count: len(tmpls), ids: hostBodyIDs[hbk]}
		}
	}
	hostList := make([]string, 0, len(bestHostTmpl))
	for h := range bestHostTmpl {
		hostList = append(hostList, h)
	}
	sort.Strings(hostList)
	for _, h := range hostList {
		hit := bestHostTmpl[h]
		add(PassiveHoneypotSignal{
			Kind: "static_template_repeat", Host: h, Count: hit.count, ExchangeIDs: hit.ids,
			Summary: "同一主机多个不同 URL 返回相同正文模板（至少 3 个路径），业务数据可能未真实变化；仅建议复核",
		})
	}
	// 5) Repeated empty 200 pages.
	hosts = hostEmpty200Keys(hostEmpty200)
	for _, h := range hosts {
		ids := hostEmpty200[h]
		if len(ids) >= 3 {
			add(PassiveHoneypotSignal{
				Kind: "empty_200_repeat", Host: h, Count: len(ids), ExchangeIDs: ids,
				Summary: "同一主机多次返回 200 且响应长度为 0，协议/业务一致性存疑；仅建议复核",
			})
		}
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func hostEmpty200Keys(m map[string][]string) []string {
	out := make([]string, 0, len(m))
	for h := range m {
		out = append(out, h)
	}
	sort.Strings(out)
	return out
}
