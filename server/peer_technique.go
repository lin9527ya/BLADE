package server

import (
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lin9527ya/blade/agent"
)

const peerTechniqueDedupTTL = 10 * time.Minute

var (
	peerTechniqueBroadcastTotal atomic.Int64
	peerTechniqueDedup          sync.Map // "taskID|targetIntentID|dedupKey" -> time.Time
)

// BroadcastPeerTechnique pushes a non-blocking, KV-cache-safe advisory to every
// OTHER running sibling worker in the same task whenever one worker proves a
// bypass technique, populates a task-shared HTTP session jar, discovers active
// credentials/footholds/findings, or explicitly shares useful operational intel
// (`share_with_peers=true` / capability-enabling observed fact).
// Unlike background stagnation observers, peer shares bypass the shared
// advisorySteerCooldown and deduplicate per (task, recipient, item key).
func (e *Engine) BroadcastPeerTechnique(taskID string, ev agent.PeerTechniqueEvent) int {
	if e == nil || strings.TrimSpace(taskID) == "" {
		return 0
	}
	msg := formatPeerTechniqueAdvisory(ev)
	if msg == "" {
		return 0
	}
	dedupKey := peerTechniqueDedupKey(ev)
	if dedupKey == "" {
		return 0
	}
	targets := e.runningIntentIDsForTask(taskID)
	if len(targets) == 0 {
		return 0
	}

	now := time.Now()
	delivered := 0
	for _, targetID := range targets {
		if targetID <= 0 || targetID == ev.SourceIntentID {
			continue
		}
		k := fmt.Sprintf("%s|%d|%s", taskID, targetID, dedupKey)
		if prev, ok := peerTechniqueDedup.Load(k); ok {
			if ts, ok := prev.(time.Time); ok && now.Sub(ts) < peerTechniqueDedupTTL {
				continue
			}
		}
		if e.enqueuePeerShareAdvisory(targetID, msg) {
			peerTechniqueDedup.Store(k, now)
			delivered++
		}
	}
	if delivered > 0 {
		peerTechniqueBroadcastTotal.Add(int64(delivered))
		label := strings.TrimSpace(ev.Title)
		if label == "" {
			label = "session=" + ev.Session
		}
		log.Printf("[peer-share] task %s: broadcasted kind=%q %q (node=%d, session=%q) from intent #%d to %d running sibling worker(s)",
			taskID, peerEventKind(ev), label, ev.FactID, ev.Session, ev.SourceIntentID, delivered)
	}
	return delivered
}

func (e *Engine) enqueuePeerShareAdvisory(intentID int64, msg string) bool {
	if strings.TrimSpace(msg) == "" {
		return false
	}
	e.workMu.Lock()
	run := e.work[intentID]
	if run == nil || run.action != "" {
		e.workMu.Unlock()
		return false
	}
	e.steerMu.Lock()
	if e.steerBox == nil {
		e.steerBox = map[int64][]steerMsg{}
	}
	e.steerBox[intentID] = append(e.steerBox[intentID], steerMsg{from: steerFromPeerShare, text: msg})
	e.steerMu.Unlock()
	e.workMu.Unlock()
	return true
}

func peerEventKind(ev agent.PeerTechniqueEvent) string {
	k := strings.ToLower(strings.TrimSpace(ev.Kind))
	if k != "" {
		return k
	}
	if strings.TrimSpace(ev.Title) != "" {
		return "technique"
	}
	if strings.TrimSpace(ev.Session) != "" {
		return "session"
	}
	return ""
}

func peerTechniqueDedupKey(ev agent.PeerTechniqueEvent) string {
	kind := peerEventKind(ev)
	switch kind {
	case "credential", "foothold", "finding", "intel":
		if ev.FactID > 0 {
			return fmt.Sprintf("%s:%d", kind, ev.FactID)
		}
		if title := strings.ToLower(strings.TrimSpace(ev.Title)); title != "" {
			return kind + ":" + title
		}
		return ""
	case "session":
		if sess := strings.ToLower(strings.TrimSpace(ev.Session)); sess != "" {
			cookies := make([]string, 0, len(ev.CookieNames))
			for _, c := range ev.CookieNames {
				if s := strings.ToLower(strings.TrimSpace(c)); s != "" {
					cookies = append(cookies, s)
				}
			}
			sort.Strings(cookies)
			return "s:" + sess + "|h:" + strings.ToLower(strings.TrimSpace(ev.Host)) + "|c:" + strings.Join(cookies, ",")
		}
		return ""
	default: // technique
		if key := strings.ToLower(strings.TrimSpace(ev.TechniqueKey)); key != "" {
			return "tk:" + key
		}
		if title := strings.ToLower(strings.TrimSpace(ev.Title)); title != "" {
			if ev.Session != "" {
				return "t:" + title + "|s:" + strings.ToLower(strings.TrimSpace(ev.Session))
			}
			return "t:" + title
		}
		return ""
	}
}

func formatPeerTechniqueAdvisory(ev agent.PeerTechniqueEvent) string {
	kind := peerEventKind(ev)
	title := strings.TrimSpace(ev.Title)
	sess := strings.TrimSpace(ev.Session)
	host := strings.TrimSpace(ev.Host)
	steps := strings.TrimSpace(ev.Steps)
	detail := strings.TrimSpace(ev.Detail)

	var b strings.Builder
	switch kind {
	case "credential":
		if title == "" && ev.FactID <= 0 {
			return ""
		}
		fmt.Fprintf(&b, "同伴刚获取新凭据 #%d", ev.FactID)
		if detail != "" {
			fmt.Fprintf(&b, " [%s]", preview(detail, 40))
		}
		if title != "" {
			fmt.Fprintf(&b, "：%s", preview(title, 140))
		}
		if ev.Username != "" {
			fmt.Fprintf(&b, "（账号=%s）", preview(ev.Username, 40))
		}
		if host != "" {
			fmt.Fprintf(&b, "（目标=%s）", preview(host, 80))
		}
		fmt.Fprintf(&b, "。如需认证态测试，可直接调用 session_login(credential_id=%d, ...) 或 node_detail(id=%d) 查看适用范围，无需重复爆破/获取。", ev.FactID, ev.FactID)
		return b.String()

	case "foothold":
		if title == "" && ev.FactID <= 0 {
			return ""
		}
		fmt.Fprintf(&b, "同伴刚建立新据点 #%d", ev.FactID)
		if detail != "" {
			fmt.Fprintf(&b, " [%s]", preview(detail, 60))
		}
		if title != "" {
			fmt.Fprintf(&b, "：%s", preview(title, 140))
		}
		if host != "" {
			fmt.Fprintf(&b, "（host=%s）", preview(host, 80))
		}
		fmt.Fprintf(&b, "。可调用 node_detail(id=%d) 了解详情并结合自身方向协同推进。", ev.FactID)
		return b.String()

	case "finding":
		if title == "" && ev.FactID <= 0 {
			return ""
		}
		fmt.Fprintf(&b, "同伴刚实证发现漏洞 #%d", ev.FactID)
		tag := strings.Trim(strings.Join([]string{ev.Severity, ev.VulnClass}, "/"), "/")
		if tag != "" {
			fmt.Fprintf(&b, " [%s]", preview(tag, 50))
		}
		if title != "" {
			fmt.Fprintf(&b, "：%s", preview(title, 160))
		}
		fmt.Fprintf(&b, "。可调用 node_detail(id=%d) 查看是否可直接串联利用或省去重复探测。", ev.FactID)
		return b.String()

	case "intel":
		if title == "" {
			return ""
		}
		fmt.Fprintf(&b, "同伴共享关键情报 #%d：%s。", ev.FactID, preview(title, 160))
		if detail != "" {
			fmt.Fprintf(&b, "要点：%s。", preview(detail, 220))
		}
		if ev.FactID > 0 {
			fmt.Fprintf(&b, "完整细节可调 node_detail(id=%d) 查看，可直接复用以减少重复摸排。", ev.FactID)
		}
		return b.String()

	case "session":
		if sess == "" {
			return ""
		}
		fmt.Fprintf(&b, "同伴刚在任务共享会话 session=%q 中获得新 Cookie", sess)
		if len(ev.CookieNames) > 0 {
			fmt.Fprintf(&b, "（%s）", strings.Join(ev.CookieNames, ", "))
		}
		if host != "" {
			fmt.Fprintf(&b, "（host=%s）", host)
		}
		fmt.Fprintf(&b, "；若需访问同目标或绕过同类校验，可直接通过 http_request(session=%q) 复用，无需重复过挑战或登录。", sess)
		return b.String()

	default: // technique
		if title == "" {
			return ""
		}
		if len(ev.Barriers) > 0 {
			fmt.Fprintf(&b, "同伴已实测验证绕过技巧 [%s]：%s。", strings.Join(ev.Barriers, "/"), preview(title, 140))
		} else {
			fmt.Fprintf(&b, "同伴已实测验证技巧：%s。", preview(title, 140))
		}
		if steps != "" {
			fmt.Fprintf(&b, "关键步骤：%s。", preview(steps, 240))
		}
		if sess != "" {
			fmt.Fprintf(&b, "已同步共享会话 session=%q（可直接调用 http_request(session=%q) 复用 Cookie/Header", sess, sess)
			if host != "" {
				fmt.Fprintf(&b, "，host=%s", host)
			}
			b.WriteString("）。")
		}
		if ev.FactID > 0 {
			fmt.Fprintf(&b, "完整回显与步骤可调 node_detail(id=%d) 查看；若遇到相同障碍请直接复用，勿重复摸索。", ev.FactID)
		} else {
			b.WriteString("若遇到相同障碍请直接复用，勿重复摸索。")
		}
		return b.String()
	}
}
