// Package safefs provides symlink-resistant filesystem helpers for files that
// the root control plane reads or writes inside agent-controlled directories.
//
// The threat: an agent (or prompt-injected command) controls a directory such
// as data/tasks/<id>/i1 and can create symlinks or swap path components between
// a check and a write. Standard os.WriteFile/OpenFile follows those links and
// would let the dropped-privilege worker make the root server overwrite
// /app/blade, jwt.key, config.json or other protected files.
//
// All helpers here reject symlink traversal (openat2 RESOLVE_BENEATH|
// RESOLVE_NO_SYMLINKS on Linux, component-wise O_NOFOLLOW fallback) and are
// anchored either at the configured data root or at "/" for absolute paths.
package safefs

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
)

var dataRoot atomic.Value // string

// SetDataRoot anchors helper paths that fall under the configured data
// directory. The path itself is resolved once at startup (trusted admin
// configuration), not per operation.
func SetDataRoot(dir string) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		dataRoot.Store("")
		return
	}
	abs, err := filepath.Abs(dir)
	if err == nil {
		dir = abs
	}
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	dataRoot.Store(filepath.Clean(dir))
}

// DataRoot returns the configured data root (empty when unset).
func DataRoot() string {
	if v, ok := dataRoot.Load().(string); ok {
		return v
	}
	return ""
}

// resolve maps an absolute path to (rootDir, relative path). If a data root is
// configured and the path is inside it, operations are anchored at that root;
// otherwise "/" is used so every component is still checked for symlinks.
func resolve(path string) (rootDir, rel string, err error) {
	if strings.TrimSpace(path) == "" {
		return "", "", &os.PathError{Op: "safefs", Path: path, Err: errors.New("empty path")}
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", "", err
	}
	abs = filepath.Clean(abs)
	if root := DataRoot(); root != "" {
		if abs == root {
			return root, ".", nil
		}
		if strings.HasPrefix(abs, root+string(os.PathSeparator)) {
			return root, strings.TrimPrefix(abs, root+string(os.PathSeparator)), nil
		}
	}
	// Anchor at "/" and pass a relative path so RESOLVE_BENEATH applies. If
	// the absolute path itself contains a symlink component this rejects it,
	// which is intentional for agent-writable paths.
	if abs == string(os.PathSeparator) {
		return string(os.PathSeparator), ".", nil
	}
	return string(os.PathSeparator), strings.TrimPrefix(abs, string(os.PathSeparator)), nil
}

// ValidRel reports whether rel is a clean relative path that cannot escape.
func ValidRel(rel string) bool {
	if rel == "" || rel == "." {
		return false
	}
	if filepath.IsAbs(rel) {
		return false
	}
	clean := filepath.Clean(rel)
	if clean == ".." || strings.HasPrefix(clean, ".."+string(os.PathSeparator)) {
		return false
	}
	return true
}

// ReadFile reads a file without following symlinks.
func ReadFile(path string) ([]byte, error) {
	f, err := OpenFile(path, os.O_RDONLY, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}

// WriteFile writes data without following symlinks. Existing symlinks at the
// target path are rejected (O_NOFOLLOW), not replaced.
func WriteFile(path string, data []byte, perm fs.FileMode) error {
	f, err := OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	cerr := f.Close()
	if werr != nil {
		return werr
	}
	return cerr
}

// PatternError mirrors os.CreateTemp's panic on a pattern without '*'.
type PatternError struct{ Pattern string }

func (e PatternError) Error() string { return "safefs: invalid pattern " + e.Pattern }
