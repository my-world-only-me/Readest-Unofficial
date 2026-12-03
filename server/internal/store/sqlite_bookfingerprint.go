package store

import (
	"context"
	"database/sql"
	"fmt"
)

// Book-fingerprint persistence for SQLite.

func (s *SqliteStore) SaveBookFingerprint(ctx context.Context, userID, key, fingerprint string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO book_fingerprints (user_id, fingerprint, file_key, created_at)
		 VALUES (?,?,?,datetime('now'))
		 ON CONFLICT(user_id, file_key) DO UPDATE SET fingerprint = excluded.fingerprint`,
		userID, fingerprint, key)
	if err != nil {
		return fmt.Errorf("save book fingerprint: %w", err)
	}
	return nil
}

func (s *SqliteStore) FindBookByFingerprint(ctx context.Context, userID, fingerprint string) (string, error) {
	var key string
	err := s.db.QueryRowContext(ctx,
		`SELECT file_key FROM book_fingerprints
		 WHERE user_id = ? AND fingerprint = ?
		 ORDER BY created_at LIMIT 1`,
		userID, fingerprint).Scan(&key)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("find book by fingerprint: %w", err)
	}
	return key, nil
}

func (s *SqliteStore) DeleteBookFingerprint(ctx context.Context, userID, key string) error {
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM book_fingerprints WHERE user_id = ? AND file_key = ?`, userID, key)
	return err
}

var _ BookFingerprintStore = (*SqliteStore)(nil)
