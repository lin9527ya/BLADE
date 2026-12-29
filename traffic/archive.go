package traffic

import (
	"bufio"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// ArchiveSnapshot is the portable traffic subset embedded in one task archive.
// Large content-addressed bodies are copied alongside this manifest rather than
// base64-encoded, preserving deduplication and allowing the tar writer to stream.
type ArchiveSnapshot struct {
	Version   int               `json:"version"`
	Exchanges []ArchiveExchange `json:"exchanges"`
	Blobs     []string          `json:"blobs"`
}

type ArchiveExchange struct {
	ID          string `json:"id"`
	TS          int64  `json:"ts"`
	Host        string `json:"host"`
	Method      string `json:"method"`
	URLTemplate string `json:"url_template"`
	URL         string `json:"url"`
	Status      int    `json:"status"`
	ContentType string `json:"content_type"`
	ReqLen      int    `json:"req_len"`
	RespLen     int    `json:"resp_len"`
	ReqHead     string `json:"req_head"`
	ReqBody     []byte `json:"req_body,omitempty"`
	ReqBlob     string `json:"req_blob,omitempty"`
	RespHead    string `json:"resp_head"`
	RespBody    []byte `json:"resp_body,omitempty"`
	RespBlob    string `json:"resp_blob,omitempty"`
}

// ExportHosts writes an exact-host snapshot to dir. It takes t.wmu only long
// enough to read the consistent LEFT JOIN snapshot from SQLite and pin the
// referenced content-addressed blobs, then releases t.wmu before performing
// streaming disk copies so live MITM recording never stalls during archive I/O.
func (t *Traffic) ExportHosts(hosts []string, dir string) (int64, error) {
	if t == nil || len(hosts) == 0 {
		return 0, nil
	}
	if err := os.MkdirAll(filepath.Join(dir, "blobs"), 0o700); err != nil {
		return 0, err
	}
	unique := uniqueArchiveHosts(hosts)
	placeholders := make([]string, len(unique))
	args := make([]any, len(unique))
	for i, host := range unique {
		placeholders[i] = "?"
		args[i] = host
	}

	snapshot := ArchiveSnapshot{Version: 1}
	blobs := map[string]struct{}{}
	type legacyEntry struct {
		idx  int
		path string
	}
	var legacyEntries []legacyEntry

	t.wmu.Lock()
	rows, err := t.db.Query(`SELECT e.id, e.ts, e.host, e.method, e.url_template, e.url,
       e.status, e.content_type, e.req_len, e.resp_len, e.path,
       b.id, COALESCE(b.req_head,''), b.req_body, b.req_blob, COALESCE(b.resp_head,''), b.resp_body, b.resp_blob
FROM exchanges e
LEFT JOIN exchange_bodies b ON b.id = e.id
WHERE e.host IN (`+strings.Join(placeholders, ",")+`)
ORDER BY e.ts, e.id`, args...)
	if err != nil {
		t.wmu.Unlock()
		return 0, err
	}
	for rows.Next() {
		var item ArchiveExchange
		var legacyPath string
		var bodyID, reqBlob, respBlob sql.NullString
		if err := rows.Scan(&item.ID, &item.TS, &item.Host, &item.Method, &item.URLTemplate,
			&item.URL, &item.Status, &item.ContentType, &item.ReqLen, &item.RespLen, &legacyPath,
			&bodyID, &item.ReqHead, &item.ReqBody, &reqBlob, &item.RespHead, &item.RespBody, &respBlob); err != nil {
			rows.Close()
			t.wmu.Unlock()
			return 0, err
		}
		item.ReqBlob, item.RespBlob = reqBlob.String, respBlob.String
		for _, hash := range []string{item.ReqBlob, item.RespBlob} {
			if hash != "" {
				blobs[hash] = struct{}{}
			}
		}
		if !bodyID.Valid && strings.TrimSpace(legacyPath) != "" {
			legacyEntries = append(legacyEntries, legacyEntry{idx: len(snapshot.Exchanges), path: legacyPath})
		}
		snapshot.Exchanges = append(snapshot.Exchanges, item)
	}
	rowErr := rows.Err()
	rows.Close()
	if rowErr != nil {
		t.wmu.Unlock()
		return 0, rowErr
	}
	pinned := make([]string, 0, len(blobs))
	for hash := range blobs {
		t.retainInflightBlob(hash, 1)
		pinned = append(pinned, hash)
	}
	t.wmu.Unlock()
	defer func() {
		for _, hash := range pinned {
			t.retainInflightBlob(hash, -1)
		}
	}()

	for _, le := range legacyEntries {
		req, readErr := os.ReadFile(filepath.Join(t.dir, le.path, "request.http"))
		if readErr != nil && !os.IsNotExist(readErr) {
			return 0, readErr
		}
		resp, readErr := os.ReadFile(filepath.Join(t.dir, le.path, "response.http"))
		if readErr != nil && !os.IsNotExist(readErr) {
			return 0, readErr
		}
		snapshot.Exchanges[le.idx].ReqHead = string(req)
		snapshot.Exchanges[le.idx].RespHead = string(resp)
	}
	sort.Strings(pinned)
	for _, hash := range pinned {
		source, err := t.blobPath(hash)
		if err != nil {
			return 0, err
		}
		if err := copyFileStream(source, filepath.Join(dir, "blobs", hash+".bin"), 0o600); err != nil {
			return 0, err
		}
		snapshot.Blobs = append(snapshot.Blobs, hash)
	}
	f, err := os.OpenFile(filepath.Join(dir, "traffic.json"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return 0, err
	}
	bw := bufio.NewWriterSize(f, 64<<10)
	encErr := json.NewEncoder(bw).Encode(snapshot)
	flushErr := bw.Flush()
	closeErr := f.Close()
	if encErr != nil {
		return 0, encErr
	}
	if flushErr != nil {
		return 0, flushErr
	}
	if closeErr != nil {
		return 0, closeErr
	}
	return int64(len(snapshot.Exchanges)), nil
}

func copyFileStream(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

// ImportArchive imports only missing exchange IDs. Current hot rows always win,
// and repeated restore attempts are safe after a partial external failure.
func (t *Traffic) ImportArchive(dir string) (int64, error) {
	if t == nil {
		return 0, nil
	}
	raw, err := os.ReadFile(filepath.Join(dir, "traffic.json"))
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var snapshot ArchiveSnapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		return 0, err
	}
	if snapshot.Version != 1 {
		return 0, fmt.Errorf("unsupported traffic archive version %d", snapshot.Version)
	}
	t.wmu.Lock()
	defer t.wmu.Unlock()
	for _, hash := range snapshot.Blobs {
		if !blobHashRe.MatchString(hash) {
			return 0, fmt.Errorf("invalid archived traffic blob %q", hash)
		}
		data, err := os.ReadFile(filepath.Join(dir, "blobs", hash+".bin"))
		if err != nil {
			return 0, err
		}
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != hash {
			return 0, fmt.Errorf("traffic blob checksum mismatch: %s", hash)
		}
		destination := filepath.Join(t.dir, "_blobs", "sha256", hash[:2], hash+".bin")
		if _, err := os.Stat(destination); os.IsNotExist(err) {
			if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
				return 0, err
			}
			if err := os.WriteFile(destination, data, 0o644); err != nil {
				return 0, err
			}
		}
	}
	tx, err := t.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback() //nolint:errcheck
	var imported int64
	for _, item := range snapshot.Exchanges {
		res, err := tx.Exec(`INSERT OR IGNORE INTO exchanges(id,ts,host,method,url_template,url,status,content_type,req_len,resp_len,path)
VALUES(?,?,?,?,?,?,?,?,?,?,'')`, item.ID, item.TS, item.Host, item.Method, item.URLTemplate,
			item.URL, item.Status, item.ContentType, item.ReqLen, item.RespLen)
		if err != nil {
			return imported, err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			continue
		}
		if _, err := tx.Exec(`INSERT INTO exchange_bodies(id,req_head,req_body,req_blob,resp_head,resp_body,resp_blob)
VALUES(?,?,?,?,?,?,?)`, item.ID, item.ReqHead, item.ReqBody, nullIfEmpty(item.ReqBlob),
			item.RespHead, item.RespBody, nullIfEmpty(item.RespBlob)); err != nil {
			return imported, err
		}
		for _, hash := range []string{item.ReqBlob, item.RespBlob} {
			if hash != "" {
				if _, err := tx.Exec(`INSERT OR IGNORE INTO blob_refs(hash,exchange_id) VALUES(?,?)`, hash, item.ID); err != nil {
					return imported, err
				}
			}
		}
		if t.fts {
			var rowID int64
			if err := tx.QueryRow(`SELECT rowid FROM exchanges WHERE id=?`, item.ID).Scan(&rowID); err != nil {
				return imported, err
			}
			content := strings.Join([]string{item.URL, item.ReqHead, string(item.ReqBody), item.RespHead, string(item.RespBody)}, "\n")
			if _, err := tx.Exec(`INSERT INTO ex_fts(rowid,content) VALUES(?,?)`, rowID, content); err != nil {
				return imported, err
			}
		}
		imported++
	}
	if err := tx.Commit(); err != nil {
		return imported, err
	}
	return imported, nil
}

func uniqueArchiveHosts(hosts []string) []string {
	seen := make(map[string]struct{}, len(hosts))
	out := make([]string, 0, len(hosts))
	for _, host := range hosts {
		host = strings.ToLower(strings.TrimSpace(host))
		if host == "" {
			continue
		}
		if _, exists := seen[host]; exists {
			continue
		}
		seen[host] = struct{}{}
		out = append(out, host)
	}
	sort.Strings(out)
	return out
}
