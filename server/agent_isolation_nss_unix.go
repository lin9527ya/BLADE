//go:build !windows

package server

import (
	"fmt"
	"io"
	"log"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// ensureTaskIdentityPasswd 为 per-task UID 追加 /etc/passwd、/etc/group 条目。
// OpenSSH（ssh/ssh-gen/scp）启动时按 uid 做 getpwuid，找不到条目会直接报
// "No user exists for uid ..."；其它工具也能正常解析任务用户名与家目录。
// 条目在进程重启后重跑时按 name/uid 去重，不重复追加。
func ensureTaskIdentityPasswd(taskID int64, uid, gid uint32, home string) {
	if taskID <= 0 || uid < 100000 {
		return
	}
	home = strings.TrimSpace(home)
	if home == "" {
		home = "/nonexistent"
	}
	home = strings.NewReplacer(":", "_", "\n", "_", "\r", "_").Replace(home)
	name := "blade-task-" + strconv.FormatInt(taskID, 10)
	passwdLine := fmt.Sprintf("%s:x:%d:%d:BLADE task %d:%s:/bin/sh\n", name, uid, gid, taskID, home)
	if err := ensureNSSEntry("/etc/passwd", name, passwdLine, uid); err != nil {
		log.Printf("[isolation] 追加 /etc/passwd 失败（task=%d uid=%d，ssh/ssh-keygen 等可能不可用）: %v", taskID, uid, err)
	}
	groupLine := fmt.Sprintf("%s:x:%d:\n", name, gid)
	if err := ensureNSSEntry("/etc/group", name, groupLine, gid); err != nil {
		log.Printf("[isolation] 追加 /etc/group 失败（task=%d gid=%d）: %v", taskID, gid, err)
	}
}

// ensureNSSEntry 在 flock 保护下向 passwd/group 文件追加一行；同名或同 id 已存在则跳过。
func ensureNSSEntry(path, name, line string, id uint32) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }()

	raw, err := io.ReadAll(f)
	if err != nil {
		return err
	}
	idStr := strconv.FormatUint(uint64(id), 10)
	for _, ln := range strings.Split(string(raw), "\n") {
		if ln == "" || strings.HasPrefix(ln, "#") {
			continue
		}
		parts := strings.Split(ln, ":")
		if len(parts) < 3 {
			continue
		}
		if parts[0] == name || parts[2] == idStr {
			return nil
		}
	}
	prefix := ""
	if len(raw) > 0 && raw[len(raw)-1] != '\n' {
		prefix = "\n"
	}
	if _, err := f.Seek(0, io.SeekEnd); err != nil {
		return err
	}
	if _, err := f.WriteString(prefix + line); err != nil {
		return err
	}
	return f.Sync()
}
