package agent

import (
	"strings"
	"testing"
)

func TestTUNFakeIPEnvBlockAndDeferredSystem(t *testing.T) {
	orig := listNetInterfaceAddrs
	t.Cleanup(func() {
		listNetInterfaceAddrs = orig
		resetTUNFakeIPCache()
	})

	// No fake-ip interface -> empty block
	listNetInterfaceAddrs = func() ([]tunFakeIPMatch, error) {
		return nil, nil
	}
	resetTUNFakeIPCache()
	if got := tunFakeIPEnvBlock(); got != "" {
		t.Fatalf("expected empty block when no TUN fake-ip present, got %q", got)
	}

	// Active Meta TUN fake-ip interface -> factual notice inside static prefix (boundary unchanged)
	listNetInterfaceAddrs = func() ([]tunFakeIPMatch, error) {
		return []tunFakeIPMatch{{Iface: "Meta", IP: "198.18.0.1"}}, nil
	}
	resetTUNFakeIPCache()
	got := tunFakeIPEnvBlock()
	if !strings.Contains(got, "Meta: 198.18.0.1") || !strings.Contains(got, "198.18.0.0/15") {
		t.Fatalf("unexpected tunFakeIPEnvBlock: %q", got)
	}

	sys, boundary := deferredSystemWithDynamic("BASE", DeferredInfo{}, "DYNAMIC")
	if boundary != 1 || len(sys) != 2 {
		t.Fatalf("boundary=%d len=%d, want 1 and 2", boundary, len(sys))
	}
	if !strings.Contains(sys[0], "Meta: 198.18.0.1") {
		t.Fatalf("expected TUN fake-ip env notice in static base segment, got %q", sys[0])
	}
	if sys[1] != "DYNAMIC" {
		t.Fatalf("dynamic segment altered: %q", sys[1])
	}
}

func TestInsertAssetsHandlesTUNFakeIP(t *testing.T) {
	d := testDB(t)
	defer d.Close()

	task, err := d.CreateTask("insert-assets-fakeip-test", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(task.ID) })

	ts := NewToolSet(nil, "")
	ts.SetAssetStore(d.Assets(), d.Companies())
	ts.SetTaskID(task.ID)

	sub := "api.fakeip-tool-test.example"
	root := "fakeip-tool-test.example"
	t.Cleanup(func() {
		d.Exec(`DELETE FROM assets WHERE domain IN ($1, $2)`, sub, root)
	})

	out := callInsertAssets(t, ts, map[string]any{
		"assets": []map[string]any{
			{"type": "ip", "ip": "198.18.0.217"},
			{"type": "subdomain", "domain": sub, "record_type": "A", "record_value": []string{"198.18.0.239"}},
			{"type": "service", "url": "https://" + sub, "ip": "198.18.0.239"},
		},
	})

	errs, _ := out["errors"].([]any)
	if len(errs) != 1 {
		t.Fatalf("expected 1 error for type=ip fake-ip, got %v (full=%v)", errs, out)
	}
	errObj, _ := errs[0].(map[string]any)
	if msg, _ := errObj["error"].(string); !strings.Contains(msg, "198.18.0.217") || !strings.Contains(msg, "fake-ip") {
		t.Fatalf("unexpected error message: %q", msg)
	}

	results, _ := out["results"].([]any)
	if len(results) != 2 {
		t.Fatalf("expected 2 results (subdomain + service kept), got %v", results)
	}

	warnings, _ := out["warnings"].([]any)
	if len(warnings) == 0 {
		t.Fatalf("expected fake-ip stripping warning in response, got %v", out)
	}
	if w, _ := warnings[0].(string); !strings.Contains(w, "198.18.0.239") || !strings.Contains(w, "fake-ip") {
		t.Fatalf("unexpected warning: %q", w)
	}
}
