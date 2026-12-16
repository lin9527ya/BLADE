package db

import "testing"

func TestAgentScopeCannotExpandAuthorizationBoundary(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	t.Cleanup(func() { d.Close() })
	task, err := d.CreateTaskWithOptions("agent scope boundary", "goal", TaskCreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(task.ID) })
	as := d.Assets()
	if _, err := as.AddAgentScope(task.ID, "root_domain", "example.com", "manual fixture", "manual"); err != nil {
		t.Fatalf("manual root_domain: %v", err)
	}
	if _, err := as.AddAgentScopeGuarded(task.ID, "subdomain", "a.example.com", "worker discovery", "agent"); err != nil {
		t.Fatalf("agent subdomain inside root should be allowed: %v", err)
	}
	for _, c := range []struct{ kind, value string }{
		{"subdomain", "evil.com"},
		{"root_domain", "evil.com"},
		{"ip", "169.254.169.254"},
		{"cidr", "10.0.0.0/24"},
		{"company", "附着公司"},
	} {
		if _, err := as.AddAgentScopeGuarded(task.ID, c.kind, c.value, "prompt-injected", "agent"); err == nil {
			t.Errorf("agent scope expansion %s=%s should be denied", c.kind, c.value)
		}
	}
	if _, err := as.AddAgentScope(task.ID, "cidr", "10.0.0.0/24", "manual cidr", "manual"); err != nil {
		t.Fatalf("manual cidr should be allowed: %v", err)
	}
	if _, err := as.AddAgentScopeGuarded(task.ID, "ip", "10.0.0.5", "in range", "agent"); err != nil {
		t.Fatalf("agent ip inside existing cidr should be allowed: %v", err)
	}
	if _, err := as.AddAgentScopeGuarded(task.ID, "ip", "10.0.1.5", "outside", "agent"); err == nil {
		t.Fatal("agent ip outside cidr must be denied")
	}
	if _, err := as.AddAgentScopeGuarded(task.ID, "cidr", "10.0.0.0/25", "subnet", "agent"); err != nil {
		t.Fatalf("agent subnet inside existing cidr should be allowed: %v", err)
	}
	if _, err := as.AddAgentScopeGuarded(task.ID, "cidr", "10.0.0.0/16", "wider", "agent"); err == nil {
		t.Fatal("agent wider cidr must be denied")
	}
}
