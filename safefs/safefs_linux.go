//go:build linux

package safefs

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

const openResolve = unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS

func openRootDir(rootDir string) (int, error) {
	fd, err := unix.Open(rootDir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, &os.PathError{Op: "open", Path: rootDir, Err: err}
	}
	return fd, nil
}

func openRel(rootDir, rel string, flags int, perm os.FileMode) (int, error) {
	if rel == "." {
		rel = ""
	}
	if rel == "" && flags&(unix.O_WRONLY|unix.O_RDWR|unix.O_CREAT|unix.O_TRUNC) != 0 {
		return -1, &os.PathError{Op: "open", Path: rootDir, Err: unix.EISDIR}
	}
	rootfd, err := openRootDir(rootDir)
	if err != nil {
		return -1, err
	}
	defer unix.Close(rootfd)
	how := &unix.OpenHow{
		Flags:   uint64(flags | unix.O_CLOEXEC | unix.O_NOFOLLOW),
		Mode:    uint64(perm.Perm()),
		Resolve: openResolve,
	}
	fd, err := unix.Openat2(rootfd, rel, how)
	if err == nil {
		return fd, nil
	}
	if !errors.Is(err, unix.ENOSYS) && !errors.Is(err, unix.E2BIG) && !errors.Is(err, unix.EINVAL) {
		return -1, &os.PathError{Op: "open", Path: filepath.Join(rootDir, rel), Err: err}
	}
	return openRelWalk(rootfd, rootDir, rel, flags, perm)
}

// openRelWalk is the No-ENOSYS fallback: walk each parent component with
// O_NOFOLLOW|O_DIRECTORY, then open the final component with O_NOFOLLOW.
func openRelWalk(rootfd int, rootDir, rel string, flags int, perm os.FileMode) (int, error) {
	if rel == "" {
		fd, err := unix.Openat(rootfd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		if err == nil {
			if flags&(unix.O_WRONLY|unix.O_RDWR|unix.O_CREAT|unix.O_TRUNC) != 0 {
				unix.Close(fd)
				return -1, &os.PathError{Op: "open", Path: rootDir, Err: unix.EISDIR}
			}
			return fd, nil
		}
		return -1, &os.PathError{Op: "open", Path: rootDir, Err: err}
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	for i := range parts {
		if parts[i] == "" || parts[i] == "." || parts[i] == ".." {
			return -1, &os.PathError{Op: "open", Path: filepath.Join(rootDir, rel), Err: unix.EINVAL}
		}
	}
	cur := rootfd
	opened := false
	defer func() {
		if opened && cur != rootfd {
			unix.Close(cur)
		}
	}()
	for _, comp := range parts[:len(parts)-1] {
		fd, err := unix.Openat(cur, comp, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			return -1, &os.PathError{Op: "open", Path: filepath.Join(rootDir, rel), Err: err}
		}
		if cur != rootfd {
			unix.Close(cur)
		}
		cur, opened = fd, true
	}
	last := parts[len(parts)-1]
	fd, err := unix.Openat(cur, last, flags|unix.O_NOFOLLOW|unix.O_CLOEXEC, uint32(perm.Perm()))
	if err != nil {
		return -1, &os.PathError{Op: "open", Path: filepath.Join(rootDir, rel), Err: err}
	}
	return fd, nil
}

// OpenFile opens path without following any symlink component.
func OpenFile(path string, flags int, perm os.FileMode) (*os.File, error) {
	root, rel, err := resolve(path)
	if err != nil {
		return nil, err
	}
	fd, err := openRel(root, rel, flags, perm)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), path), nil
}

// MkdirAll creates path and parents without traversing symlinks.
func MkdirAll(path string, perm os.FileMode) error {
	root, rel, err := resolve(path)
	if err != nil {
		return err
	}
	if rel == "." {
		return nil
	}
	rootfd, err := openRootDir(root)
	if err != nil {
		return err
	}
	defer unix.Close(rootfd)
	parts := strings.Split(filepath.ToSlash(rel), "/")
	cur := rootfd
	opened := false
	defer func() {
		if opened && cur != rootfd {
			unix.Close(cur)
		}
	}()
	for _, comp := range parts {
		if comp == "" || comp == "." {
			continue
		}
		if comp == ".." {
			return &os.PathError{Op: "mkdir", Path: path, Err: unix.EINVAL}
		}
		fd, oerr := unix.Openat(cur, comp, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if oerr != nil {
			if !errors.Is(oerr, unix.ENOENT) {
				return &os.PathError{Op: "mkdir", Path: path, Err: oerr}
			}
			if merr := unix.Mkdirat(cur, comp, uint32(perm.Perm())); merr != nil && !errors.Is(merr, unix.EEXIST) {
				return &os.PathError{Op: "mkdir", Path: path, Err: merr}
			}
			fd, oerr = unix.Openat(cur, comp, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
			if oerr != nil {
				return &os.PathError{Op: "mkdir", Path: path, Err: oerr}
			}
		}
		if cur != rootfd {
			unix.Close(cur)
		}
		cur, opened = fd, true
	}
	return nil
}

// CreateTemp creates a uniquely named file inside dir without following
// symlinks. The pattern must contain '*'.
func CreateTemp(dir, pattern string) (*os.File, string, error) {
	if strings.ContainsAny(pattern, string(os.PathSeparator)) {
		return nil, "", &os.PathError{Op: "createtemp", Path: pattern, Err: unix.EINVAL}
	}
	star := strings.LastIndex(pattern, "*")
	if star < 0 {
		return nil, "", PatternError{Pattern: pattern}
	}
	prefix, suffix := pattern[:star], pattern[star+1:]
	for i := 0; i < 128; i++ {
		var b [8]byte
		if _, err := rand.Read(b[:]); err != nil {
			return nil, "", err
		}
		name := prefix + hex.EncodeToString(b[:]) + suffix
		path := filepath.Join(dir, name)
		f, err := OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			return f, path, nil
		}
		if !errors.Is(err, os.ErrExist) && !errors.Is(unwrapPathErr(err), unix.EEXIST) {
			return nil, "", err
		}
	}
	return nil, "", &os.PathError{Op: "createtemp", Path: dir, Err: unix.EEXIST}
}

func unwrapPathErr(err error) error {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

// Rename atomically renames oldPath to newPath within the same rooted tree.
// Symlinks in either path are rejected; replacing a symlink at newPath itself
// is not allowed.
func Rename(oldPath, newPath string) error {
	rootOld, relOld, err := resolve(oldPath)
	if err != nil {
		return err
	}
	rootNew, relNew, err := resolve(newPath)
	if err != nil {
		return err
	}
	if rootOld != rootNew {
		return &os.LinkError{Op: "rename", Old: oldPath, New: newPath, Err: unix.EXDEV}
	}
	rootfd, err := openRootDir(rootOld)
	if err != nil {
		return err
	}
	defer unix.Close(rootfd)
	// openat2 cannot perform rename; validate parents are symlink-free by
	// opening each parent directory with O_NOFOLLOW before Renameat.
	oldDir, oldBase, err := openParent(rootfd, relOld)
	if err != nil {
		return &os.LinkError{Op: "rename", Old: oldPath, New: newPath, Err: err}
	}
	defer unix.Close(oldDir)
	newDir, newBase, err := openParent(rootfd, relNew)
	if err != nil {
		return &os.LinkError{Op: "rename", Old: oldPath, New: newPath, Err: err}
	}
	defer unix.Close(newDir)
	// Refuse to overwrite a symlink at the destination.
	var dstStat unix.Stat_t
	if lerr := unix.Fstatat(newDir, newBase, &dstStat, unix.AT_SYMLINK_NOFOLLOW); lerr == nil {
		if dstStat.Mode&unix.S_IFMT == unix.S_IFLNK {
			return &os.LinkError{Op: "rename", Old: oldPath, New: newPath, Err: unix.ELOOP}
		}
	}
	if err := unix.Renameat(oldDir, oldBase, newDir, newBase); err != nil {
		return &os.LinkError{Op: "rename", Old: oldPath, New: newPath, Err: err}
	}
	return nil
}

func openParent(rootfd int, rel string) (int, string, error) {
	rel = filepath.ToSlash(rel)
	idx := strings.LastIndex(rel, "/")
	dirRel, base := ".", rel
	if idx >= 0 {
		dirRel, base = rel[:idx], rel[idx+1:]
	}
	if base == "" || base == "." || base == ".." {
		return -1, "", unix.EINVAL
	}
	if dirRel == "." || dirRel == "" {
		fd, err := unix.Openat(rootfd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		return fd, base, err
	}
	how := &unix.OpenHow{
		Flags:   uint64(unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC | unix.O_NOFOLLOW),
		Resolve: openResolve,
	}
	fd, err := unix.Openat2(rootfd, dirRel, how)
	if err == nil {
		return fd, base, nil
	}
	if errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EINVAL) {
		// Best-effort fallback walk.
		cur := rootfd
		opened := false
		defer func() {
			if opened && cur != rootfd {
				unix.Close(cur)
			}
		}()
		for _, comp := range strings.Split(dirRel, "/") {
			if comp == "" || comp == "." {
				continue
			}
			cfd, oerr := unix.Openat(cur, comp, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
			if oerr != nil {
				return -1, "", oerr
			}
			if cur != rootfd {
				unix.Close(cur)
			}
			cur, opened = cfd, true
		}
		if cur == rootfd {
			return -1, "", err
		}
		dup, derr := unix.Dup(cur)
		return dup, base, derr
	}
	return -1, "", err
}

// Remove removes a non-directory entry without following symlinks.
func Remove(path string) error {
	root, rel, err := resolve(path)
	if err != nil {
		return err
	}
	if rel == "." || rel == "" {
		return &os.PathError{Op: "remove", Path: path, Err: unix.EINVAL}
	}
	rootfd, err := openRootDir(root)
	if err != nil {
		return err
	}
	defer unix.Close(rootfd)
	parent, base, err := openParent(rootfd, rel)
	if err != nil {
		return &os.PathError{Op: "remove", Path: path, Err: err}
	}
	defer unix.Close(parent)
	if err := unix.Unlinkat(parent, base, 0); err != nil {
		if errors.Is(err, unix.EISDIR) || errors.Is(err, unix.EPERM) {
			if rerr := unix.Unlinkat(parent, base, unix.AT_REMOVEDIR); rerr == nil {
				return nil
			}
		}
		return &os.PathError{Op: "remove", Path: path, Err: err}
	}
	return nil
}

// ReadDir lists a directory without following symlinks at the target.
func ReadDir(path string) ([]os.DirEntry, error) {
	f, err := OpenFile(path, os.O_RDONLY, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	// os.File.ReadDir works on the already-open directory fd and does not
	// re-resolve the path.
	return f.ReadDir(-1)
}

// CopyFile copies a regular file without following symlinks at either end.
func CopyFile(src, dst string, perm os.FileMode) error {
	rootS, relS, err := resolve(src)
	if err != nil {
		return err
	}
	rootD, relD, err := resolve(dst)
	if err != nil {
		return err
	}
	if rootS != rootD {
		_ = relS
		_ = relD
	}
	in, err := OpenFile(src, os.O_RDONLY, 0)
	if err != nil {
		return err
	}
	defer in.Close()
	fi, err := in.Stat()
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return &os.PathError{Op: "copy", Path: src, Err: fmt.Errorf("not a regular file")}
	}
	out, err := OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
