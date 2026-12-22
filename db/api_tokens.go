package db

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
	"time"
)

const apiTokenTouchThrottle = 60 * time.Second

var (
	apiTokenTouchMu sync.Mutex
	apiTokenTouched = map[string]time.Time{}
)

func shouldTouchAPIToken(hash string, now time.Time) bool {
	apiTokenTouchMu.Lock()
	defer apiTokenTouchMu.Unlock()
	if prev, ok := apiTokenTouched[hash]; ok && now.Sub(prev) < apiTokenTouchThrottle {
		return false
	}
	if len(apiTokenTouched) > 4096 {
		for k, ts := range apiTokenTouched {
			if now.Sub(ts) >= apiTokenTouchThrottle {
				delete(apiTokenTouched, k)
			}
		}
	}
	apiTokenTouched[hash] = now
	return true
}

type APIToken struct {
	ID         int64      `json:"id"`
	Name       string     `json:"name"`
	Scopes     string     `json:"scopes"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty"`
}

func HashAPIToken(token string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(token)))
	return hex.EncodeToString(sum[:])
}

func (d *DB) CreateAPIToken(name string, scopesOpt ...string) (*APIToken, string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, "", fmt.Errorf("令牌名称不能为空")
	}
	scopes := "admin"
	if len(scopesOpt) > 0 && strings.TrimSpace(scopesOpt[0]) != "" {
		scopes = strings.TrimSpace(scopesOpt[0])
	}
	if scopes != "admin" && scopes != "operator" && scopes != "read" {
		return nil, "", fmt.Errorf("scopes 必须是 admin/operator/read")
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return nil, "", err
	}
	plain := "blt_" + base64.RawURLEncoding.EncodeToString(raw)
	var token APIToken
	err := d.QueryRow(`INSERT INTO api_tokens(name,token_hash,scopes) VALUES($1,$2,$3)
RETURNING id,name,scopes,created_at`, name, HashAPIToken(plain), scopes).Scan(&token.ID, &token.Name, &token.Scopes, &token.CreatedAt)
	if err != nil {
		return nil, "", err
	}
	return &token, plain, nil
}

func (d *DB) ListAPITokens() ([]*APIToken, error) {
	rows, err := d.Query(`SELECT id,name,scopes,created_at,last_used_at,revoked_at
FROM api_tokens ORDER BY (revoked_at IS NULL) DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*APIToken{}
	for rows.Next() {
		var item APIToken
		var lastUsed, revoked sql.NullTime
		if err := rows.Scan(&item.ID, &item.Name, &item.Scopes, &item.CreatedAt, &lastUsed, &revoked); err != nil {
			return nil, err
		}
		if lastUsed.Valid {
			t := lastUsed.Time
			item.LastUsedAt = &t
		}
		if revoked.Valid {
			t := revoked.Time
			item.RevokedAt = &t
		}
		out = append(out, &item)
	}
	return out, rows.Err()
}

// ValidateAPIToken returns the token's display name when the hash matches an
// active token, and refreshes last_used_at throttled to at most once per minute
// per token hash to avoid row-lock contention under high-frequency API calls.
func (d *DB) ValidateAPIToken(token string) (string, string, bool, error) {
	hash := HashAPIToken(token)
	var name, scopes string
	err := d.QueryRow(`SELECT name, scopes FROM api_tokens WHERE token_hash=$1 AND revoked_at IS NULL`, hash).Scan(&name, &scopes)
	if err == sql.ErrNoRows {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	if shouldTouchAPIToken(hash, time.Now()) {
		_, _ = d.Exec(`UPDATE api_tokens SET last_used_at=now() WHERE token_hash=$1`, hash)
	}
	return name, scopes, true, nil
}

func (d *DB) RevokeAPIToken(id int64) (int64, error) {
	res, err := d.Exec(`UPDATE api_tokens SET revoked_at=COALESCE(revoked_at, now()) WHERE id=$1`, id)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// PurgeAPIToken permanently removes a token row. Removing an active token also
// invalidates it; revoke first when the credential may still be in use and the
// audit trail matters.
func (d *DB) PurgeAPIToken(id int64) (int64, error) {
	res, err := d.Exec(`DELETE FROM api_tokens WHERE id=$1`, id)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
