package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	actool "github.com/lin9527ya/Norma/tool"
)

func TestNormaFileToolsUseRootResolverAndBlockSymlinkEscape(t *testing.T) {
	oldGuard := fileGuard
	t.Cleanup(func() {
		fileGuard = oldGuard
		actool.SetPathGuard(nil)
		actool.SetPathRootResolver(nil)
	})
	root := t.TempDir()
	data := filepath.Join(root, "data")
	skills := filepath.Join(root, "skills")
	outside := t.TempDir()
	for _, d := range []string{data, skills} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	secret := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secret, []byte("TOP SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(data, "link.txt")
	if err := os.Symlink(secret, link); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if err := InstallFileRootGuard(data, skills); err != nil {
		t.Fatal(err)
	}
	tc := &actool.ToolContext{WorkingDir: data}
	readIn, _ := json.Marshal(map[string]string{"file_path": "link.txt"})
	if res, err := actool.NewRead().Call(context.Background(), readIn, tc); err != nil {
		t.Fatal(err)
	} else if strings.Contains(res.Flatten(), "TOP SECRET") {
		t.Fatalf("Read escaped root: %q", res.Flatten())
	}
	writeIn, _ := json.Marshal(map[string]string{"file_path": "link.txt", "content": "PWNED"})
	_, _ = actool.NewWrite().Call(context.Background(), writeIn, tc)
	if got, _ := os.ReadFile(secret); string(got) != "TOP SECRET" {
		t.Fatalf("Write escaped root: %q", got)
	}
	okIn, _ := json.Marshal(map[string]string{"file_path": "nested/ok.txt", "content": "hello-root"})
	if _, err := actool.NewWrite().Call(context.Background(), okIn, tc); err != nil {
		t.Fatal(err)
	}
	okRead, _ := json.Marshal(map[string]string{"file_path": "nested/ok.txt"})
	if res, err := actool.NewRead().Call(context.Background(), okRead, tc); err != nil || !strings.Contains(res.Flatten(), "hello-root") {
		t.Fatalf("in-root read failed: %v %q", err, res.Flatten())
	}
}
