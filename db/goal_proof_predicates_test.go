package db

import "testing"

func TestProveGoalRejectsWeakCapabilityEvidence(t *testing.T) {
	_, s := intentLeaseFixture(t)
	goal, err := s.AddGoal(map[string]any{"text": "拿到 root 权限"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	fact, err := s.AddNode(KindFact, map[string]any{"summary": "端口开放", "confidence": "observed", "evidence": "nmap"}, 0, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ProveGoal(goal, fact, "能力型目标不能用普通事实"); err == nil {
		t.Fatal("capability goal must reject ordinary fact")
	}
	medium, err := s.AddNode(KindFinding, map[string]any{"summary": "中危缺口", "severity": "medium"}, 0, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO findings(node_id,evidence,status,severity) VALUES($1,'medium','confirmed','medium')`, medium); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ProveGoal(goal, medium, "medium 不足以证明能力"); err == nil {
		t.Fatal("capability goal must reject medium finding")
	}
	high, err := s.AddNode(KindFinding, map[string]any{"summary": "RCE", "severity": "critical"}, 0, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO findings(node_id,evidence,status,severity) VALUES($1,'rce','confirmed','critical')`, high); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ProveGoal(goal, high, "critical confirmed RCE"); err != nil {
		t.Fatalf("critical finding should prove capability: %v", err)
	}
}

func TestProveGoalRejectsNegativeExpiredAndContradictedFacts(t *testing.T) {
	_, s := intentLeaseFixture(t)
	goal, err := s.AddGoal(map[string]any{"text": "完成任务"}, "planner")
	if err != nil {
		t.Fatal(err)
	}
	neg, err := s.AddNode(KindFact, map[string]any{"summary": "端口关闭", "polarity": "negative"}, 0, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ProveGoal(goal, neg, "否定结论"); err == nil {
		t.Fatal("negative fact must be rejected")
	}
	expired, err := s.AddNode(KindFact, map[string]any{"summary": "旧证据", "evidence_meta": map[string]any{"valid_until": "2000-01-01T00:00:00Z"}}, 0, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ProveGoal(goal, expired, "过期证据"); err == nil {
		t.Fatal("expired fact must be rejected")
	}
	contradicted, err := s.AddNode(KindFact, map[string]any{"summary": "被矛盾的事实"}, 0, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.AddNode(KindFact, map[string]any{"summary": "反证"}, 0, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Link(contradicted, RelContradicts, other); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ProveGoal(goal, contradicted, "矛盾证据"); err == nil {
		t.Fatal("contradicted fact must be rejected")
	}
}
