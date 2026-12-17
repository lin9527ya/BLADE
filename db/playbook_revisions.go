package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// PlaybookRevision is a frozen copy of a card before a content overwrite.
// attack_playbooks.revision only counts edits; this table keeps the actual text
// so a bad distillation cannot silently replace a verified card forever.
type PlaybookRevision struct {
	ID             int64               `json:"id"`
	PlaybookID     int64               `json:"playbook_id"`
	Revision       int                 `json:"revision"`
	Fingerprint    PlaybookFingerprint `json:"fingerprint"`
	FingerprintKey string              `json:"fingerprint_key"`
	TechniqueKey   string              `json:"technique_key"`
	Title          string              `json:"title"`
	Summary        string              `json:"summary"`
	Steps          string              `json:"steps"`
	Evidence       string              `json:"evidence"`
	Confidence     string              `json:"confidence"`
	CardKind       string              `json:"card_kind,omitempty"`
	Barriers       []string            `json:"barriers,omitempty"`
	SourceTaskID   string              `json:"source_task_id,omitempty"`
	SourceNodeID   int64               `json:"source_node_id,omitempty"`
	SourceCompany  string              `json:"source_company,omitempty"`
	Status         string              `json:"status"`
	ArchivedAt     time.Time           `json:"archived_at"`
	ArchivedBy     string              `json:"archived_by,omitempty"`
}

const playbookRevisionCols = `id, playbook_id, revision, fingerprint, fingerprint_key, technique_key,
title, summary, COALESCE(steps,''), COALESCE(evidence,''), confidence,
COALESCE(card_kind,'exploit'), COALESCE(barriers,'[]'::jsonb), COALESCE(source_task_id,''),
source_node_id, COALESCE(source_company,''), status, archived_at, COALESCE(archived_by,'')`

func scanPlaybookRevision(sc interface{ Scan(...any) error }) (*PlaybookRevision, error) {
	var r PlaybookRevision
	var raw, rawBarriers []byte
	if err := sc.Scan(&r.ID, &r.PlaybookID, &r.Revision, &raw, &r.FingerprintKey, &r.TechniqueKey,
		&r.Title, &r.Summary, &r.Steps, &r.Evidence, &r.Confidence, &r.CardKind, &rawBarriers, &r.SourceTaskID,
		&r.SourceNodeID, &r.SourceCompany, &r.Status, &r.ArchivedAt, &r.ArchivedBy); err != nil {
		return nil, err
	}
	r.CardKind = NormalizePlaybookCardKind(r.CardKind)
	r.Barriers = unmarshalPlaybookBarriers(rawBarriers)
	_ = json.Unmarshal(raw, &r.Fingerprint)
	return &r, nil
}

// archivePlaybookTx snapshots the current row into attack_playbook_revisions.
// Caller must hold the row lock (or the upsert advisory lock) and be inside tx.
func archivePlaybookTx(tx *sql.Tx, playbookID int64, by string) error {
	if playbookID <= 0 {
		return nil
	}
	if by == "" {
		by = "auto"
	}
	_, err := archivePlaybookStmt(tx, `WHERE id=$1`, playbookID, by)
	return err
}

func archivePlaybookByKeyTx(tx *sql.Tx, fingerprintKey, techniqueKey, by string) (int64, error) {
	var id int64
	err := tx.QueryRow(`SELECT id FROM attack_playbooks WHERE fingerprint_key=$1 AND technique_key=$2 FOR UPDATE`, fingerprintKey, techniqueKey).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	_, err = archivePlaybookStmt(tx, `WHERE id=$1`, id, by)
	return id, err
}

func archivePlaybookStmt(tx *sql.Tx, where string, arg any, by string) (int64, error) {
	res, err := tx.Exec(`INSERT INTO attack_playbook_revisions
  (playbook_id, revision, fingerprint, fingerprint_key, technique_key, title, summary, steps, evidence,
   confidence, card_kind, barriers, source_task_id, source_node_id, source_company, status, archived_by)
SELECT id, revision, fingerprint, fingerprint_key, technique_key, title, summary, steps, evidence,
       confidence, card_kind, barriers, source_task_id, source_node_id, source_company, status, $2
FROM attack_playbooks `+where, arg, by)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// ListPlaybookRevisions returns archived card contents, newest first.
func (s *AssetStore) ListPlaybookRevisions(playbookID int64, limit int) ([]*PlaybookRevision, error) {
	if playbookID <= 0 {
		return nil, fmt.Errorf("invalid playbook id")
	}
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	rows, err := s.db.Query(`SELECT `+playbookRevisionCols+` FROM attack_playbook_revisions
WHERE playbook_id=$1 ORDER BY revision DESC, id DESC LIMIT $2`, playbookID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*PlaybookRevision{}
	for rows.Next() {
		r, err := scanPlaybookRevision(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// RestorePlaybookRevision writes an old revision back as the current card. The
// current content is archived first, so restoring is itself undoable. Status and
// usage statistics are intentionally not restored: an old text version must not
// silently un-deprecate or un-verify a card.
func (s *AssetStore) RestorePlaybookRevision(playbookID, revisionID int64) (*Playbook, error) {
	if playbookID <= 0 || revisionID <= 0 {
		return nil, fmt.Errorf("invalid playbook revision")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var rev PlaybookRevision
	row := tx.QueryRow(`SELECT `+playbookRevisionCols+` FROM attack_playbook_revisions
WHERE id=$1 AND playbook_id=$2`, revisionID, playbookID)
	r, err := scanPlaybookRevision(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("历史版本不存在")
	}
	if err != nil {
		return nil, err
	}
	rev = *r

	var currentID int64
	if err := tx.QueryRow(`SELECT id FROM attack_playbooks WHERE id=$1 FOR UPDATE`, playbookID).Scan(&currentID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("打法不存在")
		}
		return nil, err
	}
	if err := archivePlaybookTx(tx, playbookID, "restore"); err != nil {
		return nil, err
	}
	rev.Fingerprint = rev.Fingerprint.Normalize()
	rev.Title = SanitizePlaybookText(rev.Title, nil)
	rev.Summary = SanitizePlaybookText(rev.Summary, nil)
	rev.Steps = SanitizePlaybookText(rev.Steps, nil)
	rev.Evidence = SanitizePlaybookText(rev.Evidence, nil)
	rev.Fingerprint.PageTitle = SanitizePlaybookText(rev.Fingerprint.PageTitle, nil)
	rev.CardKind = NormalizePlaybookCardKind(rev.CardKind)
	rev.Barriers = NormalizePlaybookBarriers(rev.Barriers)
	raw, _ := json.Marshal(rev.Fingerprint)
	rawBarriers := marshalPlaybookBarriers(rev.Barriers)
	updated, err := scanPlaybook(tx.QueryRow(`UPDATE attack_playbooks SET
  fingerprint=$2, fingerprint_key=$3, technique_key=$4, title=$5, summary=$6, steps=$7,
  evidence=$8, confidence=$9, card_kind=$10, barriers=$11::jsonb,
  source_task_id=$12, source_node_id=$13, source_company=$14,
  revision=revision+1, updated_at=now()
WHERE id=$1
RETURNING `+playbookCols, playbookID, string(raw), rev.Fingerprint.Key(), rev.TechniqueKey,
		rev.Title, rev.Summary, rev.Steps, rev.Evidence, rev.Confidence, rev.CardKind, rawBarriers,
		rev.SourceTaskID, rev.SourceNodeID, rev.SourceCompany))
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return nil, ErrPlaybookConflict
		}
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return updated, nil
}
