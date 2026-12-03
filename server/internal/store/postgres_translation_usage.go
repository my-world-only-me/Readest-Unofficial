package store

import (
	"context"
	"database/sql"
	"fmt"
)

// Translation-usage persistence for PostgreSQL. Mirrors SQLite: the increment
// happens in one statement so concurrent requests cannot both pass the limit.

func (s *PostgresStore) AddTranslationChars(ctx context.Context, userID, day string, chars int64) (int64, error) {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO translation_usage (user_id, day, chars)
		 VALUES ($1,$2,$3)
		 ON CONFLICT (user_id, day) DO UPDATE SET chars = translation_usage.chars + EXCLUDED.chars`,
		userID, day, chars)
	if err != nil {
		return 0, fmt.Errorf("add translation chars: %w", err)
	}
	return s.GetTranslationChars(ctx, userID, day)
}

func (s *PostgresStore) GetTranslationChars(ctx context.Context, userID, day string) (int64, error) {
	var n int64
	err := s.db.QueryRowContext(ctx,
		`SELECT chars FROM translation_usage WHERE user_id=$1 AND day=$2`, userID, day).Scan(&n)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("get translation chars: %w", err)
	}
	return n, nil
}

func (s *PostgresStore) DeleteTranslationUsage(ctx context.Context, userID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM translation_usage WHERE user_id=$1`, userID)
	return err
}

var _ TranslationUsageStore = (*PostgresStore)(nil)
