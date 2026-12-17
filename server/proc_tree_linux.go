//go:build linux

package server

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// EnableSubreaper marks the BLADE process as a child subreaper so orphaned
// descendants (setsid / double-fork daemons) are reparented to us instead of
// init, letting cleanup find and reap them.
func EnableSubreaper() {
	_ = unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0)
}

type procInfo struct {
	pid, ppid, pgrp, session int
	startTicks               uint64
}

func readProcTable() []procInfo {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	out := make([]procInfo, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 0 {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("/proc", e.Name(), "stat"))
		if err != nil {
			continue
		}
		// comm may contain spaces/parentheses; parse after the last ')'.
		i := bytes.LastIndexByte(raw, ')')
		if i < 0 || i+2 >= len(raw) {
			continue
		}
		fields := strings.Fields(string(raw[i+2:]))
		if len(fields) < 20 {
			continue
		}
		ppid, _ := strconv.Atoi(fields[1])
		pgrp, _ := strconv.Atoi(fields[2])
		sess, _ := strconv.Atoi(fields[3])
		start, _ := strconv.ParseUint(fields[19], 10, 64)
		out = append(out, procInfo{pid: pid, ppid: ppid, pgrp: pgrp, session: sess, startTicks: start})
	}
	return out
}

func procEnvHasTag(pid int, tag []byte) bool {
	if len(tag) == 0 {
		return false
	}
	raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "environ"))
	if err != nil {
		return false
	}
	for _, kv := range bytes.Split(raw, []byte{0}) {
		if bytes.Equal(kv, tag) {
			return true
		}
	}
	return false
}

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

// killTaggedDescendants signals all processes descended from rootPID (by
// parent, process group or session) plus any process carrying this command's
// unique BLADE_PROC_TAG (covers setsid/double-fork descendants that detached
// from the group and were reparented).
func killTaggedDescendants(rootPID int, tag []byte, sig syscall.Signal) {
	self := os.Getpid()
	table := readProcTable()
	if len(table) == 0 {
		return
	}
	victims := map[int]bool{}
	if rootPID > 0 {
		victims[rootPID] = true
	}
	changed := true
	for changed {
		changed = false
		for _, p := range table {
			if p.pid == self || victims[p.pid] {
				continue
			}
			if victims[p.ppid] || victims[p.pgrp] || victims[p.session] {
				victims[p.pid] = true
				changed = true
			}
		}
	}
	for _, p := range table {
		if p.pid == self {
			continue
		}
		if procEnvHasTag(p.pid, tag) {
			victims[p.pid] = true
		}
	}
	delete(victims, self)
	for pid := range victims {
		_ = unix.Kill(pid, sig)
	}
}
