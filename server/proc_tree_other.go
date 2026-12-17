//go:build !linux

package server

import (
	"os/exec"
	"strings"
	"syscall"
)

func EnableSubreaper() {}

func procTagFromCmd(cmd *exec.Cmd) []byte {
	if cmd == nil {
		return nil
	}
	for _, kv := range cmd.Env {
		if strings.HasPrefix(kv, "PROC_OWNER_TAG=") {
			return []byte(kv)
		}
	}
	return nil
}

func killTaggedDescendants(rootPID int, tag []byte, sig syscall.Signal) {}
