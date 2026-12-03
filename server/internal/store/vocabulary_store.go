package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
)

// PullVocabulary returns one keyset page ordered by (updated_at, id).
//
// The cursor is a pair, not a single timestamp: a batch push stamps one
// updated_at for the whole batch, so a page boundary can fall inside a run of
// rows sharing a timestamp. A strict `updated_at >` would skip the rest of that
// run; the id breaks the tie.
func (s *SqliteStore) PullVocabulary(ctx context.Context, userID, sinceTs, sinceID string, limit int) ([]VocabularyRow, error) {
	if limit <= 0 {
		limit = 1000
	}
	query := `SELECT id,updated_at,data FROM vocabulary WHERE user_id=?`
	args := []interface{}{userID}
	if sinceTs != "" {
		if sinceID != "" {
			query += ` AND (updated_at > ? OR (updated_at = ? AND id > ?))`
			args = append(args, sinceTs, sinceTs, sinceID)
		} else {
			query += ` AND updated_at > ?`
			args = append(args, sinceTs)
		}
	}
	query += ` ORDER BY updated_at ASC, id ASC LIMIT ?`
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []VocabularyRow
	for rows.Next() {
		var r VocabularyRow
		var data string
		if err := rows.Scan(&r.ID, &r.UpdatedAt, &data); err != nil {
			return nil, err
		}
		r.UserID = userID
		r.Data = []byte(data)
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetVocabularyRows loads the stored rows for the given ids.
func (s *SqliteStore) GetVocabularyRows(ctx context.Context, userID string, ids []string) ([]VocabularyRow, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	placeholders := make([]string, len(ids))
	args := make([]interface{}, 0, len(ids)+1)
	args = append(args, userID)
	for i, id := range ids {
		placeholders[i] = "?"
		args = append(args, id)
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id,updated_at,data FROM vocabulary WHERE user_id=? AND id IN (`+
			strings.Join(placeholders, ",")+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []VocabularyRow
	for rows.Next() {
		var r VocabularyRow
		var data string
		if err := rows.Scan(&r.ID, &r.UpdatedAt, &data); err != nil {
			return nil, err
		}
		r.UserID = userID
		r.Data = []byte(data)
		out = append(out, r)
	}
	return out, rows.Err()
}

// UpsertVocabulary writes merged rows in one transaction.
func (s *SqliteStore) UpsertVocabulary(ctx context.Context, rows []VocabularyRow) error {
	if len(rows) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, r := range rows {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO vocabulary (user_id,id,lang,word_key,word,state,hint,occurrences,created_at,modified_at,deleted_at,updated_at,data)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT(user_id,id) DO UPDATE SET
				lang=excluded.lang, word_key=excluded.word_key, word=excluded.word,
				state=excluded.state, hint=excluded.hint, occurrences=excluded.occurrences,
				created_at=excluded.created_at, modified_at=excluded.modified_at,
				deleted_at=excluded.deleted_at, updated_at=excluded.updated_at, data=excluded.data`,
			r.UserID, r.ID, r.Lang, r.WordKey, r.Word, r.State,
			nullableStringPtr(stringOrEmpty(r.Hint)), string(r.Occurrences),
			r.CreatedAt, r.ModifiedAt, r.DeletedAt, r.UpdatedAt, string(r.Data)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func stringOrEmpty(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// DeleteVocabulary removes every word of an account.
func (s *SqliteStore) DeleteVocabulary(ctx context.Context, userID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM vocabulary WHERE user_id=?`, userID)
	return err
}

// PgStore equivalents.

// PullVocabulary returns one keyset page ordered by (updated_at, id).
func (s *PostgresStore) PullVocabulary(ctx context.Context, userID, sinceTs, sinceID string, limit int) ([]VocabularyRow, error) {
	if limit <= 0 {
		limit = 1000
	}
	query := `SELECT id,updated_at,data FROM vocabulary WHERE user_id=$1`
	args := []interface{}{userID}
	if sinceTs != "" {
		if sinceID != "" {
			query += ` AND (updated_at > $2 OR (updated_at = $2 AND id > $3))`
			args = append(args, sinceTs, sinceID)
		} else {
			query += ` AND updated_at > $2`
			args = append(args, sinceTs)
		}
	}
	query += ` ORDER BY updated_at ASC, id ASC LIMIT $` + itoa(len(args)+1)
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []VocabularyRow
	for rows.Next() {
		var r VocabularyRow
		var data string
		if err := rows.Scan(&r.ID, &r.UpdatedAt, &data); err != nil {
			return nil, err
		}
		r.UserID = userID
		r.Data = []byte(data)
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetVocabularyRows loads the stored rows for the given ids.
func (s *PostgresStore) GetVocabularyRows(ctx context.Context, userID string, ids []string) ([]VocabularyRow, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	placeholders := make([]string, len(ids))
	args := make([]interface{}, 0, len(ids)+1)
	args = append(args, userID)
	for i, id := range ids {
		placeholders[i] = "$" + itoa(len(args)+1)
		args = append(args, id)
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id,updated_at,data FROM vocabulary WHERE user_id=$1 AND id IN (`+
			strings.Join(placeholders, ",")+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []VocabularyRow
	for rows.Next() {
		var r VocabularyRow
		var data string
		if err := rows.Scan(&r.ID, &r.UpdatedAt, &data); err != nil {
			return nil, err
		}
		r.UserID = userID
		r.Data = []byte(data)
		out = append(out, r)
	}
	return out, rows.Err()
}

// UpsertVocabulary writes merged rows in one transaction.
func (s *PostgresStore) UpsertVocabulary(ctx context.Context, rows []VocabularyRow) error {
	if len(rows) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, r := range rows {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO vocabulary (user_id,id,lang,word_key,word,state,hint,occurrences,created_at,modified_at,deleted_at,updated_at,data)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)
			ON CONFLICT(user_id,id) DO UPDATE SET
				lang=EXCLUDED.lang, word_key=EXCLUDED.word_key, word=EXCLUDED.word,
				state=EXCLUDED.state, hint=EXCLUDED.hint, occurrences=EXCLUDED.occurrences,
				created_at=EXCLUDED.created_at, modified_at=EXCLUDED.modified_at,
				deleted_at=EXCLUDED.deleted_at, updated_at=EXCLUDED.updated_at, data=EXCLUDED.data`,
			r.UserID, r.ID, r.Lang, r.WordKey, r.Word, r.State,
			nullableStringPtr(stringOrEmpty(r.Hint)), string(r.Occurrences),
			r.CreatedAt, r.ModifiedAt, r.DeletedAt, r.UpdatedAt, string(r.Data)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// DeleteVocabulary removes every word of an account.
func (s *PostgresStore) DeleteVocabulary(ctx context.Context, userID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM vocabulary WHERE user_id=$1`, userID)
	return err
}

// ensureReferences keeps the imports honest for both implementations.
var (
	_ = json.Marshal
	_ = sql.ErrNoRows
)
