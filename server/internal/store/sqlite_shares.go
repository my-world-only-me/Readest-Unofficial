package store

import (
	"context"
	"database/sql"
	"fmt"
)

// Share persistence for SQLite.

func (s *SqliteStore) CreateShare(ctx context.Context, row ShareRow) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO shares (token,user_id,book_hash,title,author,format,cfi,created_at,expires_at,revoked_at,downloads)
		 VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
		row.Token, row.UserID, row.BookHash, row.Title, row.Author, row.Format,
		row.CFI, row.CreatedAt, row.ExpiresAt, nullIfEmptyString(row.RevokedAt), row.Downloads)
	if err != nil {
		return fmt.Errorf("create share: %w", err)
	}
	return nil
}

func (s *SqliteStore) GetShare(ctx context.Context, token string) (*ShareRow, error) {
	return s.scanShare(ctx,
		`SELECT token,user_id,book_hash,title,author,format,cfi,created_at,expires_at,revoked_at,downloads
		 FROM shares WHERE token=?`, token)
}

func (s *SqliteStore) ListShares(ctx context.Context, userID string) ([]ShareRow, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT token,user_id,book_hash,title,author,format,cfi,created_at,expires_at,revoked_at,downloads
		 FROM shares WHERE user_id=? ORDER BY created_at DESC`, userID)
	if err != nil {
		return nil, fmt.Errorf("list shares: %w", err)
	}
	defer rows.Close()
	var out []ShareRow
	for rows.Next() {
		r, err := scanShareRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

func (s *SqliteStore) RevokeShare(ctx context.Context, userID, token, revokedAt string) error {
	// user_id is in the predicate, not just the token: a token from another
	// account must not be revocable.
	_, err := s.db.ExecContext(ctx,
		`UPDATE shares SET revoked_at=? WHERE token=? AND user_id=? AND revoked_at IS NULL`,
		revokedAt, token, userID)
	if err != nil {
		return fmt.Errorf("revoke share: %w", err)
	}
	return nil
}

func (s *SqliteStore) IncrementShareDownloads(ctx context.Context, token string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE shares SET downloads=downloads+1 WHERE token=?`, token)
	return err
}

func (s *SqliteStore) DeleteExpiredShares(ctx context.Context, before string) (int64, error) {
	// Only unrevoked, expired rows: a revoked share is kept so its owner still sees
	// it in the list as revoked rather than having it vanish.
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM shares WHERE expires_at < ? AND revoked_at IS NULL`, before)
	if err != nil {
		return 0, fmt.Errorf("delete expired shares: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

func (s *SqliteStore) scanShare(ctx context.Context, query string, args ...interface{}) (*ShareRow, error) {
	row := s.db.QueryRowContext(ctx, query, args...)
	r, err := scanShareRow(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return r, err
}

// shareScanner is the shared SELECT shape.
type shareScanner interface {
	Scan(dest ...interface{}) error
}

func scanShareRow(sc shareScanner) (*ShareRow, error) {
	var r ShareRow
	var revoked sql.NullString
	if err := sc.Scan(&r.Token, &r.UserID, &r.BookHash, &r.Title, &r.Author, &r.Format,
		&r.CFI, &r.CreatedAt, &r.ExpiresAt, &revoked, &r.Downloads); err != nil {
		return nil, err
	}
	r.RevokedAt = revoked.String
	return &r, nil
}

// nullIfEmptyString keeps an absent timestamp NULL rather than "".
func nullIfEmptyString(s string) interface{} {
	if s == "" {
		return nil
	}
	return s
}

var _ ShareStore = (*SqliteStore)(nil)
