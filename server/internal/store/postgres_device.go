package store

import (
	"context"
	"database/sql"
	"fmt"
)

// Device-code persistence for PostgreSQL. Mirrors the SQLite implementation,
// including the delete-on-claim that makes the grant single-use.

func (s *PostgresStore) CreateDeviceCode(ctx context.Context, row DeviceCodeRow) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO device_codes (device_code_hash,user_code,user_id,username,expires_at,created_at)
		 VALUES ($1,$2,$3,$4,$5,$6)`,
		row.DeviceCodeHash, row.UserCode, nullIfEmptyString(row.UserID),
		nullIfEmptyString(row.Username), row.ExpiresAt, row.CreatedAt)
	if err != nil {
		return fmt.Errorf("create device code: %w", err)
	}
	return nil
}

func (s *PostgresStore) ApproveDeviceCode(ctx context.Context, userCode, userID, username, now string) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE device_codes SET user_id=$1, username=$2
		 WHERE user_code=$3 AND user_id IS NULL AND expires_at > $4`,
		userID, username, userCode, now)
	if err != nil {
		return false, fmt.Errorf("approve device code: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *PostgresStore) ClaimDeviceCode(ctx context.Context, deviceCodeHash, now string) (*DeviceCodeRow, error) {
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
		 WHERE device_code_hash=$1 AND user_id IS NOT NULL AND expires_at > $2`,
		deviceCodeHash, now).
		Scan(&row.DeviceCodeHash, &row.UserCode, &uid, &uname, &row.ExpiresAt, &row.CreatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("claim device code: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM device_codes WHERE device_code_hash=$1`, deviceCodeHash); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	row.UserID = uid.String
	row.Username = uname.String
	return &row, nil
}

func (s *PostgresStore) DeleteExpiredDeviceCodes(ctx context.Context, now string) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM device_codes WHERE expires_at <= $1`, now)
	if err != nil {
		return 0, fmt.Errorf("delete expired device codes: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

var _ DeviceCodeStore = (*PostgresStore)(nil)
