package guard

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/lin9527ya/Norma/hook"
)

func TestPillar2TrapGuardSkipsReadOnlySourceAudits(t *testing.T) {
	// Source audits searching for pickle/yaml patterns must not trigger hostile traps.
	for _, cmd := range []string{
		`grep -rn "pickle.loads(" ./src`,
		`rg "yaml\.load\(" ./app | head -n 20`,
		`cat app/serializer.py | grep pickle.loads`,
	} {
		input := []byte(`{"command":` + strconvQuote(cmd) + `}`)
		dec := checkCounterattackTrap("Bash", input, "")
		if dec.Action != "" {
			t.Fatalf("read-only source audit %q falsely triggered trap guard: %+v", cmd, dec)
		}
	}
	// Real execution (including piped from cat) must still be denied.
	for _, cmd := range []string{
		`python3 -c "import pickle; pickle.loads(b'x')"`,
		`cat dump.pkl | python3 -c "import sys,pickle; pickle.loads(sys.stdin.buffer.read())"`,
	} {
		input := []byte(`{"command":` + strconvQuote(cmd) + `}`)
		dec := checkCounterattackTrap("Bash", input, "")
		if dec.Action != "deny" {
			t.Fatalf("executable pickle trap %q must be denied, got %+v", cmd, dec)
		}
	}
}

func TestPillar2SelfGuardCurlRedirectMultiURLAndNC(t *testing.T) {
	ConfigureSelfGuard(SelfGuardConfig{ListenAddr: "127.0.0.1:9898", ProxyAddr: "127.0.0.1:9899"})
	blocked := []string{
		`curl --connect-to example.com:443:127.0.0.1:9898 https://example.com/`,
		`curl --connect-to=example.com:443:127.0.0.1:9898 https://example.com/`,
		`curl --resolve example.com:9898:127.0.0.1 http://example.com:9898/api/health`,
		`bash -c 'curl https://example.com && curl http://127.0.0.1:9898/api/tasks'`,
		`nc 127.0.0.1 9898`,
		`socat - TCP:127.0.0.1:9898`,
	}
	for _, cmd := range blocked {
		input := []byte(`{"command":` + strconvQuote(cmd) + `}`)
		if reason, hit := checkPlatformSelfAccess("Bash", input); !hit {
			t.Fatalf("expected self-guard block for %q, got allow (reason=%q)", cmd, reason)
		}
	}
}

func TestPillar2SelfGuardConfigJSONScopedToTaskRoot(t *testing.T) {
	tmp := t.TempDir()
	taskRoot := filepath.Join(tmp, "tasks", "42")
	srcDir := filepath.Join(taskRoot, "src")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "config.json"), []byte(`{"app":"target"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// Inside taskRoot: allowed.
	if reason, hit := checkPlatformSelfAccessWithRoot("Read", []byte(`{"file_path":`+strconvQuote(filepath.Join(srcDir, "config.json"))+`}`), taskRoot); hit {
		t.Fatalf("in-workspace target config.json should be allowed, blocked: %s", reason)
	}
	if reason, hit := checkPlatformSelfAccessWithRoot("Bash", []byte(`{"command":"cat ./src/config.json"}`), taskRoot); hit {
		t.Fatalf("relative in-workspace target config.json should be allowed, blocked: %s", reason)
	}
	// Path traversal escape outside taskRoot: blocked.
	if _, hit := checkPlatformSelfAccessWithRoot("Bash", []byte(`{"command":"cat ../../config.json"}`), taskRoot); !hit {
		t.Fatalf("traversal ../../config.json must be blocked")
	}
	// Without taskRoot: still blocked.
	if _, hit := checkPlatformSelfAccessWithRoot("Bash", []byte(`{"command":"cat config.json"}`), ""); !hit {
		t.Fatalf("unscoped cat config.json must stay blocked")
	}
}

func TestPillar2TaintGuardCoversSessionLoginCredRefs(t *testing.T) {
	in := []byte(`{"url":"https://sts.amazonaws.com/","credential_id":7,"session":"s1"}`)
	dec := checkHoneytokenEgress("session_login", in, nil)
	if dec.Action != "ask" || dec.Rule != "ANTI-HONEYTOKEN-CLOUD-REPLAY" {
		t.Fatalf("expected session_login with credential_id to trigger ANTI-HONEYTOKEN-CLOUD-REPLAY ask, got %+v", dec)
	}
}

func TestPillar2GuardConcurrentSetterAndPreToolUseRaceFree(t *testing.T) {
	g := New()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				g.SetTaskRoot(t.TempDir())
				g.SetScopeChecker(func(host string) bool { return host == "in-scope.example" })
				g.SetHostileEventHandler(func(HostileEvent) {})
				_ = g.preToolUse(context.Background(), hook.Event{
					ToolName: "http_request",
					Input:    []byte(`{"url":"https://in-scope.example/api"}`),
				})
			}
		}(i)
	}
	wg.Wait()
}

func strconvQuote(s string) string {
	b := make([]byte, 0, len(s)+2)
	b = append(b, '"')
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\', '"':
			b = append(b, '\\', s[i])
		case '\n':
			b = append(b, '\\', 'n')
		default:
			b = append(b, s[i])
		}
	}
	b = append(b, '"')
	return string(b)
}
