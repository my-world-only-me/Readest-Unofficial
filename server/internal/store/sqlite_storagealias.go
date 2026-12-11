package store

import (
	"context"
	"database/sql"
	"fmt"
)

// Storage-alias persistence for SQLite.

func (s *SqliteStore) SaveStorageAlias(ctx context.Context, userID, logicalKey, physicalKey string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO storage_aliases (user_id, logical_key, physical_key, created_at)
		 VALUES (?,?,?,datetime('now'))
		 ON CONFLICT(user_id, logical_key) DO UPDATE SET physical_key = excluded.physical_key`,
		userID, logicalKey, physicalKey)
	if err != nil {
		return fmt.Errorf("save storage alias: %w", err)
	}
	return nil
}

func (s *SqliteStore) ResolveStorageAlias(ctx context.Context, userID, logicalKey string) (string, error) {
	var physical string
	err := s.db.QueryRowContext(ctx,
		`SELECT physical_key FROM storage_aliases
		 WHERE user_id = ? AND logical_key = ?`,
		userID, logicalKey).Scan(&physical)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("resolve storage alias: %w", err)
	}
	return physical, nil
}

func (s *SqliteStore) ReverseStorageAlias(ctx context.Context, userID, physicalKey string) (string, error) {
	var logical string
	err := s.db.QueryRowContext(ctx,
		`SELECT logical_key FROM storage_aliases
		 WHERE user_id = ? AND physical_key = ?`,
		userID, physicalKey).Scan(&logical)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("reverse storage alias: %w", err)
	}
	return logical, nil
}

func (s *SqliteStore) DeleteStorageAlias(ctx context.Context, userID, logicalKey string) error {
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM storage_aliases WHERE user_id = ? AND logical_key = ?`, userID, logicalKey)
	return err
}

var _ StorageAliasStore = (*SqliteStore)(nil)
