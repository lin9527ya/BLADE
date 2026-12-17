//go:build !windows

package server

import (
	"os/exec"
	"testing"
)

func TestNoNewPrivsWrapperUsesSetprivWhenAvailable(t *testing.T) {
	if _, err := exec.LookPath("setpriv"); err != nil {
		t.Skip("setpriv not available")
	}
	cmd := exec.Command("/bin/sh", "-c", "id")
	noNewPrivsWrapper(cmd)
	if len(cmd.Args) < 4 || cmd.Args[0] != "setpriv" || cmd.Args[1] != "--no-new-privs" || cmd.Args[2] != "--" {
		t.Fatalf("unexpected wrapped args: %#v", cmd.Args)
	}
}
