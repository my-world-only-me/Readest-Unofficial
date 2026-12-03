package store

import (
	"context"
	"database/sql"
	"fmt"
)

// Device-code persistence for SQLite.

func (s *SqliteStore) CreateDeviceCode(ctx context.Context, row DeviceCodeRow) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO device_codes (device_code_hash,user_code,user_id,username,expires_at,created_at)
		 VALUES (?,?,?,?,?,?)`,
		row.DeviceCodeHash, row.UserCode, nullIfEmptyString(row.UserID),
		nullIfEmptyString(row.Username), row.ExpiresAt, row.CreatedAt)
	if err != nil {
		return fmt.Errorf("create device code: %w", err)
	}
	return nil
}

func (s *SqliteStore) ApproveDeviceCode(ctx context.Context, userCode, userID, username, now string) (bool, error) {
	// Only a pending, unexpired code can be approved: `user_id IS NULL` keeps a
	// second approval from rebinding a code that already belongs to someone.
	res, err := s.db.ExecContext(ctx,
		`UPDATE device_codes SET user_id=?, username=?
		 WHERE user_code=? AND user_id IS NULL AND expires_at > ?`,
		userID, username, userCode, now)
	if err != nil {
		return false, fmt.Errorf("approve device code: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *SqliteStore) ClaimDeviceCode(ctx context.Context, deviceCodeHash, now string) (*DeviceCodeRow, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var row DeviceCodeRow
	var uid, uname sql.NullString
	err = tx.QueryRowContext(ctx,
		`SELECT device_code_hash,user_code,user_id,username,expires_at,created_at
		 FROM device_codes
		 WHERE device_code_hash=? AND user_id IS NOT NULL AND expires_at > ?`,
		deviceCodeHash, now).
		Scan(&row.DeviceCodeHash, &row.UserCode, &uid, &uname, &row.ExpiresAt, &row.CreatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("claim device code: %w", err)
	}
	// Deleting inside the transaction is what makes the claim exclusive: two
	// concurrent polls race on the delete, and only one gets a row.
	if _, err := tx.ExecContext(ctx, `DELETE FROM device_codes WHERE device_code_hash=?`, deviceCodeHash); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	row.UserID = uid.String
	row.Username = uname.String
	return &row, nil
}

func (s *SqliteStore) DeleteExpiredDeviceCodes(ctx context.Context, now string) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM device_codes WHERE expires_at <= ?`, now)
	if err != nil {
		return 0, fmt.Errorf("delete expired device codes: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

var _ DeviceCodeStore = (*SqliteStore)(nil)
