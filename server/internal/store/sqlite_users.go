package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// CreateUser inserts an account.
func (s *SqliteStore) CreateUser(ctx context.Context, u UserRow) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO users (id,email,password_hash,plan,display_name,avatar_url,created_at,updated_at)
		VALUES (?,?,?,?,?,?,?,?)`,
		u.ID, u.Email, u.PasswordHash, u.Plan, u.DisplayName, u.AvatarURL, u.CreatedAt, u.UpdatedAt)
	return mapUserInsertError(err)
}

// CreateFirstUser inserts an account only when the table is still empty.
//
// The emptiness check and the insert share one transaction: two simultaneous
// "claim this server" requests must not both succeed and leave a deployment with
// two owners.
func (s *SqliteStore) CreateFirstUser(ctx context.Context, u UserRow) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return ErrUserExists
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO users (id,email,password_hash,plan,display_name,avatar_url,created_at,updated_at)
		VALUES (?,?,?,?,?,?,?,?)`,
		u.ID, u.Email, u.PasswordHash, u.Plan, u.DisplayName, u.AvatarURL, u.CreatedAt, u.UpdatedAt); err != nil {
		return mapUserInsertError(err)
	}
	return tx.Commit()
}

func (s *SqliteStore) GetUserByID(ctx context.Context, id string) (*UserRow, error) {
	return s.scanUser(ctx, `SELECT id,email,password_hash,plan,display_name,avatar_url,created_at,updated_at FROM users WHERE id=?`, id)
}

func (s *SqliteStore) GetUserByEmail(ctx context.Context, email string) (*UserRow, error) {
	return s.scanUser(ctx, `SELECT id,email,password_hash,plan,display_name,avatar_url,created_at,updated_at FROM users WHERE email=?`, email)
}

func (s *SqliteStore) scanUser(ctx context.Context, query string, arg interface{}) (*UserRow, error) {
	var u UserRow
	err := s.db.QueryRowContext(ctx, query, arg).
		Scan(&u.ID, &u.Email, &u.PasswordHash, &u.Plan, &u.DisplayName, &u.AvatarURL, &u.CreatedAt, &u.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &u, nil
}

func (s *SqliteStore) CountUsers(ctx context.Context) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

func (s *SqliteStore) UpdateUserPassword(ctx context.Context, id, passwordHash, updatedAt string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE users SET password_hash=?, updated_at=? WHERE id=?`, passwordHash, updatedAt, id)
	return err
}

func (s *SqliteStore) UpdateUserEmail(ctx context.Context, id, email, updatedAt string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE users SET email=?, updated_at=? WHERE id=?`, email, updatedAt, id)
	return mapUserInsertError(err)
}

// UpdateDisplayName sets the nickname.
func (s *SqliteStore) UpdateDisplayName(ctx context.Context, id, displayName string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE users SET display_name=? WHERE id=?`, displayName, id)
	return err
}

// UpdateAvatarURL sets the avatar image URL.
func (s *SqliteStore) UpdateAvatarURL(ctx context.Context, id, avatarURL string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE users SET avatar_url=? WHERE id=?`, avatarURL, id)
	return err
}

// DeleteUserLibrary erases the account's synced library but keeps the account.
//
// Uploaded files are not rows here; the client's own per-book purge removes them
// through /api/storage/purge, and replica rows are settings rather than library
// content, so they are left alone.
func (s *SqliteStore) DeleteUserLibrary(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, stmt := range []string{
		`DELETE FROM books WHERE user_id=?`,
		`DELETE FROM notes WHERE user_id=?`,
		`DELETE FROM configs WHERE user_id=?`,
		`DELETE FROM stat_books WHERE user_id=?`,
		`DELETE FROM stat_pages WHERE user_id=?`,
	} {
		if _, err := tx.ExecContext(ctx, stmt, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// DeleteUser removes an account and everything it owns, in one transaction.
//
// Every table is keyed by user_id, so this is the whole footprint apart from the
// uploaded files, which the caller removes through the FileStore.
func (s *SqliteStore) DeleteUser(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	for _, stmt := range []string{
		`DELETE FROM books WHERE user_id=?`,
		`DELETE FROM notes WHERE user_id=?`,
		`DELETE FROM configs WHERE user_id=?`,
		`DELETE FROM stat_books WHERE user_id=?`,
		`DELETE FROM stat_pages WHERE user_id=?`,
		`DELETE FROM replicas WHERE user_id=?`,
		`DELETE FROM replica_keys WHERE user_id=?`,
		`DELETE FROM vocabulary WHERE user_id=?`,
		`DELETE FROM user_identities WHERE user_id=?`,
		// Device rows carry the account id, so deleting the account must take them
		// too — otherwise a later account reusing the id would inherit devices.
		`DELETE FROM user_sessions WHERE user_id=?`,
		`DELETE FROM translation_usage WHERE user_id=?`,
	} {
		if _, err := tx.ExecContext(ctx, stmt, id); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM users WHERE id=?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *SqliteStore) GetIdentity(ctx context.Context, provider, subject string) (*IdentityRow, error) {
	var i IdentityRow
	var email sql.NullString
	err := s.db.QueryRowContext(ctx,
		`SELECT provider,subject,user_id,email,created_at FROM user_identities WHERE provider=? AND subject=?`,
		provider, subject).Scan(&i.Provider, &i.Subject, &i.UserID, &email, &i.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	i.Email = email.String
	return &i, nil
}

func (s *SqliteStore) CreateIdentity(ctx context.Context, i IdentityRow) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO user_identities (provider,subject,user_id,email,created_at)
		VALUES (?,?,?,?,?)`,
		i.Provider, i.Subject, i.UserID, nullableStringPtr(i.Email), i.CreatedAt)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return ErrIdentityExists
		}
		return err
	}
	return nil
}

func (s *SqliteStore) ListIdentities(ctx context.Context, userID string) ([]IdentityRow, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT provider,subject,email,created_at FROM user_identities WHERE user_id=? ORDER BY created_at ASC`,
		userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []IdentityRow
	for rows.Next() {
		i := IdentityRow{UserID: userID}
		var email sql.NullString
		if err := rows.Scan(&i.Provider, &i.Subject, &email, &i.CreatedAt); err != nil {
			return nil, err
		}
		i.Email = email.String
		out = append(out, i)
	}
	return out, rows.Err()
}

func (s *SqliteStore) DeleteIdentity(ctx context.Context, provider, subject string) error {
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM user_identities WHERE provider=? AND subject=?`, provider, subject)
	return err
}

// mapUserInsertError turns a uniqueness violation into the sentinel the handler
// expects. The check is on the driver message because SQLite has no typed
// constraint error; "UNIQUE constraint failed" is stable across versions.
func mapUserInsertError(err error) error {
	if err == nil {
		return nil
	}
	if strings.Contains(strings.ToLower(err.Error()), "unique") {
		return ErrUserExists
	}
	return err
}

// nullableStringPtr stores an absent value as NULL rather than "".
func nullableStringPtr(s string) interface{} {
	if s == "" {
		return nil
	}
	return s
}
