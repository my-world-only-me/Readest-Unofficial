package store

import (
	"context"
	"database/sql"
	"fmt"
)

// Share persistence for PostgreSQL. Mirrors the SQLite implementation.

func (s *PostgresStore) CreateShare(ctx context.Context, row ShareRow) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO shares (token,user_id,book_hash,title,author,format,cfi,created_at,expires_at,revoked_at,downloads)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
		row.Token, row.UserID, row.BookHash, row.Title, row.Author, row.Format,
		row.CFI, row.CreatedAt, row.ExpiresAt, nullIfEmptyString(row.RevokedAt), row.Downloads)
	if err != nil {
		return fmt.Errorf("create share: %w", err)
	}
	return nil
}

func (s *PostgresStore) GetShare(ctx context.Context, token string) (*ShareRow, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT token,user_id,book_hash,title,author,format,cfi,created_at,expires_at,revoked_at,downloads
		 FROM shares WHERE token=$1`, token)
	r, err := scanShareRow(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return r, err
}

func (s *PostgresStore) ListShares(ctx context.Context, userID string) ([]ShareRow, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT token,user_id,book_hash,title,author,format,cfi,created_at,expires_at,revoked_at,downloads
		 FROM shares WHERE user_id=$1 ORDER BY created_at DESC`, userID)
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

func (s *PostgresStore) RevokeShare(ctx context.Context, userID, token, revokedAt string) error {
	// user_id is in the predicate, so a token from another account is untouchable.
	_, err := s.db.ExecContext(ctx,
		`UPDATE shares SET revoked_at=$1 WHERE token=$2 AND user_id=$3 AND revoked_at IS NULL`,
		revokedAt, token, userID)
	if err != nil {
		return fmt.Errorf("revoke share: %w", err)
	}
	return nil
}

func (s *PostgresStore) IncrementShareDownloads(ctx context.Context, token string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE shares SET downloads=downloads+1 WHERE token=$1`, token)
	return err
}

func (s *PostgresStore) DeleteExpiredShares(ctx context.Context, before string) (int64, error) {
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM shares WHERE expires_at < $1 AND revoked_at IS NULL`, before)
	if err != nil {
		return 0, fmt.Errorf("delete expired shares: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

var _ ShareStore = (*PostgresStore)(nil)
