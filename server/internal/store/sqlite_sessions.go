package store

import (
	"context"
	"fmt"
	"strings"
)

// Sign-in device tracking for the SQLite backend.

func (s *SqliteStore) CreateSession(ctx context.Context, row SessionRow) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO user_sessions (id,user_id,user_agent,created_at,last_active_at)
		 VALUES (?,?,?,?,?)
		 ON CONFLICT(id) DO UPDATE SET last_active_at=excluded.last_active_at`,
		row.ID, row.UserID, row.UserAgent, row.CreatedAt, row.LastActiveAt)
	if err != nil {
		return fmt.Errorf("create session: %w", err)
	}
	return nil
}

// TouchSession updates the last-seen time. An unknown id is not an error: tokens
// issued before this table existed must keep working.
func (s *SqliteStore) TouchSession(ctx context.Context, id, lastActiveAt string) error {
	if id == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx,
		`UPDATE user_sessions SET last_active_at=? WHERE id=?`, lastActiveAt, id)
	return err
}

func (s *SqliteStore) ListSessions(ctx context.Context, userID string) ([]SessionRow, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id,user_id,user_agent,created_at,last_active_at
		 FROM user_sessions WHERE user_id=? ORDER BY last_active_at DESC`, userID)
	if err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}
	defer rows.Close()
	var out []SessionRow
	for rows.Next() {
		var r SessionRow
		if err := rows.Scan(&r.ID, &r.UserID, &r.UserAgent, &r.CreatedAt, &r.LastActiveAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *SqliteStore) DeleteSessions(ctx context.Context, userID string, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	// user_id is in the WHERE clause, not just the id list: a session id from
	// another account must not be deletable.
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := make([]interface{}, 0, len(ids)+1)
	args = append(args, userID)
	for _, id := range ids {
		args = append(args, id)
	}
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM user_sessions WHERE user_id=? AND id IN (`+placeholders+`)`, args...)
	if err != nil {
		return fmt.Errorf("delete sessions: %w", err)
	}
	return nil
}

func (s *SqliteStore) DeleteOtherSessions(ctx context.Context, userID, keepID string) error {
	var err error
	if keepID == "" {
		_, err = s.db.ExecContext(ctx, `DELETE FROM user_sessions WHERE user_id=?`, userID)
	} else {
		_, err = s.db.ExecContext(ctx,
			`DELETE FROM user_sessions WHERE user_id=? AND id<>?`, userID, keepID)
	}
	if err != nil {
		return fmt.Errorf("delete other sessions: %w", err)
	}
	return nil
}

// sessionStore assertion keeps the SQLite implementation honest.
var _ SessionStore = (*SqliteStore)(nil)
