package store

import (
	"context"
	"database/sql"
	"fmt"
)

// Translation-usage persistence for SQLite.

func (s *SqliteStore) AddTranslationChars(ctx context.Context, userID, day string, chars int64) (int64, error) {
	// UPSERT with `chars + excluded.chars` in one statement: the database applies
	// the addition, so concurrent requests cannot both read the old total.
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO translation_usage (user_id, day, chars)
		 VALUES (?,?,?)
		 ON CONFLICT(user_id, day) DO UPDATE SET chars = chars + excluded.chars`,
		userID, day, chars)
	if err != nil {
		return 0, fmt.Errorf("add translation chars: %w", err)
	}
	return s.GetTranslationChars(ctx, userID, day)
}

func (s *SqliteStore) GetTranslationChars(ctx context.Context, userID, day string) (int64, error) {
	var n int64
	err := s.db.QueryRowContext(ctx,
		`SELECT chars FROM translation_usage WHERE user_id=? AND day=?`, userID, day).Scan(&n)
	if err == sql.ErrNoRows {
		// No row yet is 0 characters used, which is not a failure.
		return 0, nil
	}
	if err != nil {
		// A real database error must surface: reporting 0 would silently reset the
		// quota on any outage.
		return 0, fmt.Errorf("get translation chars: %w", err)
	}
	return n, nil
}

func (s *SqliteStore) DeleteTranslationUsage(ctx context.Context, userID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM translation_usage WHERE user_id=?`, userID)
	return err
}

var _ TranslationUsageStore = (*SqliteStore)(nil)
