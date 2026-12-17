//go:build !linux && !windows

package safefs

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

func checkNoSymlink(path string) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	cur := string(os.PathSeparator)
	for _, comp := range strings.Split(strings.TrimPrefix(filepath.Clean(abs), cur), cur) {
		if comp == "" {
			continue
		}
		cur = filepath.Join(cur, comp)
		fi, err := os.Lstat(cur)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return &os.PathError{Op: "safefs", Path: path, Err: errors.New("symlink traversal rejected")}
		}
	}
	return nil
}

func OpenFile(path string, flags int, perm fs.FileMode) (*os.File, error) {
	if err := checkNoSymlink(path); err != nil {
		return nil, err
	}
	return os.OpenFile(path, flags|syscall.O_NOFOLLOW, perm)
}

func MkdirAll(path string, perm fs.FileMode) error {
	if err := checkNoSymlink(path); err != nil {
		return err
	}
	return os.MkdirAll(path, perm)
}

func CreateTemp(dir, pattern string) (*os.File, string, error) {
	if strings.ContainsAny(pattern, string(os.PathSeparator)) {
		return nil, "", &os.PathError{Op: "createtemp", Path: pattern, Err: errors.New("invalid pattern")}
	}
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return nil, "", err
	}
	return f, f.Name(), nil
}

func Rename(oldPath, newPath string) error {
	if err := checkNoSymlink(oldPath); err != nil {
		return err
	}
	if err := checkNoSymlink(newPath); err != nil {
		return err
	}
	return os.Rename(oldPath, newPath)
}

func Remove(path string) error { return os.Remove(path) }

func ReadDir(path string) ([]os.DirEntry, error) { return os.ReadDir(path) }

func CopyFile(src, dst string, perm fs.FileMode) error {
	data, err := ReadFile(src)
	if err != nil {
		return err
	}
	return WriteFile(dst, data, perm)
}
