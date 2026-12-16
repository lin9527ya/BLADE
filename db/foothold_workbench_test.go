package db

import "testing"

func TestListFootholdWorkbench(t *testing.T) {
	d, st := intentLeaseFixture(t)
	id, err := st.AddNode(KindFoothold, map[string]any{
		"summary": "web01 low-priv shell",
		"host":    "10.0.0.5",
		"port":    22,
		"access":  "shell",
	}, 5, StateLootActive, "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM exploration_nodes WHERE id=$1`, id) })

	var execID int64
	if err := d.QueryRow(`INSERT INTO tool_executions(tool, description, status, command, meta)
VALUES ('tunnel_open', '隧道：web01', 'running', 'tunnel_open', jsonb_build_object('foothold_id', $1::bigint, 'local_port', 1080))
RETURNING id`, id).Scan(&execID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM tool_executions WHERE id=$1`, execID) })

	// 有空结果集非空：会走到 footholdActivity 批量查隧道（原 bug 会因多余参数报 42P18）。
	items, total, err := d.ListFootholdWorkbench(FootholdWorkbenchFilter{})
	if err != nil {
		t.Fatalf("list footholds: %v", err)
	}
	if total < 1 {
		t.Fatalf("total=%d, want >=1", total)
	}
	var found *FootholdWorkbenchItem
	for _, it := range items {
		if it.ID == id {
			found = it
			break
		}
	}
	if found == nil {
		t.Fatalf("seeded foothold %d not in result", id)
	}
	if len(found.Tunnels) != 1 || found.Tunnels[0].LocalPort != 1080 || found.Tunnels[0].ExecutionID != execID {
		t.Fatalf("tunnels=%+v, want one 1080 tunnel on #%d", found.Tunnels, execID)
	}
	if found.LastUsedAt == nil {
		t.Fatal("last_used_at should come from tunnel execution")
	}

	// 关键词分支（payload / origin 双 ILIKE 共用一个参数）也可执行。
	items, _, err = d.ListFootholdWorkbench(FootholdWorkbenchFilter{Query: "web01"})
	if err != nil {
		t.Fatalf("query footholds: %v", err)
	}
	hit := false
	for _, it := range items {
		if it.ID == id {
			hit = true
		}
	}
	if !hit {
		t.Fatalf("query filter should match seeded foothold %d", id)
	}
}
