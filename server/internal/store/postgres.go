package store

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

type PostgresStore struct {
	db *sql.DB
}

func NewPostgresStore(dsn string) (*PostgresStore, error) {
	pgxCfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	db := stdlib.OpenDB(*pgxCfg)
	if err := db.Ping(); err != nil {
		return nil, err
	}
	s := &PostgresStore{db: db}
	if err := s.migrate(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *PostgresStore) migrate() error {
	_, err := s.db.Exec(`
		CREATE TABLE IF NOT EXISTS books (
			id TEXT, user_id TEXT, book_hash TEXT, meta_hash TEXT,
			updated_at BIGINT, deleted_at BIGINT, synced_at TEXT, data TEXT,
			PRIMARY KEY (user_id, book_hash)
		);
		CREATE TABLE IF NOT EXISTS notes (
			user_id TEXT, note_id TEXT, updated_at BIGINT, deleted_at BIGINT, data TEXT,
			PRIMARY KEY(user_id, note_id)
		);
		CREATE TABLE IF NOT EXISTS configs (
			user_id TEXT, config_id TEXT, updated_at BIGINT, data TEXT,
			PRIMARY KEY(user_id, config_id)
		);
		CREATE TABLE IF NOT EXISTS stat_books (
			user_id TEXT, book_hash TEXT, title TEXT, authors TEXT, updated_at_ms BIGINT, deleted_at BIGINT,
			PRIMARY KEY(user_id, book_hash)
		);
		CREATE TABLE IF NOT EXISTS stat_pages (
			user_id TEXT, book_hash TEXT, page INTEGER, start_time BIGINT, duration BIGINT, total_pages INTEGER, ext TEXT, updated_at_ms BIGINT, deleted_at BIGINT,
			PRIMARY KEY(user_id, book_hash, page, start_time)
		);
		CREATE TABLE IF NOT EXISTS replicas (
			user_id TEXT, kind TEXT, replica_id TEXT, fields_jsonb TEXT, manifest_jsonb TEXT, deleted_at_ts TEXT, reincarnation TEXT, updated_at_ts TEXT, schema_version INTEGER,
			PRIMARY KEY(user_id, kind, replica_id)
		);
		CREATE TABLE IF NOT EXISTS replica_keys (
			user_id TEXT, salt_id TEXT, alg TEXT, salt TEXT, created_at TEXT,
			PRIMARY KEY(user_id, salt_id)
		);
		CREATE TABLE IF NOT EXISTS users (
			id TEXT PRIMARY KEY,
			email TEXT NOT NULL UNIQUE,
			password_hash TEXT NOT NULL,
			plan TEXT NOT NULL DEFAULT 'pro',
			display_name TEXT NOT NULL DEFAULT '',
			avatar_url TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);
		CREATE TABLE IF NOT EXISTS vocabulary (
			user_id TEXT NOT NULL, id TEXT NOT NULL, lang TEXT, word_key TEXT, word TEXT,
			state TEXT, hint TEXT, occurrences TEXT, created_at BIGINT, modified_at BIGINT,
			deleted_at BIGINT, updated_at TEXT NOT NULL, data TEXT,
			PRIMARY KEY (user_id, id)
		);
		CREATE INDEX IF NOT EXISTS idx_vocabulary_user_cursor ON vocabulary (user_id, updated_at, id);
		CREATE TABLE IF NOT EXISTS user_identities (
			provider TEXT NOT NULL,
			subject TEXT NOT NULL,
			user_id TEXT NOT NULL,
			email TEXT,
			created_at TEXT NOT NULL,
			PRIMARY KEY (provider, subject)
		);
		CREATE INDEX IF NOT EXISTS idx_user_identities_user ON user_identities (user_id);
		-- Signed-in devices (/api/auth/sessions), one row per issued token.
		CREATE TABLE IF NOT EXISTS user_sessions (
			id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL,
			user_agent TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			last_active_at TEXT NOT NULL
		);
		CREATE INDEX IF NOT EXISTS idx_user_sessions_user ON user_sessions (user_id, last_active_at);
		-- Book shares (/api/share), persisted for the same reason as SQLite: a
		-- restart must not break a link already handed to a recipient.
		CREATE TABLE IF NOT EXISTS shares (
			token TEXT PRIMARY KEY,
			user_id TEXT NOT NULL,
			book_hash TEXT NOT NULL,
			title TEXT NOT NULL DEFAULT '',
			author TEXT NOT NULL DEFAULT '',
			format TEXT NOT NULL DEFAULT '',
			cfi TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			expires_at TEXT NOT NULL,
			revoked_at TEXT,
			downloads BIGINT NOT NULL DEFAULT 0
		);
		CREATE INDEX IF NOT EXISTS idx_shares_user ON shares (user_id, created_at);
		CREATE INDEX IF NOT EXISTS idx_shares_expiry ON shares (expires_at);
		-- Device authorization grants (RFC 8628), digest-only like SQLite.
		CREATE TABLE IF NOT EXISTS device_codes (
			device_code_hash TEXT PRIMARY KEY,
			user_code TEXT NOT NULL,
			user_id TEXT,
			username TEXT,
			expires_at TEXT NOT NULL,
			created_at TEXT NOT NULL
		);
		CREATE INDEX IF NOT EXISTS idx_device_codes_user_code ON device_codes (user_code);
		CREATE INDEX IF NOT EXISTS idx_device_codes_expiry ON device_codes (expires_at);
		-- Daily translation characters per account, mirroring SQLite.
		CREATE TABLE IF NOT EXISTS translation_usage (
			user_id TEXT NOT NULL,
			day TEXT NOT NULL,
			chars BIGINT NOT NULL DEFAULT 0,
			PRIMARY KEY (user_id, day)
		);
		-- 图书内容指纹，与 SQLite 一致。
		CREATE TABLE IF NOT EXISTS book_fingerprints (
			user_id TEXT NOT NULL,
			fingerprint TEXT NOT NULL,
			file_key TEXT NOT NULL,
			created_at TEXT NOT NULL,
			PRIMARY KEY (user_id, file_key)
		);
		CREATE INDEX IF NOT EXISTS idx_book_fingerprints_lookup
			ON book_fingerprints (user_id, fingerprint);
		CREATE INDEX IF NOT EXISTS idx_books_user_synced ON books (user_id, synced_at);
		CREATE INDEX IF NOT EXISTS idx_notes_user_updated ON notes (user_id, updated_at);
		CREATE INDEX IF NOT EXISTS idx_configs_user_updated ON configs (user_id, updated_at);
		CREATE INDEX IF NOT EXISTS idx_stat_books_user_updated ON stat_books (user_id, updated_at_ms);
		CREATE INDEX IF NOT EXISTS idx_stat_pages_user_updated ON stat_pages (user_id, updated_at_ms);
		CREATE INDEX IF NOT EXISTS idx_replicas_user_kind_cursor ON replicas (user_id, kind, updated_at_ts);
	`)
	if err != nil {
		return err
	}
	// Migrate stat_pages so start_time is part of the primary key (mirrors the
	// official schema). Separate reading sessions of the same page were
	// previously collapsed into one row and overwritten.
	var pkeyHasStartTime bool
	err = s.db.QueryRow(`
		SELECT bool_and(kcu.column_name IN ('user_id','book_hash','page','start_time'))
		FROM information_schema.table_constraints tc
		JOIN information_schema.key_column_usage kcu
			ON tc.constraint_name = kcu.constraint_name AND tc.constraint_schema = kcu.constraint_schema
		WHERE tc.table_name = 'stat_pages' AND tc.constraint_type = 'PRIMARY KEY'`).Scan(&pkeyHasStartTime)
	if err == nil && !pkeyHasStartTime {
		var constraintName string
		_ = s.db.QueryRow(`
			SELECT tc.constraint_name FROM information_schema.table_constraints tc
			WHERE tc.table_name = 'stat_pages' AND tc.constraint_type = 'PRIMARY KEY' LIMIT 1`).Scan(&constraintName)
		if constraintName != "" {
			if _, err := s.db.Exec(`ALTER TABLE stat_pages DROP CONSTRAINT "` + constraintName + `"`); err != nil {
				return err
			}
			if _, err := s.db.Exec(`UPDATE stat_pages SET start_time = 0 WHERE start_time IS NULL`); err != nil {
				return err
			}
			if _, err := s.db.Exec(`ALTER TABLE stat_pages ADD PRIMARY KEY (user_id, book_hash, page, start_time)`); err != nil {
				return err
			}
		}
	}
	// Older databases predate stat_pages.ext (the reader-specific extras blob).
	if _, err := s.db.Exec(`ALTER TABLE stat_pages ADD COLUMN IF NOT EXISTS ext TEXT`); err != nil {
		return err
	}
	// Profile columns, added in place for a deployment that predates them.
	if _, err := s.db.Exec(`ALTER TABLE users ADD COLUMN IF NOT EXISTS display_name TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	if _, err := s.db.Exec(`ALTER TABLE users ADD COLUMN IF NOT EXISTS avatar_url TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	return nil
}

// CreateUser inserts an account.
func (s *PostgresStore) CreateUser(ctx context.Context, u UserRow) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO users (id,email,password_hash,plan,display_name,avatar_url,created_at,updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
		u.ID, u.Email, u.PasswordHash, u.Plan, u.DisplayName, u.AvatarURL, u.CreatedAt, u.UpdatedAt)
	return mapUserInsertError(err)
}

// CreateFirstUser inserts an account only when none exists yet. See the
// SqliteStore implementation for why the check and insert share a transaction.
func (s *PostgresStore) CreateFirstUser(ctx context.Context, u UserRow) error {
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
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
		u.ID, u.Email, u.PasswordHash, u.Plan, u.DisplayName, u.AvatarURL, u.CreatedAt, u.UpdatedAt); err != nil {
		return mapUserInsertError(err)
	}
	return tx.Commit()
}

func (s *PostgresStore) GetUserByID(ctx context.Context, id string) (*UserRow, error) {
	return s.scanUser(ctx, `SELECT id,email,password_hash,plan,display_name,avatar_url,created_at,updated_at FROM users WHERE id=$1`, id)
}

func (s *PostgresStore) GetUserByEmail(ctx context.Context, email string) (*UserRow, error) {
	return s.scanUser(ctx, `SELECT id,email,password_hash,plan,display_name,avatar_url,created_at,updated_at FROM users WHERE email=$1`, email)
}

func (s *PostgresStore) scanUser(ctx context.Context, query string, arg interface{}) (*UserRow, error) {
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

func (s *PostgresStore) CountUsers(ctx context.Context) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

func (s *PostgresStore) UpdateUserPassword(ctx context.Context, id, passwordHash, updatedAt string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE users SET password_hash=$1, updated_at=$2 WHERE id=$3`, passwordHash, updatedAt, id)
	return err
}

func (s *PostgresStore) UpdateUserEmail(ctx context.Context, id, email, updatedAt string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE users SET email=$1, updated_at=$2 WHERE id=$3`, email, updatedAt, id)
	return mapUserInsertError(err)
}

// UpdateDisplayName sets the nickname.
func (s *PostgresStore) UpdateDisplayName(ctx context.Context, id, displayName string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE users SET display_name=$1 WHERE id=$2`, displayName, id)
	return err
}

// UpdateAvatarURL sets the avatar image URL.
func (s *PostgresStore) UpdateAvatarURL(ctx context.Context, id, avatarURL string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE users SET avatar_url=$1 WHERE id=$2`, avatarURL, id)
	return err
}

// DeleteUserLibrary erases the account's synced library but keeps the account.
func (s *PostgresStore) DeleteUserLibrary(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, stmt := range []string{
		`DELETE FROM books WHERE user_id=$1`,
		`DELETE FROM notes WHERE user_id=$1`,
		`DELETE FROM configs WHERE user_id=$1`,
		`DELETE FROM stat_books WHERE user_id=$1`,
		`DELETE FROM stat_pages WHERE user_id=$1`,
	} {
		if _, err := tx.ExecContext(ctx, stmt, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *PostgresStore) DeleteUser(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	for _, stmt := range []string{
		`DELETE FROM books WHERE user_id=$1`,
		`DELETE FROM notes WHERE user_id=$1`,
		`DELETE FROM configs WHERE user_id=$1`,
		`DELETE FROM stat_books WHERE user_id=$1`,
		`DELETE FROM stat_pages WHERE user_id=$1`,
		`DELETE FROM replicas WHERE user_id=$1`,
		`DELETE FROM replica_keys WHERE user_id=$1`,
		`DELETE FROM vocabulary WHERE user_id=$1`,
		`DELETE FROM user_identities WHERE user_id=$1`,
		// Device rows carry the account id, so deleting the account must take them
		// too — otherwise a later account reusing the id would inherit devices.
		`DELETE FROM user_sessions WHERE user_id=$1`,
		`DELETE FROM translation_usage WHERE user_id=$1`,
	} {
		if _, err := tx.ExecContext(ctx, stmt, id); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM users WHERE id=$1`, id); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *PostgresStore) GetIdentity(ctx context.Context, provider, subject string) (*IdentityRow, error) {
	var i IdentityRow
	var email sql.NullString
	err := s.db.QueryRowContext(ctx,
		`SELECT provider,subject,user_id,email,created_at FROM user_identities WHERE provider=$1 AND subject=$2`,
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

func (s *PostgresStore) CreateIdentity(ctx context.Context, i IdentityRow) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO user_identities (provider,subject,user_id,email,created_at)
		VALUES ($1,$2,$3,$4,$5)`,
		i.Provider, i.Subject, i.UserID, nullableStringPtr(i.Email), i.CreatedAt)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "duplicate key") {
			return ErrIdentityExists
		}
		return err
	}
	return nil
}

func (s *PostgresStore) ListIdentities(ctx context.Context, userID string) ([]IdentityRow, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT provider,subject,email,created_at FROM user_identities WHERE user_id=$1 ORDER BY created_at ASC`,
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

func (s *PostgresStore) DeleteIdentity(ctx context.Context, provider, subject string) error {
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM user_identities WHERE provider=$1 AND subject=$2`, provider, subject)
	return err
}

func (s *PostgresStore) GetBook(ctx context.Context, userID, bookHash string) (*BookRow, error) {
	var b BookRow
	var data string
	err := s.db.QueryRowContext(ctx, `
		SELECT id,book_hash,meta_hash,updated_at,deleted_at,synced_at,data FROM books
		WHERE user_id=$1 AND book_hash=$2`, userID, bookHash).Scan(&b.ID, &b.BookHash, &b.MetaHash, &b.UpdatedAt, &b.DeletedAt, &b.SyncedAt, &data)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	b.UserID = userID
	b.Data = []byte(data)
	return &b, nil
}

// StampBookUploaded sets the upload marker in a single conditional UPDATE; see
// the SqliteStore implementation for why it must not be a read-modify-write.
func (s *PostgresStore) StampBookUploaded(ctx context.Context, userID, bookHash, isoNow string, nowMs int64) (bool, error) {
	res, err := s.db.ExecContext(ctx, `
		UPDATE books
		   SET data = jsonb_set(jsonb_set(jsonb_set(data::jsonb,
		                       '{uploaded_at}', to_jsonb($1::text)),
		                       '{updated_at}',  to_jsonb($1::text)),
		                       '{synced_at}',   to_jsonb($1::text))::text,
		       updated_at = $2,
		       synced_at = $1
		 WHERE user_id = $3 AND book_hash = $4
		   AND deleted_at IS NULL
		   AND (data::jsonb ->> 'uploaded_at') IS NULL`,
		isoNow, nowMs, userID, bookHash)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// UpsertBook mirrors the official sync server's row- and field-level LWW:
//   - row-level: the incoming row wins if its deleted_at or updated_at is newer;
//   - field-level: reading_status, cover_hash and metadata are each grafted
//     onto the server row when the incoming field timestamp is newer.
func (s *PostgresStore) UpsertBook(ctx context.Context, b BookRow) error {
	existing, err := s.GetBook(ctx, b.UserID, b.BookHash)
	if err != nil {
		return err
	}
	return s.upsertBookRaw(ctx, resolveBookMerge(existing, b))
}

// UpsertBooks persists many books in a single transaction. Existing rows are
// fetched in one round-trip (WHERE book_hash IN (...)) instead of one SELECT
// per book, then the LWW merge is applied and all writes are committed together.
// This turns the N-book push from ~2N queries into 2 + N, which is the dominant
// cost when syncing a large library.
func (s *PostgresStore) UpsertBooks(ctx context.Context, userID string, books []BookRow) error {
	if len(books) == 0 {
		return nil
	}
	deduped := make([]BookRow, 0, len(books))
	seen := make(map[string]int, len(books))
	for _, b := range books {
		if b.BookHash == "" {
			continue
		}
		if i, ok := seen[b.BookHash]; ok {
			deduped[i] = b
		} else {
			seen[b.BookHash] = len(deduped)
			deduped = append(deduped, b)
		}
	}
	if len(deduped) == 0 {
		return nil
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	existingByHash, err := s.fetchExistingBooks(ctx, tx, userID, deduped)
	if err != nil {
		return err
	}

	for _, b := range deduped {
		final := resolveBookMerge(existingByHash[b.BookHash], b)
		if err := upsertBookRawTxPostgres(ctx, tx, final); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// fetchExistingBooks loads all existing rows for the given book hashes in a
// single query.
func (s *PostgresStore) fetchExistingBooks(ctx context.Context, q interface {
	QueryContext(ctx context.Context, query string, args ...interface{}) (*sql.Rows, error)
}, userID string, books []BookRow) (map[string]*BookRow, error) {
	hashes := make([]string, len(books))
	args := make([]interface{}, len(books)+1)
	args[0] = userID
	placeholders := make([]string, len(books))
	for i, b := range books {
		hashes[i] = b.BookHash
		args[i+1] = b.BookHash
		placeholders[i] = "$" + strconv.Itoa(i+2)
	}
	query := `SELECT id,book_hash,meta_hash,updated_at,deleted_at,synced_at,data FROM books WHERE user_id=$1 AND book_hash IN (` +
		strings.Join(placeholders, ",") + `)`
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]*BookRow, len(books))
	for rows.Next() {
		var b BookRow
		var data string
		if err := rows.Scan(&b.ID, &b.BookHash, &b.MetaHash, &b.UpdatedAt, &b.DeletedAt, &b.SyncedAt, &data); err != nil {
			return nil, err
		}
		b.UserID = userID
		b.Data = []byte(data)
		out[b.BookHash] = &b
	}
	return out, rows.Err()
}

func (s *PostgresStore) upsertBookRaw(ctx context.Context, b BookRow) error {
	return upsertBookRawTxPostgres(ctx, s.db, b)
}

// upsertBookRawTxPostgres writes a single book row using the provided executor
// (either *sql.DB or *sql.Tx) so it can be reused inside a batched transaction.
func upsertBookRawTxPostgres(ctx context.Context, exec interface {
	ExecContext(ctx context.Context, query string, args ...interface{}) (sql.Result, error)
}, b BookRow) error {
	_, err := exec.ExecContext(ctx, `
		INSERT INTO books (id,user_id,book_hash,meta_hash,updated_at,deleted_at,synced_at,data)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
		ON CONFLICT(user_id,book_hash) DO UPDATE SET
			id=EXCLUDED.id, meta_hash=EXCLUDED.meta_hash, updated_at=EXCLUDED.updated_at,
			deleted_at=EXCLUDED.deleted_at, synced_at=EXCLUDED.synced_at, data=EXCLUDED.data`,
		b.ID, b.UserID, b.BookHash, b.MetaHash, b.UpdatedAt, b.DeletedAt, b.SyncedAt, string(b.Data))
	return err
}

// PullBooks returns one page of the books delta. See the SqliteStore
// implementation for the per-book filter and the tie-completion rule.
func (s *PostgresStore) PullBooks(ctx context.Context, userID, sinceISO string, limit int, book, metaHash string) ([]BookRow, error) {
	since := sinceISO
	if since == "" {
		since = "0001-01-01T00:00:00Z"
	}
	if limit <= 0 {
		limit = 1000
	}
	query := `
		SELECT id,book_hash,meta_hash,updated_at,deleted_at,synced_at,data FROM books
		WHERE user_id=$1 AND synced_at > $2`
	args := []interface{}{userID, since}
	switch {
	case book != "" && metaHash != "":
		query += ` AND (book_hash=$3 OR meta_hash=$4)`
		args = append(args, book, metaHash)
	case book != "":
		query += ` AND book_hash=$3`
		args = append(args, book)
	case metaHash != "":
		query += ` AND meta_hash=$3`
		args = append(args, metaHash)
	}
	query += ` ORDER BY synced_at ASC LIMIT $` + itoa(len(args)+1)
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BookRow
	for rows.Next() {
		var b BookRow
		var data string
		if err := rows.Scan(&b.ID, &b.BookHash, &b.MetaHash, &b.UpdatedAt, &b.DeletedAt, &b.SyncedAt, &data); err != nil {
			return nil, err
		}
		b.Data = []byte(data)
		b.UserID = userID
		out = append(out, b)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) > 0 {
		tail := out[len(out)-1].SyncedAt
		seen := make(map[string]bool, len(out))
		for _, b := range out {
			seen[b.BookHash] = true
		}
		tie, err := s.db.QueryContext(ctx, `
			SELECT id,book_hash,meta_hash,updated_at,deleted_at,synced_at,data FROM books
			WHERE user_id=$1 AND synced_at=$2`, userID, tail)
		if err != nil {
			return nil, err
		}
		defer tie.Close()
		for tie.Next() {
			var b BookRow
			var data string
			if err := tie.Scan(&b.ID, &b.BookHash, &b.MetaHash, &b.UpdatedAt, &b.DeletedAt, &b.SyncedAt, &data); err != nil {
				return nil, err
			}
			if seen[b.BookHash] {
				continue
			}
			seen[b.BookHash] = true
			b.Data = []byte(data)
			b.UserID = userID
			out = append(out, b)
		}
		return out, tie.Err()
	}
	return out, nil
}

func (s *PostgresStore) UpsertNote(ctx context.Context, userID string, data []byte) error {
	var noteID string
	var updatedAt *int64
	var deletedAt *int64
	_ = jsonUnmarshalField(data, "id", &noteID)
	_ = jsonUnmarshalField(data, "updated_at", &updatedAt)
	_ = jsonUnmarshalField(data, "deleted_at", &deletedAt)
	// last-writer-wins: the incoming row wins if its deleted_at or updated_at
	// is newer (mirrors the official server's `clientDeletedAt > serverDeletedAt
	// || clientUpdatedAt > serverUpdatedAt`). This lets note deletions propagate.
	var oldUpdated, oldDeleted sql.NullInt64
	_ = s.db.QueryRowContext(ctx,
		`SELECT updated_at, deleted_at FROM notes WHERE user_id=$1 AND note_id=$2`,
		userID, noteID).Scan(&oldUpdated, &oldDeleted)
	if oldUpdated.Valid || oldDeleted.Valid {
		clientNewer := false
		if deletedAt != nil && (!oldDeleted.Valid || *deletedAt > oldDeleted.Int64) {
			clientNewer = true
		}
		if updatedAt != nil && (!oldUpdated.Valid || *updatedAt > oldUpdated.Int64) {
			clientNewer = true
		}
		if !clientNewer {
			return nil
		}
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO notes (user_id,note_id,updated_at,deleted_at,data)
		VALUES ($1,$2,$3,$4,$5)
		ON CONFLICT(user_id,note_id) DO UPDATE SET updated_at=EXCLUDED.updated_at, deleted_at=EXCLUDED.deleted_at, data=EXCLUDED.data`,
		userID, noteID, updatedAt, deletedAt, string(data))
	return err
}

func (s *PostgresStore) PullNotes(ctx context.Context, userID string, sinceMs int64, book, metaHash string) ([][]byte, error) {
	// Deleted notes only bump deleted_at, so the cursor must consider both
	// columns or deletions would never reach other devices.
	query := `
		SELECT data FROM notes
		WHERE user_id=$1 AND (COALESCE(updated_at,0) > $2 OR COALESCE(deleted_at,0) > $2)`
	args := []interface{}{userID, sinceMs}
	query, args = pgFilterJSONColumn(query, args, "data", book, metaHash)
	query += ` ORDER BY COALESCE(updated_at,0) ASC`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out [][]byte
	for rows.Next() {
		var data string
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		out = append(out, []byte(data))
	}
	return out, rows.Err()
}

// pgFilterJSONColumn narrows a query to one book by reading the hash out of the
// stored JSON document; see the SqliteStore counterpart for why it is in SQL.
func pgFilterJSONColumn(query string, args []interface{}, column, book, metaHash string) (string, []interface{}) {
	next := func() string { return "$" + itoa(len(args)+1) }
	switch {
	case book != "" && metaHash != "":
		query += ` AND ((` + column + `::jsonb ->> 'book_hash')=` + next() + ` OR (` + column + `::jsonb ->> 'meta_hash')=` + next() + `)`
		args = append(args, book, metaHash)
	case book != "":
		query += ` AND (` + column + `::jsonb ->> 'book_hash')=` + next()
		args = append(args, book)
	case metaHash != "":
		query += ` AND (` + column + `::jsonb ->> 'meta_hash')=` + next()
		args = append(args, metaHash)
	}
	return query, args
}

func (s *PostgresStore) UpsertConfig(ctx context.Context, userID string, data []byte) error {
	// One config row per book, keyed by book_hash.
	var configID string
	var updatedAt *int64
	_ = jsonUnmarshalField(data, "book_hash", &configID)
	_ = jsonUnmarshalField(data, "updated_at", &updatedAt)
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO configs (user_id,config_id,updated_at,data)
		VALUES ($1,$2,$3,$4)
		ON CONFLICT(user_id,config_id) DO UPDATE SET updated_at=EXCLUDED.updated_at, data=EXCLUDED.data`,
		userID, configID, updatedAt, string(data))
	return err
}

func (s *PostgresStore) PullConfigs(ctx context.Context, userID string, sinceMs int64, book, metaHash string) ([][]byte, error) {
	query := `SELECT data FROM configs WHERE user_id=$1 AND COALESCE(updated_at,0) > $2`
	args := []interface{}{userID, sinceMs}
	query, args = pgFilterJSONColumn(query, args, "data", book, metaHash)
	query += ` ORDER BY updated_at ASC`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out [][]byte
	for rows.Next() {
		var data string
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		out = append(out, []byte(data))
	}
	return out, rows.Err()
}

func (s *PostgresStore) UpsertStatBooks(ctx context.Context, rows []StatBookRow) error {
	for _, r := range rows {
		_, err := s.db.ExecContext(ctx, `
			INSERT INTO stat_books (user_id,book_hash,title,authors,updated_at_ms,deleted_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
			ON CONFLICT(user_id,book_hash) DO UPDATE SET
				title=EXCLUDED.title, authors=EXCLUDED.authors, updated_at_ms=EXCLUDED.updated_at_ms, deleted_at=EXCLUDED.deleted_at`,
			r.UserID, r.BookHash, r.Title, r.Authors, r.UpdatedAtMs, r.DeletedAt)
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *PostgresStore) PullStatBooks(ctx context.Context, userID string, sinceMs int64) ([]StatBookRow, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT book_hash,title,authors,updated_at_ms,deleted_at FROM stat_books
		WHERE user_id=$1 AND COALESCE(updated_at_ms,0) > $2 ORDER BY updated_at_ms ASC`, userID, sinceMs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StatBookRow
	for rows.Next() {
		var r StatBookRow
		if err := rows.Scan(&r.BookHash, &r.Title, &r.Authors, &r.UpdatedAtMs, &r.DeletedAt); err != nil {
			return nil, err
		}
		r.UserID = userID
		out = append(out, r)
	}
	return out, nil
}

func (s *PostgresStore) UpsertStatPages(ctx context.Context, rows []StatPageRow) error {
	for _, r := range rows {
		// Keep the longer-duration session for the same (book, page, session)
		// key (mirrors the official server's pickWinningPages).
		var oldDur sql.NullInt64
		_ = s.db.QueryRowContext(ctx,
			`SELECT duration FROM stat_pages WHERE user_id=$1 AND book_hash=$2 AND page=$3 AND start_time=$4`,
			r.UserID, r.BookHash, r.Page, r.StartTime).Scan(&oldDur)
		if oldDur.Valid && r.Duration < oldDur.Int64 {
			continue
		}
		_, err := s.db.ExecContext(ctx, `
			INSERT INTO stat_pages (user_id,book_hash,page,start_time,duration,total_pages,ext,updated_at_ms,deleted_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
			ON CONFLICT(user_id,book_hash,page,start_time) DO UPDATE SET
				duration=EXCLUDED.duration, total_pages=EXCLUDED.total_pages,
				ext=COALESCE(EXCLUDED.ext, stat_pages.ext),
				updated_at_ms=EXCLUDED.updated_at_ms, deleted_at=EXCLUDED.deleted_at`,
			r.UserID, r.BookHash, r.Page, r.StartTime, r.Duration, r.TotalPages,
			extOrNil(r.Ext), r.UpdatedAtMs, r.DeletedAt)
		if err != nil {
			return err
		}
	}
	return nil
}

// PullStatPages returns page events since the cursor; see the SqliteStore
// implementation for the limit and tie-completion contract.
func (s *PostgresStore) PullStatPages(ctx context.Context, userID string, sinceMs int64, book string, limit int) ([]StatPageRow, error) {
	query := `
		SELECT book_hash,page,start_time,duration,total_pages,ext,updated_at_ms,deleted_at FROM stat_pages
		WHERE user_id=$1 AND COALESCE(updated_at_ms,0) > $2`
	args := []interface{}{userID, sinceMs}
	if book != "" {
		query += ` AND book_hash=$` + itoa(len(args)+1)
		args = append(args, book)
	}
	query += ` ORDER BY updated_at_ms ASC`
	if limit > 0 {
		query += ` LIMIT $` + itoa(len(args)+1)
		args = append(args, limit)
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StatPageRow
	for rows.Next() {
		var r StatPageRow
		var ext sql.NullString
		if err := rows.Scan(&r.BookHash, &r.Page, &r.StartTime, &r.Duration, &r.TotalPages, &ext, &r.UpdatedAtMs, &r.DeletedAt); err != nil {
			return nil, err
		}
		if ext.Valid && ext.String != "" {
			r.Ext = []byte(ext.String)
		}
		r.UserID = userID
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if limit <= 0 || len(out) < limit {
		return out, nil
	}
	tail := out[len(out)-1].UpdatedAtMs
	if tail == nil {
		return out, nil
	}
	tieQuery := `
		SELECT book_hash,page,start_time,duration,total_pages,ext,updated_at_ms,deleted_at FROM stat_pages
		WHERE user_id=$1 AND updated_at_ms=$2`
	tieArgs := []interface{}{userID, *tail}
	if book != "" {
		tieQuery += ` AND book_hash=$3`
		tieArgs = append(tieArgs, book)
	}
	tie, err := s.db.QueryContext(ctx, tieQuery, tieArgs...)
	if err != nil {
		return nil, err
	}
	defer tie.Close()
	key := func(r StatPageRow) string {
		return r.BookHash + "|" + itoa(r.Page) + "|" + i64toa(r.StartTime)
	}
	seen := make(map[string]bool, len(out))
	for _, r := range out {
		seen[key(r)] = true
	}
	for tie.Next() {
		var r StatPageRow
		var ext sql.NullString
		if err := tie.Scan(&r.BookHash, &r.Page, &r.StartTime, &r.Duration, &r.TotalPages, &ext, &r.UpdatedAtMs, &r.DeletedAt); err != nil {
			return nil, err
		}
		if ext.Valid && ext.String != "" {
			r.Ext = []byte(ext.String)
		}
		if seen[key(r)] {
			continue
		}
		seen[key(r)] = true
		r.UserID = userID
		out = append(out, r)
	}
	return out, tie.Err()
}

// GetConfig returns the stored config document for a book, or nil.
func (s *PostgresStore) GetConfig(ctx context.Context, userID, bookHash string) ([]byte, error) {
	var data string
	err := s.db.QueryRowContext(ctx,
		`SELECT data FROM configs WHERE user_id=$1 AND config_id=$2`, userID, bookHash).Scan(&data)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return []byte(data), nil
}

// UpsertReplica merges one incoming replica row into the stored one and
// returns the merged state. See the SqliteStore implementation for why this is
// a field-level CRDT merge rather than a whole-row overwrite.
func (s *PostgresStore) UpsertReplica(ctx context.Context, r ReplicaRow) (ReplicaRow, error) {
	existing, err := s.getReplica(ctx, r.UserID, r.Kind, r.ReplicaID)
	if err != nil {
		return ReplicaRow{}, err
	}
	final := r
	if existing != nil {
		final = mergeReplicaRow(*existing, r)
		final.UserID, final.Kind, final.ReplicaID = r.UserID, r.Kind, r.ReplicaID
	} else if len(final.FieldsJSONB) == 0 {
		final.FieldsJSONB = []byte("{}")
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO replicas (user_id,kind,replica_id,fields_jsonb,manifest_jsonb,deleted_at_ts,reincarnation,updated_at_ts,schema_version)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
		ON CONFLICT(user_id,kind,replica_id) DO UPDATE SET
			fields_jsonb=EXCLUDED.fields_jsonb, manifest_jsonb=EXCLUDED.manifest_jsonb,
			deleted_at_ts=EXCLUDED.deleted_at_ts, reincarnation=EXCLUDED.reincarnation,
			updated_at_ts=EXCLUDED.updated_at_ts, schema_version=EXCLUDED.schema_version`,
		final.UserID, final.Kind, final.ReplicaID, string(final.FieldsJSONB),
		nullableStringOrNil(final.ManifestJSONB),
		final.DeletedAtTS, final.Reincarnation, final.UpdatedAtTS, final.SchemaVersion); err != nil {
		return ReplicaRow{}, err
	}
	return final, nil
}

func (s *PostgresStore) getReplica(ctx context.Context, userID, kind, replicaID string) (*ReplicaRow, error) {
	var r ReplicaRow
	var fields, manifest, deletedAtTS, reinc sql.NullString
	err := s.db.QueryRowContext(ctx, `
		SELECT fields_jsonb,manifest_jsonb,deleted_at_ts,reincarnation,updated_at_ts,schema_version
		FROM replicas WHERE user_id=$1 AND kind=$2 AND replica_id=$3`,
		userID, kind, replicaID).Scan(&fields, &manifest, &deletedAtTS, &reinc, &r.UpdatedAtTS, &r.SchemaVersion)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if fields.Valid {
		r.FieldsJSONB = []byte(fields.String)
	}
	if manifest.Valid && manifest.String != "" {
		r.ManifestJSONB = []byte(manifest.String)
	}
	if deletedAtTS.Valid && deletedAtTS.String != "" {
		v := deletedAtTS.String
		r.DeletedAtTS = &v
	}
	if reinc.Valid && reinc.String != "" {
		v := reinc.String
		r.Reincarnation = &v
	}
	r.UserID, r.Kind, r.ReplicaID = userID, kind, replicaID
	return &r, nil
}

// PullReplicas returns one page of a kind's rows, ordered by the HLC cursor.
// See the SqliteStore implementation for why limit is mandatory.
func (s *PostgresStore) PullReplicas(ctx context.Context, userID, kind string, sinceHlc *string, limit int) ([]ReplicaRow, error) {
	since := ""
	if sinceHlc != nil {
		since = *sinceHlc
	}
	if limit <= 0 {
		limit = defaultReplicaPullLimit
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT replica_id,fields_jsonb,manifest_jsonb,deleted_at_ts,reincarnation,updated_at_ts,schema_version
		FROM replicas WHERE user_id=$1 AND kind=$2 AND updated_at_ts > $3 ORDER BY updated_at_ts ASC LIMIT $4`,
		userID, kind, since, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ReplicaRow
	for rows.Next() {
		var r ReplicaRow
		var fields, manifest, updatedAtTS sql.NullString
		var deletedAtTS, reinc sql.NullString
		if err := rows.Scan(&r.ReplicaID, &fields, &manifest, &deletedAtTS, &reinc, &updatedAtTS, &r.SchemaVersion); err != nil {
			return nil, err
		}
		if fields.Valid {
			r.FieldsJSONB = []byte(fields.String)
		}
		if manifest.Valid && manifest.String != "" {
			r.ManifestJSONB = []byte(manifest.String)
		}
		if deletedAtTS.Valid && deletedAtTS.String != "" {
			v := deletedAtTS.String
			r.DeletedAtTS = &v
		}
		if reinc.Valid && reinc.String != "" {
			v := reinc.String
			r.Reincarnation = &v
		}
		r.UpdatedAtTS = updatedAtTS.String
		r.UserID = userID
		r.Kind = kind
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *PostgresStore) PullReplicasBatch(ctx context.Context, userID string, cursors []ReplicaCursor) (map[string][]ReplicaRow, error) {
	out := make(map[string][]ReplicaRow)
	for _, c := range cursors {
		rows, err := s.PullReplicas(ctx, userID, c.Kind, c.Since, defaultReplicaPullLimit)
		if err != nil {
			return nil, err
		}
		out[c.Kind] = rows
	}
	return out, nil
}

func (s *PostgresStore) UpsertReplicaKey(ctx context.Context, userID, alg, saltID, salt string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO replica_keys (user_id,salt_id,alg,salt,created_at)
		VALUES ($1,$2,$3,$4,$5)
		ON CONFLICT(user_id,salt_id) DO UPDATE SET alg=EXCLUDED.alg, salt=EXCLUDED.salt, created_at=EXCLUDED.created_at`,
		userID, saltID, alg, salt, time.Now().UTC().Format(time.RFC3339))
	return err
}

// ListReplicaKeys returns the user's salt envelopes, newest first.
//
// The order is part of the contract, not a display preference: the client
// treats `rows[0]` as the ACTIVE salt when it derives the encryption key
// (src/libs/crypto/session.ts). Ascending order made a rotated passphrase keep
// encrypting under the oldest salt.
func (s *PostgresStore) ListReplicaKeys(ctx context.Context, userID string) ([]ReplicaKeyRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT salt_id,alg,salt,created_at FROM replica_keys WHERE user_id=$1 ORDER BY created_at DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ReplicaKeyRow
	for rows.Next() {
		var r ReplicaKeyRow
		if err := rows.Scan(&r.SaltID, &r.Alg, &r.Salt, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// DeleteReplicaKeys implements "forget the sync passphrase": burn every cipher
// envelope on the user's replica rows, then drop the salts.
//
// Deleting only the salt rows (the previous behaviour) left the ciphertext in
// place, so the payload the user asked to be forgotten stayed on disk. Mirrors
// replica_keys_forget() in docker/volumes/db/migrations/010_replica_keys_forget.sql.
func (s *PostgresStore) DeleteReplicaKeys(ctx context.Context, userID string) error {
	if err := s.scrubReplicaCiphertext(ctx, userID); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM replica_keys WHERE user_id=$1`, userID)
	return err
}

// scrubReplicaCiphertext strips cipher envelopes from every replica row of a
// user, leaving plaintext fields untouched.
func (s *PostgresStore) scrubReplicaCiphertext(ctx context.Context, userID string) error {
	rows, err := s.db.QueryContext(ctx,
		`SELECT kind,replica_id,fields_jsonb FROM replicas WHERE user_id=$1`, userID)
	if err != nil {
		return err
	}
	type target struct{ kind, replicaID, fields string }
	var targets []target
	for rows.Next() {
		var t target
		if err := rows.Scan(&t.kind, &t.replicaID, &t.fields); err != nil {
			rows.Close()
			return err
		}
		targets = append(targets, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, t := range targets {
		stripped, changed := stripCipherEnvelopes([]byte(t.fields))
		if !changed {
			continue
		}
		if _, err := s.db.ExecContext(ctx,
			`UPDATE replicas SET fields_jsonb=$1 WHERE user_id=$2 AND kind=$3 AND replica_id=$4`,
			string(stripped), userID, t.kind, t.replicaID); err != nil {
			return err
		}
	}
	return nil
}
