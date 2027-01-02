package db

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/lin9527ya/blade/safefs"
)

func artifactPreview(raw []byte) string {
	const maxPreview = 512
	if len(raw) > maxPreview {
		raw = raw[:maxPreview]
	}
	for len(raw) > 0 && !utf8.Valid(raw) {
		raw = raw[:len(raw)-1]
	}
	return strings.TrimSpace(string(raw))
}

func writeContentAddressedFile(taskWorkDir, sha string, raw []byte) (string, error) {
	dir := filepath.Join(taskWorkDir, "artifacts", sha[:2])
	if err := safefs.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	dst := filepath.Join(dir, sha+".out")
	if _, err := os.Stat(dst); err == nil {
		return dst, nil
	}
	f, tmpPath, err := safefs.CreateTemp(dir, sha+".tmp-*")
	if err != nil {
		return "", err
	}
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		_ = safefs.Remove(tmpPath)
		return "", err
	}
	if err := f.Close(); err != nil {
		_ = safefs.Remove(tmpPath)
		return "", err
	}
	if err := safefs.Rename(tmpPath, dst); err != nil {
		_ = safefs.Remove(tmpPath)
		if _, serr := os.Stat(dst); serr == nil {
			return dst, nil
		}
		return "", err
	}
	return dst, nil
}

// StoreOutputArtifact persists raw tool output into the task's content-addressed
// artifact directory (<taskWorkDir>/artifacts/<sha[:2]>/<sha>.out) and indexes it
// in content_artifacts. Identical outputs deduplicate automatically by SHA-256.
func (s *ExplorationStore) StoreOutputArtifact(taskWorkDir, tool string, intentID int64, raw []byte) (sha string, path string, preview string, err error) {
	if s == nil || s.db == nil {
		return "", "", "", fmt.Errorf("exploration store unavailable")
	}
	if strings.TrimSpace(taskWorkDir) == "" {
		return "", "", "", fmt.Errorf("taskWorkDir is required")
	}
	sum := sha256.Sum256(raw)
	sha = hex.EncodeToString(sum[:])
	path, err = writeContentAddressedFile(taskWorkDir, sha, raw)
	if err != nil {
		return "", "", "", err
	}
	preview = artifactPreview(raw)
	var intentArg any
	if intentID > 0 {
		intentArg = intentID
	}
	_, err = s.db.Exec(`INSERT INTO content_artifacts(exploration_id, sha256, tool, intent_id, path, bytes, preview)
VALUES ($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT (exploration_id, sha256) DO NOTHING`,
		s.expID, sha, strings.TrimSpace(tool), intentArg, path, int64(len(raw)), preview)
	if err != nil {
		return "", "", "", err
	}
	return sha, path, preview, nil
}

// StoreOutputArtifactFile hashes an existing spilled output file (e.g. from Bash
// cmd-output or http_request) and indexes a deduplicated copy in content_artifacts.
func (s *ExplorationStore) StoreOutputArtifactFile(taskWorkDir, tool string, intentID int64, srcPath string) (sha string, dstPath string, size int64, err error) {
	if s == nil || s.db == nil {
		return "", "", 0, fmt.Errorf("exploration store unavailable")
	}
	if strings.TrimSpace(taskWorkDir) == "" || strings.TrimSpace(srcPath) == "" {
		return "", "", 0, fmt.Errorf("taskWorkDir and srcPath are required")
	}
	f, err := safefs.OpenFile(srcPath, os.O_RDONLY, 0)
	if err != nil {
		return "", "", 0, err
	}
	defer f.Close()

	h := sha256.New()
	var head [512]byte
	headN, _ := io.ReadFull(f, head[:])
	headSlice := head[:headN]
	_, _ = h.Write(headSlice)
	rest, err := io.Copy(h, f)
	if err != nil {
		return "", "", 0, err
	}
	size = int64(headN) + rest
	sha = hex.EncodeToString(h.Sum(nil))

	dir := filepath.Join(taskWorkDir, "artifacts", sha[:2])
	if err := safefs.MkdirAll(dir, 0o755); err != nil {
		return "", "", 0, err
	}
	dstPath = filepath.Join(dir, sha+".out")
	if _, statErr := os.Stat(dstPath); statErr != nil {
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return "", "", 0, err
		}
		tmpF, tmpPath, cerr := safefs.CreateTemp(dir, sha+".tmp-*")
		if cerr != nil {
			return "", "", 0, cerr
		}
		if _, cerr := io.Copy(tmpF, f); cerr != nil {
			_ = tmpF.Close()
			_ = safefs.Remove(tmpPath)
			return "", "", 0, cerr
		}
		if cerr := tmpF.Close(); cerr != nil {
			_ = safefs.Remove(tmpPath)
			return "", "", 0, cerr
		}
		if rerr := safefs.Rename(tmpPath, dstPath); rerr != nil {
			_ = safefs.Remove(tmpPath)
			if _, serr := os.Stat(dstPath); serr != nil {
				return "", "", 0, rerr
			}
		}
	}
	preview := artifactPreview(headSlice)
	var intentArg any
	if intentID > 0 {
		intentArg = intentID
	}
	_, err = s.db.Exec(`INSERT INTO content_artifacts(exploration_id, sha256, tool, intent_id, path, bytes, preview)
VALUES ($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT (exploration_id, sha256) DO NOTHING`,
		s.expID, sha, strings.TrimSpace(tool), intentArg, dstPath, size, preview)
	if err != nil {
		return "", "", 0, err
	}
	return sha, dstPath, size, nil
}

// ReadOutputBySHA returns a bounded slice of a captured execution or spilled
// tool output addressed by its content hash. This is the pass-by-reference read
// path: agents cite hashes instead of copying large outputs into context.
func (s *ExplorationStore) ReadOutputBySHA(sha string, offset int64, length int) (text string, size int64, truncated bool, err error) {
	sha = strings.ToLower(strings.TrimSpace(sha))
	if len(sha) != 64 {
		return "", 0, false, fmt.Errorf("sha256 must be 64 hex characters")
	}
	if _, derr := hex.DecodeString(sha); derr != nil {
		return "", 0, false, fmt.Errorf("invalid sha256")
	}
	if offset < 0 {
		offset = 0
	}
	if length <= 0 {
		length = 4096
	}
	if length > 16384 {
		length = 16384
	}
	var path string
	var bytes int64
	err = s.db.QueryRow(`SELECT path, bytes FROM content_artifacts WHERE exploration_id=$1 AND sha256=$2`, s.expID, sha).Scan(&path, &bytes)
	if errors.Is(err, sql.ErrNoRows) {
		err = s.db.QueryRow(`SELECT e.output_path, e.output_bytes
FROM tool_executions e JOIN tasks t ON e.task_id=t.id::text
WHERE t.exploration_id=$1 AND e.output_sha256=$2 AND e.output_path<>'' AND e.status='completed'
ORDER BY e.id DESC LIMIT 1`, s.expID, sha).Scan(&path, &bytes)
	}
	if err != nil {
		return "", 0, false, err
	}
	f, err := safefs.OpenFile(path, os.O_RDONLY, 0)
	if err != nil {
		return "", 0, false, err
	}
	defer f.Close()
	buf := make([]byte, length)
	n, rerr := f.ReadAt(buf, offset)
	if rerr != nil && rerr != io.EOF {
		return "", 0, false, rerr
	}
	buf = buf[:n]
	return string(buf), bytes, offset+int64(n) < bytes, nil
}

// VerifyOutputArtifactSHA re-hashes the on-disk CAS artifact for sha and confirms
// it matches sha byte-for-byte. Used by Verifier Stage 1 non-replayable audits.
func (s *ExplorationStore) VerifyOutputArtifactSHA(sha string) (int64, error) {
	sha = strings.ToLower(strings.TrimSpace(sha))
	if len(sha) != 64 {
		return 0, fmt.Errorf("invalid sha256 length")
	}
	if _, err := hex.DecodeString(sha); err != nil {
		return 0, fmt.Errorf("invalid sha256 hex")
	}
	var path string
	var size int64
	err := s.db.QueryRow(`SELECT path, bytes FROM content_artifacts WHERE exploration_id=$1 AND sha256=$2`, s.expID, sha).Scan(&path, &size)
	if errors.Is(err, sql.ErrNoRows) {
		err = s.db.QueryRow(`SELECT e.output_path, e.output_bytes
FROM tool_executions e JOIN tasks t ON e.task_id=t.id::text
WHERE t.exploration_id=$1 AND e.output_sha256=$2 AND e.output_path<>'' AND e.status='completed'
ORDER BY e.id DESC LIMIT 1`, s.expID, sha).Scan(&path, &size)
	}
	if err != nil {
		return 0, err
	}
	f, err := safefs.OpenFile(path, os.O_RDONLY, 0)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return 0, err
	}
	got := hex.EncodeToString(h.Sum(nil))
	if got != sha {
		return 0, fmt.Errorf("sha256 mismatch: expected %s got %s", sha, got)
	}
	return n, nil
}
