package traffic

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"sort"
	"strings"
)

// IdentityDiffLead is a zero-regex, strictly structural pointer highlighting
// two recorded HTTP exchanges on the exact same endpoint under different
// authentication contexts. It never draws a vulnerability conclusion and never
// sends active requests: it hands exact traffic_id pointers to the LLM so the
// model can read the raw traffic via traffic_get/traffic_blob and decide.
type IdentityDiffLead struct {
	Kind           string   `json:"kind"` // status_escalation | unauth_json_parity
	Host           string   `json:"host"`
	Method         string   `json:"method"`
	Endpoint       string   `json:"endpoint"`
	DedupKey       string   `json:"dedup_key"`
	RefExchangeID  string   `json:"ref_exchange_id"`
	RefAuthLabel   string   `json:"ref_auth_label"`
	RefStatus      int      `json:"ref_status"`
	AltExchangeID  string   `json:"alt_exchange_id"`
	AltAuthLabel   string   `json:"alt_auth_label"`
	AltStatus      int      `json:"alt_status"`
	SharedJSONKeys []string `json:"shared_json_keys,omitempty"`
	Summary        string   `json:"summary"`
}

var staticAssetExts = map[string]bool{
	".js": true, ".mjs": true, ".css": true, ".map": true,
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true,
	".svg": true, ".ico": true, ".webp": true,
	".woff": true, ".woff2": true, ".ttf": true, ".eot": true,
}

func isStaticOrIgnoredEndpoint(method, endpoint, contentType string, respLen int) bool {
	m := strings.ToUpper(strings.TrimSpace(method))
	if m == "OPTIONS" || m == "HEAD" || respLen < 16 {
		return true
	}
	ct := strings.ToLower(strings.TrimSpace(contentType))
	if semi := strings.IndexByte(ct, ';'); semi >= 0 {
		ct = strings.TrimSpace(ct[:semi])
	}
	for _, prefix := range []string{"image/", "font/", "audio/", "video/", "text/css", "application/javascript", "text/javascript"} {
		if strings.HasPrefix(ct, prefix) {
			return true
		}
	}
	cleanPath := endpoint
	if q := strings.IndexByte(cleanPath, '?'); q >= 0 {
		cleanPath = cleanPath[:q]
	}
	ext := strings.ToLower(path.Ext(cleanPath))
	return staticAssetExts[ext]
}

// authContextFingerprint hashes authentication headers (Authorization/Cookie/
// X-Auth-Token/X-Access-Token) into an opaque label ("anon" or "auth:<8hex>").
// Raw credentials never leave this function.
func authContextFingerprint(reqHead string) string {
	var parts []string
	for _, hdr := range []string{"Authorization", "Cookie", "X-Auth-Token", "X-Access-Token", "X-API-Key"} {
		if v := strings.TrimSpace(headerValue(reqHead, hdr)); v != "" {
			parts = append(parts, strings.ToLower(hdr)+"="+v)
		}
	}
	if len(parts) == 0 {
		return "anon"
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\n")))
	return "auth:" + hex.EncodeToString(sum[:4])
}

// jsonTopLevelKeys parses a JSON object response using encoding/json (zero
// regex) and returns its sorted top-level keys. Returns nil for non-objects,
// empty objects, or simple error-only envelopes.
func jsonTopLevelKeys(contentType string, body []byte) []string {
	if len(body) < 16 || len(body) > 128<<10 {
		return nil
	}
	ct := strings.ToLower(contentType)
	if !strings.Contains(ct, "json") {
		return nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(body, &obj); err != nil || len(obj) < 2 {
		return nil
	}
	keys := make([]string, 0, len(obj))
	errorish := 0
	for k := range obj {
		kl := strings.ToLower(strings.TrimSpace(k))
		if kl == "" {
			continue
		}
		keys = append(keys, kl)
		switch kl {
		case "error", "err", "errmsg", "error_code", "errcode", "message", "msg", "code", "status":
			errorish++
		}
	}
	if len(keys) < 2 || errorish == len(keys) {
		return nil
	}
	sort.Strings(keys)
	return keys
}

// CrossIdentityDiffLeads scans a bounded window of already-recorded traffic
// scoped strictly to hosts and emits zero-regex structural pointers when the
// exact same (host, method, endpoint) shows either:
//  1. status_escalation: 401/403 under one auth context vs 200 under another;
//  2. unauth_json_parity: identical JSON object top-level keys (>=2 non-error
//     keys) returning 200 under anon + authenticated (or two distinct auths).
func (t *Traffic) CrossIdentityDiffLeads(hosts []string, limit int) ([]IdentityDiffLead, error) {
	if t == nil || t.db == nil || len(hosts) == 0 {
		return nil, nil
	}
	if limit <= 0 {
		limit = 8
	}
	if limit > 20 {
		limit = 20
	}
	allowedHosts := map[string]bool{}
	hostList := make([]string, 0, len(hosts))
	for _, h := range hosts {
		h = strings.ToLower(strings.TrimSpace(h))
		if h != "" && !allowedHosts[h] {
			allowedHosts[h] = true
			hostList = append(hostList, h)
		}
	}
	if len(hostList) == 0 {
		return nil, nil
	}
	sort.Strings(hostList)

	const scanCap = 1200
	placeholders := make([]string, len(hostList))
	args := make([]any, 0, len(hostList)+1)
	for i, h := range hostList {
		placeholders[i] = "?"
		args = append(args, h)
	}
	args = append(args, scanCap)
	rows, err := t.db.Query(`SELECT e.id, COALESCE(e.host,''), COALESCE(e.method,''),
       COALESCE(NULLIF(e.url_template,''), COALESCE(e.url,'')),
       COALESCE(e.status,0), COALESCE(e.content_type,''), COALESCE(e.resp_len,0),
       COALESCE(b.req_head,''),
       CASE WHEN e.status = 200 AND lower(COALESCE(e.content_type,'')) LIKE '%json%' AND COALESCE(e.resp_len,0) BETWEEN 16 AND 131072
            THEN COALESCE(b.resp_body, x'') ELSE x'' END
FROM exchanges e LEFT JOIN exchange_bodies b ON b.id=e.id
WHERE COALESCE(e.is_noise,0)=0
  AND lower(e.host) IN (`+strings.Join(placeholders, ",")+`)
  AND (e.status IN (401, 403) OR (e.status = 200 AND COALESCE(e.resp_len,0) >= 16))
ORDER BY e.ts DESC LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type sample struct {
		id       string
		auth     string
		status   int
		respLen  int
		jsonKeys []string
		keySig   string
	}
	type bucketKey struct {
		host, method, endpoint string
	}
	buckets := map[bucketKey]map[string]sample{} // auth -> newest sample

	for rows.Next() {
		var id, host, method, endpoint, ctype, reqHead string
		var status, respLen int
		var respBody []byte
		if err := rows.Scan(&id, &host, &method, &endpoint, &status, &ctype, &respLen, &reqHead, &respBody); err != nil {
			return nil, err
		}
		hostLower := strings.ToLower(strings.TrimSpace(host))
		if !allowedHosts[hostLower] || endpoint == "" {
			continue
		}
		if isStaticOrIgnoredEndpoint(method, endpoint, ctype, respLen) {
			continue
		}
		auth := authContextFingerprint(reqHead)
		bk := bucketKey{
			host:     hostLower,
			method:   strings.ToUpper(strings.TrimSpace(method)),
			endpoint: endpoint,
		}
		if buckets[bk] == nil {
			buckets[bk] = map[string]sample{}
		}
		// Keep the first (newest) sample per auth context, or prefer a 200/401/403
		// observation over a 500/404 if both occurred.
		prev, exists := buckets[bk][auth]
		if !exists || (prev.status != 200 && prev.status != 401 && prev.status != 403 && (status == 200 || status == 401 || status == 403)) {
			keys := jsonTopLevelKeys(ctype, respBody)
			buckets[bk][auth] = sample{
				id:       id,
				auth:     auth,
				status:   status,
				respLen:  respLen,
				jsonKeys: keys,
				keySig:   strings.Join(keys, ","),
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	var leads []IdentityDiffLead
	keys := make([]bucketKey, 0, len(buckets))
	for k := range buckets {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].host != keys[j].host {
			return keys[i].host < keys[j].host
		}
		if keys[i].endpoint != keys[j].endpoint {
			return keys[i].endpoint < keys[j].endpoint
		}
		return keys[i].method < keys[j].method
	})

	for _, bk := range keys {
		if len(leads) >= limit {
			break
		}
		byAuth := buckets[bk]
		if len(byAuth) < 2 {
			continue
		}
		var denied *sample
		var ok200 []sample
		for _, s := range byAuth {
			if s.status == 401 || s.status == 403 {
				if denied == nil || s.auth == "anon" {
					cp := s
					denied = &cp
				}
			} else if s.status == 200 && s.respLen >= 16 {
				ok200 = append(ok200, s)
			}
		}
		sort.Slice(ok200, func(i, j int) bool { return ok200[i].auth < ok200[j].auth })

		if denied != nil && len(ok200) > 0 {
			winner := ok200[0]
			// Prefer anon winning over an authenticated 401/403 if present.
			for _, c := range ok200 {
				if c.auth == "anon" {
					winner = c
					break
				}
			}
			dk := fmt.Sprintf("esc|%s|%s|%s", bk.host, bk.method, bk.endpoint)
			leads = append(leads, IdentityDiffLead{
				Kind:          "status_escalation",
				Host:          bk.host,
				Method:        bk.method,
				Endpoint:      bk.endpoint,
				DedupKey:      dk,
				RefExchangeID: denied.id,
				RefAuthLabel:  denied.auth,
				RefStatus:     denied.status,
				AltExchangeID: winner.id,
				AltAuthLabel:  winner.auth,
				AltStatus:     winner.status,
				Summary: fmt.Sprintf("跨身份状态码跃迁指针：%s %s%s 在 %s 返回 %d（traffic_id=%s），在 %s 返回 %d（traffic_id=%s）；请调 traffic_get 直读两组原文核实是否存在越权/鉴权绕过",
					bk.method, bk.host, bk.endpoint, denied.auth, denied.status, denied.id, winner.auth, winner.status, winner.id),
			})
			continue
		}

		// Case 2: unauth/cross-auth JSON top-level key parity on 200 responses.
		if len(ok200) >= 2 {
			bySig := map[string][]sample{}
			for _, s := range ok200 {
				if s.keySig != "" {
					bySig[s.keySig] = append(bySig[s.keySig], s)
				}
			}
			for _, group := range bySig {
				if len(group) < 2 {
					continue
				}
				a, b := group[0], group[1]
				shownKeys := a.jsonKeys
				if len(shownKeys) > 8 {
					shownKeys = shownKeys[:8]
				}
				dk := fmt.Sprintf("parity|%s|%s|%s", bk.host, bk.method, bk.endpoint)
				leads = append(leads, IdentityDiffLead{
					Kind:           "unauth_json_parity",
					Host:           bk.host,
					Method:         bk.method,
					Endpoint:       bk.endpoint,
					DedupKey:       dk,
					RefExchangeID:  a.id,
					RefAuthLabel:   a.auth,
					RefStatus:      a.status,
					AltExchangeID:  b.id,
					AltAuthLabel:   b.auth,
					AltStatus:      b.status,
					SharedJSONKeys: shownKeys,
					Summary: fmt.Sprintf("跨身份 JSON 结构一致指针：%s %s%s 在 %s（traffic_id=%s）与 %s（traffic_id=%s）均返 200 且顶层键一致 [%s]；请调 traffic_get 直读原文核实是否为公开接口或未授权/越权",
						bk.method, bk.host, bk.endpoint, a.auth, a.id, b.auth, b.id, strings.Join(shownKeys, ",")),
				})
				break
			}
		}
	}
	return leads, nil
}
