package db

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strings"
)

var sqlWriteOrLockRe = regexp.MustCompile(`(?i)\b(insert|update|delete|merge|truncate|drop|alter|create|grant|revoke|lock|copy|call|do)\b|\bfor\s+(update|no\s+key\s+update|share|key\s+share)\b`)

// stripSQLLiteralsAndComments replaces single-quoted strings, dollar-quoted
// blocks, and comments with spaces so read-only detection only inspects SQL
// keywords.
func stripSQLLiteralsAndComments(q string) string {
	var b strings.Builder
	b.Grow(len(q))
	for i := 0; i < len(q); i++ {
		c := q[i]
		if c == '-' && i+1 < len(q) && q[i+1] == '-' {
			b.WriteByte(' ')
			for i += 2; i < len(q) && q[i] != '\n'; i++ {
			}
			continue
		}
		if c == '/' && i+1 < len(q) && q[i+1] == '*' {
			b.WriteByte(' ')
			for i += 2; i+1 < len(q) && (q[i] != '*' || q[i+1] != '/'); i++ {
			}
			i++
			continue
		}
		if c == '\'' {
			b.WriteByte(' ')
			for i++; i < len(q); i++ {
				if q[i] == '\'' {
					if i+1 < len(q) && q[i+1] == '\'' {
						i++
						continue
					}
					break
				}
			}
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

func sqlIsReadOnly(query string) bool {
	cleaned := strings.TrimSpace(stripSQLLiteralsAndComments(query))
	if cleaned == "" {
		return false
	}
	upper := strings.ToUpper(cleaned)
	if !strings.HasPrefix(upper, "SELECT") && !strings.HasPrefix(upper, "WITH") && !strings.HasPrefix(upper, "(") {
		return false
	}
	return !sqlWriteOrLockRe.MatchString(cleaned)
}

// ReadStatus distinguishes unknown totals from an empty, successfully-read set.
type ReadStatus struct {
	State       string `json:"state"`
	Total       *int64 `json:"total,omitempty"`
	SampleCount int    `json:"sample_count"`
	HasMore     bool   `json:"has_more,omitempty"`
	ReadMore    string `json:"read_more,omitempty"`
}

func ReadSetStatus(total int64, samples int, readMore string) ReadStatus {
	state := "complete"
	if total > int64(samples) {
		state = "truncated"
	}
	return ReadStatus{State: state, Total: &total, SampleCount: samples, HasMore: total > int64(samples), ReadMore: readMore}
}

// ReadSnapshot binds all related store queries to one MVCC view without copying locks.
func (d *DB) ReadSnapshot(ctx context.Context, fn func(*DB) error) error {
	if d.readTx != nil {
		return fn(d)
	}
	tx, err := d.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	view := &DB{DB: d.DB, readTx: tx, readCtx: ctx}
	if err := fn(view); err != nil {
		return err
	}
	if len(view.readErrors) > 0 {
		return errors.Join(view.readErrors...)
	}
	return tx.Commit()
}
func (d *DB) InReadSnapshot() bool { return d.readTx != nil }
func (d *DB) observeRead(err error) {
	if d.readTx != nil && err != nil && err != sql.ErrNoRows {
		d.readErrors = append(d.readErrors, err)
	}
}
func (d *DB) Query(query string, args ...any) (*Rows, error) {
	return d.QueryContext(d.defaultContext(), query, args...)
}
func (d *DB) QueryContext(ctx context.Context, query string, args ...any) (*Rows, error) {
	var rows *sql.Rows
	var tx *sql.Tx
	var err error
	if d.readTx != nil {
		rows, err = d.readTx.QueryContext(d.readCtx, query, args...)
	} else if d.authority != nil {
		if sqlIsReadOnly(query) {
			if err = CheckWriteAuthorityReadOnly(ctx, d.DB, *d.authority); err == nil {
				rows, err = d.DB.QueryContext(ctx, query, args...)
			}
		} else {
			tx, err = d.BeginTx(ctx, nil)
			if err == nil {
				rows, err = tx.QueryContext(ctx, query, args...)
			}
		}
	} else {
		rows, err = d.DB.QueryContext(ctx, query, args...)
	}
	if err != nil {
		if tx != nil {
			_ = tx.Rollback()
		}
		d.observeRead(err)
		return nil, err
	}
	return &Rows{Rows: rows, tx: tx, observe: d.observeRead}, nil
}
func (d *DB) QueryRow(query string, args ...any) *Row {
	return d.QueryRowContext(d.defaultContext(), query, args...)
}
func (d *DB) QueryRowContext(ctx context.Context, query string, args ...any) *Row {
	if d.readTx != nil {
		return &Row{row: d.readTx.QueryRowContext(d.readCtx, query, args...), observe: func(err error) {
			if err != nil && err != sql.ErrNoRows {
				d.readErrors = append(d.readErrors, err)
			}
		}}
	}
	if d.authority != nil {
		if sqlIsReadOnly(query) {
			if err := CheckWriteAuthorityReadOnly(ctx, d.DB, *d.authority); err != nil {
				return &Row{err: err}
			}
			return &Row{row: d.DB.QueryRowContext(ctx, query, args...)}
		}
		tx, err := d.BeginTx(ctx, nil)
		if err != nil {
			return &Row{err: err}
		}
		return &Row{row: tx.QueryRowContext(ctx, query, args...), tx: tx}
	}
	return &Row{row: d.DB.QueryRowContext(ctx, query, args...)}
}
func (d *DB) Exec(query string, args ...any) (sql.Result, error) {
	return d.ExecContext(d.defaultContext(), query, args...)
}
func (d *DB) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if d.readTx != nil {
		return d.readTx.ExecContext(d.readCtx, query, args...)
	}
	if d.authority != nil {
		tx, err := d.BeginTx(ctx, nil)
		if err != nil {
			return nil, err
		}
		defer tx.Rollback()
		result, err := tx.ExecContext(ctx, query, args...)
		if err != nil {
			return nil, err
		}
		return result, commitBlackboardTx(tx, "authority_exec")
	}
	return d.DB.ExecContext(ctx, query, args...)
}
func (d *DB) Begin() (*sql.Tx, error) { return d.BeginTx(d.defaultContext(), nil) }
func (d *DB) BeginTx(ctx context.Context, options *sql.TxOptions) (*sql.Tx, error) {
	if d.readTx != nil {
		return nil, errors.New("cannot write or nest a transaction in a read snapshot")
	}
	tx, err := d.DB.BeginTx(ctx, options)
	if err != nil {
		return nil, err
	}
	if d.authority != nil {
		if err := CheckWriteAuthorityTx(ctx, tx, *d.authority); err != nil {
			_ = tx.Rollback()
			return nil, err
		}
	}
	return tx, nil
}

// Context-bound views share the pool but never copy or own its instance lock.
// An existing read snapshot already carries its own context and transaction.
func (d *DB) WithContext(ctx context.Context) *DB {
	if d.readTx != nil {
		return d
	}
	return &DB{DB: d.DB, authority: d.authority, queryCtx: ctx}
}
func (d *DB) defaultContext() context.Context {
	if d.queryCtx != nil {
		return d.queryCtx
	}
	return context.Background()
}
