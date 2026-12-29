package db

import (
	"net/url"
	"strings"
)

// AttackSurfaceServiceGap points to a live scoped HTTP service that does not
// yet have any discovered endpoint assets in the task scope.
type AttackSurfaceServiceGap struct {
	AssetID int64  `json:"asset_id"`
	Target  string `json:"target"`
}

// AttackSurfaceSummary is a compact 0-Token view of the target's real,
// application-level attack surface (services, discovered endpoints, parameters,
// tested endpoints, and auth-configured services) so Planner can balance actual
// target testing against passive fingerprint/CVE checks.
type AttackSurfaceSummary struct {
	ServicesTotal            int                       `json:"services_total"`
	HTTPServicesTotal        int                       `json:"http_services_total"`
	ServicesWithEndpoints    int                       `json:"services_with_endpoints"`
	ServicesWithoutEndpoints []AttackSurfaceServiceGap `json:"services_without_endpoints,omitempty"`
	EndpointsTotal           int                       `json:"endpoints_total"`
	EndpointsWithParams      int                       `json:"endpoints_with_params"`
	EndpointsTested          int                       `json:"endpoints_tested"`
	AuthConfiguredServices   int                       `json:"auth_configured_services,omitempty"`
}

func surfaceOriginKey(rawURL, domain, ip string, port int) string {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL != "" {
		if u, err := url.Parse(rawURL); err == nil && u.Host != "" {
			host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
			p := u.Port()
			if p == "" {
				if strings.EqualFold(u.Scheme, "https") {
					p = "443"
				} else if strings.EqualFold(u.Scheme, "http") {
					p = "80"
				}
			}
			if host != "" {
				if p != "" {
					return host + ":" + p
				}
				return host
			}
		}
	}
	host := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(domain), "."))
	if host == "" {
		host = strings.TrimSpace(ip)
	}
	if host == "" {
		return ""
	}
	if port > 0 {
		return host + ":" + itoaInt(port)
	}
	return host
}

func itoaInt(v int) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

// TaskAttackSurfaceSummary computes a lightweight summary of scoped services
// and discovered/tested endpoints for the task (0-Token, single SQL pass).
func (s *AssetStore) TaskAttackSurfaceSummary(taskID, expID int64) (*AttackSurfaceSummary, error) {
	if s == nil || s.db == nil || taskID <= 0 {
		return nil, nil
	}
	rows, err := s.db.Query(`WITH `+scopeTargetCTE+`
SELECT a.id, a.type, COALESCE(a.url,''), COALESCE(a.domain,''), COALESCE(a.ip,''),
       COALESCE(a.port,0), COALESCE(a.service_type,''),
       COALESCE(array_length(a.params, 1), 0)::int,
       COALESCE(array_length(a.auth, 1), 0)::int,
       EXISTS (
         SELECT 1 FROM exploration_anchors ea
         JOIN exploration_nodes en ON en.id=ea.node_id
         WHERE ea.asset_id=a.id
           AND ($2 <= 0 OR en.exploration_id=$2)
           AND en.kind IN ('intent','fact','finding')
           AND en.state <> 'deleted'
       ) AS touched
FROM assets a
WHERE a.id IN (SELECT id FROM target)
  AND a.type IN ('service','endpoint')
  AND a.status <> 'archived'
ORDER BY a.id ASC
LIMIT 2000`, taskID, expID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type svcRow struct {
		id     int64
		target string
		origin string
		host   string
	}
	var httpServices []svcRow
	endpointOrigins := map[string]bool{}
	endpointHosts := map[string]bool{}
	sum := &AttackSurfaceSummary{}

	for rows.Next() {
		var id int64
		var typ, rawURL, domain, ip, svcType string
		var port, paramCount, authCount int
		var touched bool
		if err := rows.Scan(&id, &typ, &rawURL, &domain, &ip, &port, &svcType, &paramCount, &authCount, &touched); err != nil {
			return nil, err
		}
		origin := surfaceOriginKey(rawURL, domain, ip, port)
		hostOnly := origin
		if idx := strings.LastIndex(hostOnly, ":"); idx > 0 {
			hostOnly = hostOnly[:idx]
		}
		switch typ {
		case "service":
			sum.ServicesTotal++
			if authCount > 0 {
				sum.AuthConfiguredServices++
			}
			isHTTP := svcType == "http" || strings.HasPrefix(strings.ToLower(strings.TrimSpace(rawURL)), "http://") || strings.HasPrefix(strings.ToLower(strings.TrimSpace(rawURL)), "https://")
			if isHTTP {
				sum.HTTPServicesTotal++
				target := strings.TrimSpace(rawURL)
				if target == "" {
					target = origin
				}
				httpServices = append(httpServices, svcRow{id: id, target: target, origin: origin, host: hostOnly})
			}
		case "endpoint":
			sum.EndpointsTotal++
			if paramCount > 0 {
				sum.EndpointsWithParams++
			}
			if touched {
				sum.EndpointsTested++
			}
			if origin != "" {
				endpointOrigins[origin] = true
			}
			if hostOnly != "" {
				endpointHosts[hostOnly] = true
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	const maxServiceGaps = 5
	for _, svc := range httpServices {
		hasEP := (svc.origin != "" && endpointOrigins[svc.origin]) || (svc.host != "" && endpointHosts[svc.host])
		if hasEP {
			sum.ServicesWithEndpoints++
			continue
		}
		if len(sum.ServicesWithoutEndpoints) < maxServiceGaps {
			sum.ServicesWithoutEndpoints = append(sum.ServicesWithoutEndpoints, AttackSurfaceServiceGap{
				AssetID: svc.id,
				Target:  svc.target,
			})
		}
	}
	return sum, nil
}

// AssetFrontierRow is a compact 0-Token per-asset strategic summary for the
// Planner: it puts each active asset's acquired capabilities (footholds,
// credentials, findings), unconsumed high-signal facts, dead-ends, and active
// worker allocation side by side so cross-time/cross-asset attack chains stay
// obvious even with thousands of facts on the blackboard.
type AssetFrontierRow struct {
	AssetID           int64  `json:"asset_id"`
	Label             string `json:"label"`
	ConfirmedFindings int    `json:"findings,omitempty"`
	ActiveFootholds   int    `json:"footholds,omitempty"`
	ActiveCredentials int    `json:"credentials,omitempty"`
	SalientUnconsumed int    `json:"unconsumed_high_facts,omitempty"`
	OpenLeads         int    `json:"open_leads,omitempty"`
	DeadEnds          int    `json:"dead_ends,omitempty"`
	ActiveIntents     int    `json:"active_intents,omitempty"`
	DoneIntents       int    `json:"done_intents,omitempty"`
}

// AssetFrontierMatrix aggregates the top anchored assets in this exploration
// via a single indexed SQL pass, ranking high-signal under-worked assets
// (acquired loot or unconsumed high-value facts with 0 active intents) first.
func (s *ExplorationStore) AssetFrontierMatrix(limit int) ([]AssetFrontierRow, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 15
	}
	if limit > 50 {
		limit = 50
	}
	rows, err := s.db.Query(`WITH agg AS (
  SELECT a.asset_id,
         COUNT(DISTINCT n.id) FILTER (
           WHERE n.kind='finding' AND n.state='confirmed'
         )::int AS confirmed_findings,
         COUNT(DISTINCT n.id) FILTER (
           WHERE n.kind='foothold' AND n.state='active'
         )::int AS active_footholds,
         COUNT(DISTINCT n.id) FILTER (
           WHERE n.kind='credential' AND n.state='active'
         )::int AS active_credentials,
         COUNT(DISTINCT n.id) FILTER (
           WHERE n.kind='fact'
             AND n.state NOT IN ('origin','dismissed','deleted')
             AND COALESCE(n.payload->>'polarity','') <> 'negative'
             AND (
               (n.payload->'pinned' = 'true'::jsonb)
               OR (jsonb_typeof(n.payload->'leads')='array' AND jsonb_array_length(n.payload->'leads') > 0)
               OR (jsonb_typeof(n.payload->'enables')='array' AND EXISTS (
                    SELECT 1 FROM jsonb_array_elements_text(n.payload->'enables') ev(v)
                    WHERE lower(ev.v) IN ('credential','foothold','access','privilege','rce','admin','surface')
                  ))
             )
             AND NOT EXISTS (
               SELECT 1 FROM exploration_edges e
               JOIN exploration_nodes i ON i.id=e.dst_id AND i.exploration_id=e.exploration_id
               WHERE e.exploration_id=$1 AND e.src_id=n.id AND e.rel='derived_from'
                 AND i.kind='intent' AND i.state <> 'deleted'
             )
         )::int AS salient_unconsumed,
         COUNT(DISTINCT n.id) FILTER (
           WHERE n.kind='fact' AND n.state='confirmed'
             AND (COALESCE(n.payload->>'polarity','')='negative' OR COALESCE(n.payload->>'fact_type','')='dead_end')
         )::int AS dead_ends,
         COUNT(DISTINCT n.id) FILTER (
           WHERE n.kind='intent' AND n.state IN ('open','running','paused')
         )::int AS active_intents,
         COUNT(DISTINCT n.id) FILTER (
           WHERE n.kind='intent' AND n.state NOT IN ('open','running','paused','waiting','deleted')
         )::int AS done_intents
  FROM exploration_anchors a
  JOIN exploration_nodes n ON n.id=a.node_id AND n.exploration_id=$1
  WHERE a.exploration_id=$1
  GROUP BY a.asset_id
)
SELECT agg.asset_id,
       COALESCE(NULLIF(ast.url,''), NULLIF(ast.domain,''), NULLIF(ast.ip,''), 'asset#' || agg.asset_id::text) AS label,
       agg.confirmed_findings,
       agg.active_footholds,
       agg.active_credentials,
       agg.salient_unconsumed,
       agg.dead_ends,
       agg.active_intents,
       agg.done_intents
FROM agg
LEFT JOIN assets ast ON ast.id = agg.asset_id
WHERE (agg.confirmed_findings + agg.active_footholds + agg.active_credentials + agg.salient_unconsumed + agg.active_intents + agg.done_intents + agg.dead_ends) > 0
ORDER BY
  CASE WHEN agg.active_intents = 0 AND (agg.active_footholds + agg.active_credentials + agg.salient_unconsumed) > 0 THEN 1 ELSE 0 END DESC,
  (agg.active_footholds * 4 + agg.active_credentials * 4 + agg.salient_unconsumed * 3 + agg.confirmed_findings * 2 + agg.active_intents) DESC,
  agg.asset_id ASC
LIMIT $2`, s.expID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]AssetFrontierRow, 0, limit)
	for rows.Next() {
		var r AssetFrontierRow
		if err := rows.Scan(&r.AssetID, &r.Label, &r.ConfirmedFindings, &r.ActiveFootholds,
			&r.ActiveCredentials, &r.SalientUnconsumed, &r.DeadEnds, &r.ActiveIntents, &r.DoneIntents); err != nil {
			return nil, err
		}
		r.Label = strings.TrimSpace(r.Label)
		out = append(out, r)
	}
	return out, rows.Err()
}
