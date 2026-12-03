package store

import (
	"context"
	"database/sql"
	"fmt"
)

// Book-fingerprint persistence for PostgreSQL. Mirrors SQLite.

func (s *PostgresStore) SaveBookFingerprint(ctx context.Context, userID, key, fingerprint string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO book_fingerprints (user_id, fingerprint, file_key, created_at)
		 VALUES ($1,$2,$3,now()::text)
		 ON CONFLICT (user_id, file_key) DO UPDATE SET fingerprint = EXCLUDED.fingerprint`,
		userID, fingerprint, key)
	if err != nil {
		return fmt.Errorf("save book fingerprint: %w", err)
	}
	return nil
}

func (s *PostgresStore) FindBookByFingerprint(ctx context.Context, userID, fingerprint string) (string, error) {
	var key string
	err := s.db.QueryRowContext(ctx,
		`SELECT file_key FROM book_fingerprints
		 WHERE user_id = $1 AND fingerprint = $2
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

func (s *PostgresStore) DeleteBookFingerprint(ctx context.Context, userID, key string) error {
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM book_fingerprints WHERE user_id = $1 AND file_key = $2`, userID, key)
	return err
}

var _ BookFingerprintStore = (*PostgresStore)(nil)
