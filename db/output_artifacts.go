package db

import (
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"strings"
)

// ReadOutputBySHA returns a bounded slice of a captured execution output
// addressed by its content hash. This is the pass-by-reference read path:
// agents cite hashes instead of copying large outputs into context.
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
	if err := s.db.QueryRow(`SELECT e.output_path, e.output_bytes
FROM tool_executions e JOIN tasks t ON e.task_id=t.id::text
WHERE t.exploration_id=$1 AND e.output_sha256=$2 AND e.output_path<>'' AND e.status='completed'
ORDER BY e.id DESC LIMIT 1`, s.expID, sha).Scan(&path, &bytes); err != nil {
		return "", 0, false, err
	}
	f, err := os.Open(path)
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
