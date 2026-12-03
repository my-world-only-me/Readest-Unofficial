package store

import (
	"context"
	"fmt"
	"strings"
)

// Sign-in device tracking for the PostgreSQL backend.
//
// Mirrors the SQLite implementation, including the user_id guard on deletes: a
// session id belonging to another account must never be deletable.

func (s *PostgresStore) CreateSession(ctx context.Context, row SessionRow) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO user_sessions (id,user_id,user_agent,created_at,last_active_at)
		 VALUES ($1,$2,$3,$4,$5)
		 ON CONFLICT (id) DO UPDATE SET last_active_at=EXCLUDED.last_active_at`,
		row.ID, row.UserID, row.UserAgent, row.CreatedAt, row.LastActiveAt)
	if err != nil {
		return fmt.Errorf("create session: %w", err)
	}
	return nil
}

func (s *PostgresStore) TouchSession(ctx context.Context, id, lastActiveAt string) error {
	if id == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx,
		`UPDATE user_sessions SET last_active_at=$1 WHERE id=$2`, lastActiveAt, id)
	return err
}

func (s *PostgresStore) ListSessions(ctx context.Context, userID string) ([]SessionRow, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id,user_id,user_agent,created_at,last_active_at
		 FROM user_sessions WHERE user_id=$1 ORDER BY last_active_at DESC`, userID)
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

func (s *PostgresStore) DeleteSessions(ctx context.Context, userID string, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	placeholders := make([]string, len(ids))
	args := make([]interface{}, 0, len(ids)+1)
	args = append(args, userID)
	for i, id := range ids {
		placeholders[i] = fmt.Sprintf("$%d", i+2)
		args = append(args, id)
	}
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM user_sessions WHERE user_id=$1 AND id IN (`+
			strings.Join(placeholders, ",")+`)`, args...)
	if err != nil {
		return fmt.Errorf("delete sessions: %w", err)
	}
	return nil
}

func (s *PostgresStore) DeleteOtherSessions(ctx context.Context, userID, keepID string) error {
	var err error
	if keepID == "" {
		_, err = s.db.ExecContext(ctx, `DELETE FROM user_sessions WHERE user_id=$1`, userID)
	} else {
		_, err = s.db.ExecContext(ctx,
			`DELETE FROM user_sessions WHERE user_id=$1 AND id<>$2`, userID, keepID)
	}
	if err != nil {
		return fmt.Errorf("delete other sessions: %w", err)
	}
	return nil
}

// sessionStore assertion keeps the PostgreSQL implementation honest.
var _ SessionStore = (*PostgresStore)(nil)
