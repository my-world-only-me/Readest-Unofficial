package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

type SqliteStore struct {
	db *sql.DB
}

func NewSqliteStore(dsn string) (*SqliteStore, error) {
	// busy_timeout is per-connection: a one-off db.Exec only covers whichever
	// connection the pool happened to hand out, while connections opened later
	// keep the driver default (0 ms) and fail instantly with SQLITE_BUSY
	// ("database is locked" -> HTTP 500) under a burst of pushes from several
	// devices. modernc.org/sqlite runs every `_pragma=` from the DSN on EACH
	// connection it opens, so the timeout has to live there. Callers pass a
	// plain path (metadata.go strips the `file:` prefix).
	dsn = withSqlitePragmas(dsn, "busy_timeout(30000)", "journal_mode(WAL)")
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// Belt and braces for the first connection, and a no-op for the rest.
	_, _ = db.Exec(`PRAGMA journal_mode=WAL;`)
	_, _ = db.Exec(`PRAGMA busy_timeout=30000;`)

	// Cap the pool. SQLite serialises writers: WAL lets readers run alongside one
	// writer, but a second writer still waits, and beyond a couple of concurrent
	// pushes the waits pile up into "database is locked" even with a 30s
	// busy_timeout. An unbounded pool only makes that worse — dozens of
	// connections all queuing for the same write lock.
	//
	// A small pool keeps the queue in Go (where it costs a goroutine) instead of
	// in SQLite (where it costs a timeout). Reads are unaffected in practice:
	// they are fast and the pool hands the connection back immediately.
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(4)
	db.SetConnMaxLifetime(0)
	_, err = db.Exec(`
		CREATE TABLE IF NOT EXISTS books (
			id TEXT, user_id TEXT, book_hash TEXT, meta_hash TEXT,
			updated_at INTEGER, deleted_at INTEGER, synced_at TEXT, data TEXT,
			PRIMARY KEY (user_id, book_hash)
		);
		CREATE TABLE IF NOT EXISTS notes (
			user_id TEXT, note_id TEXT, updated_at INTEGER, deleted_at INTEGER, data TEXT,
			PRIMARY KEY(user_id, note_id)
		);
		CREATE TABLE IF NOT EXISTS configs (
			user_id TEXT, config_id TEXT, updated_at INTEGER, data TEXT,
			PRIMARY KEY(user_id, config_id)
		);
		CREATE TABLE IF NOT EXISTS stat_books (
			user_id TEXT, book_hash TEXT, title TEXT, authors TEXT, updated_at_ms INTEGER, deleted_at INTEGER,
			PRIMARY KEY(user_id, book_hash)
		);
		CREATE TABLE IF NOT EXISTS stat_pages (
			user_id TEXT, book_hash TEXT, page INTEGER, start_time INTEGER, duration INTEGER, total_pages INTEGER, ext TEXT, updated_at_ms INTEGER, deleted_at INTEGER,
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
		-- Vocabulary builder (/api/sync/vocabulary). The pull is a keyset over
		-- (updated_at, id), so both are real columns rather than JSON fields.
		CREATE TABLE IF NOT EXISTS vocabulary (
			user_id TEXT NOT NULL, id TEXT NOT NULL, lang TEXT, word_key TEXT, word TEXT,
			state TEXT, hint TEXT, occurrences TEXT, created_at INTEGER, modified_at INTEGER,
			deleted_at INTEGER, updated_at TEXT NOT NULL, data TEXT,
			PRIMARY KEY (user_id, id)
		);
		-- Identity links let one account be reached through several providers
		-- (a password plus GitHub, say) without duplicating its data.
		CREATE TABLE IF NOT EXISTS user_identities (
			provider TEXT NOT NULL,
			subject TEXT NOT NULL,
			user_id TEXT NOT NULL,
			email TEXT,
			created_at TEXT NOT NULL,
			PRIMARY KEY (provider, subject)
		);
		CREATE INDEX IF NOT EXISTS idx_user_identities_user ON user_identities (user_id);
		-- Signed-in devices (/api/auth/sessions). One row per issued token, so the
		-- profile page can list devices and sign another one out. The id is the
		-- JWT's session_id claim, which is what makes "this device" identifiable.
		CREATE TABLE IF NOT EXISTS user_sessions (
			id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL,
			user_agent TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			last_active_at TEXT NOT NULL
		);
		CREATE INDEX IF NOT EXISTS idx_user_sessions_user ON user_sessions (user_id, last_active_at);
		-- Book shares (/api/share). Persisted because a share link is handed to
		-- someone else: a restart must not silently break a URL that is already in
		-- their chat window.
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
			downloads INTEGER NOT NULL DEFAULT 0
		);
		CREATE INDEX IF NOT EXISTS idx_shares_user ON shares (user_id, created_at);
		CREATE INDEX IF NOT EXISTS idx_shares_expiry ON shares (expires_at);
		-- Device authorization grants (RFC 8628). Only the digest of the device
		-- code is stored: the plaintext goes to the device once, and a database
		-- read must not be able to mint a token.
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
		-- Daily translation characters per account. The client counts these in
		-- localStorage, which a user can clear; without a server-side counter the
		-- daily allowance is advisory only.
		CREATE TABLE IF NOT EXISTS translation_usage (
			user_id TEXT NOT NULL,
			day TEXT NOT NULL,
			chars INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (user_id, day)
		);
		-- 图书内容指纹：book_hash 标识的是记录而非字节，同一本书在另一台设备
		-- 重新导入会得到不同的 book_hash，但文件一模一样。按字节摘要判重才能
		-- 拦住这种重复。按账号隔离：两个账号各有同一本书是正常的。
		CREATE TABLE IF NOT EXISTS book_fingerprints (
			user_id TEXT NOT NULL,
			fingerprint TEXT NOT NULL,
			file_key TEXT NOT NULL,
			created_at TEXT NOT NULL,
			PRIMARY KEY (user_id, file_key)
		);
		CREATE INDEX IF NOT EXISTS idx_book_fingerprints_lookup
			ON book_fingerprints (user_id, fingerprint);
		-- 存储别名：客户端看到的可读路径 <-> 对象实际存放的名字。
		-- 开启 STORAGE_UUID_NAMES 后，磁盘上的对象用随机名，客户端仍按自己
		-- 上传时用的路径读写，两边靠这张表对应起来。按账号隔离。
		CREATE TABLE IF NOT EXISTS storage_aliases (
			user_id TEXT NOT NULL,
			logical_key TEXT NOT NULL,
			physical_key TEXT NOT NULL,
			created_at TEXT NOT NULL,
			PRIMARY KEY (user_id, logical_key)
		);
		CREATE INDEX IF NOT EXISTS idx_storage_aliases_physical
			ON storage_aliases (user_id, physical_key);
		-- Incremental cursors are keyed by user, so every list query must be
		-- able to use an index on (user_id, cursor) instead of scanning the
		-- whole table once a second account exists.
		CREATE INDEX IF NOT EXISTS idx_books_user_synced ON books (user_id, synced_at);
		CREATE INDEX IF NOT EXISTS idx_notes_user_updated ON notes (user_id, updated_at);
		CREATE INDEX IF NOT EXISTS idx_configs_user_updated ON configs (user_id, updated_at);
		CREATE INDEX IF NOT EXISTS idx_stat_books_user_updated ON stat_books (user_id, updated_at_ms);
		CREATE INDEX IF NOT EXISTS idx_stat_pages_user_updated ON stat_pages (user_id, updated_at_ms);
		CREATE INDEX IF NOT EXISTS idx_replicas_user_kind_cursor ON replicas (user_id, kind, updated_at_ts);
		CREATE INDEX IF NOT EXISTS idx_vocabulary_user_cursor ON vocabulary (user_id, updated_at, id);
	`)
	if err != nil {
		return nil, err
	}
	// Migrate stat_pages so start_time is part of the primary key (mirrors the
	// official schema). Separate reading sessions of the same page were
	// previously collapsed into one row and overwritten.
	var tblSQL string
	if err := db.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name='stat_pages'`).Scan(&tblSQL); err == nil {
		if strings.Contains(tblSQL, "PRIMARY KEY(user_id, book_hash, page)") && !strings.Contains(tblSQL, "start_time)") {
			if _, err := db.Exec(`
				UPDATE stat_pages SET start_time = 0 WHERE start_time IS NULL;
				ALTER TABLE stat_pages RENAME TO stat_pages_old;
				CREATE TABLE stat_pages (
					user_id TEXT, book_hash TEXT, page INTEGER, start_time INTEGER, duration INTEGER, total_pages INTEGER, ext TEXT, updated_at_ms INTEGER, deleted_at INTEGER,
					PRIMARY KEY(user_id, book_hash, page, start_time)
				);
				INSERT INTO stat_pages (user_id,book_hash,page,start_time,duration,total_pages,updated_at_ms,deleted_at)
					SELECT user_id,book_hash,page,start_time,duration,total_pages,updated_at_ms,deleted_at FROM stat_pages_old;
				DROP TABLE stat_pages_old;`); err != nil {
				return nil, err
			}
		}
	}
	// Older databases predate stat_pages.ext (the reader-specific extras blob).
	// CREATE TABLE IF NOT EXISTS above leaves an existing table untouched, so
	// every query naming ext would fail on such a database.
	if err := addColumnIfMissing(db, "stat_pages", "ext", "TEXT"); err != nil {
		return nil, err
	}
	// Same for the profile columns on users: a deployment that predates them
	// must gain them in place or every account query breaks.
	if err := addColumnIfMissing(db, "users", "display_name", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return nil, err
	}
	if err := addColumnIfMissing(db, "users", "avatar_url", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return nil, err
	}
	return &SqliteStore{db: db}, nil
}

// addColumnIfMissing adds a column to an existing table when it is absent.
func addColumnIfMissing(db *sql.DB, table, column, typ string) error {
	rows, err := db.Query(`SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		return err
	}
	found := false
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return err
		}
		if name == column {
			found = true
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	if found {
		return nil
	}
	_, err = db.Exec(`ALTER TABLE ` + table + ` ADD COLUMN ` + column + ` ` + typ)
	return err
}

// withSqlitePragmas appends modernc.org/sqlite `_pragma=` parameters, which the
// driver executes on every connection it opens (a one-off PRAGMA only sticks to
// the connection it ran on). Safe for both paths and ":memory:": the driver
// separates the query from the name itself (sqlite.go newConn).
func withSqlitePragmas(dsn string, pragmas ...string) string {
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	for _, p := range pragmas {
		dsn += sep + "_pragma=" + p
		sep = "&"
	}
	return dsn
}

func (s *SqliteStore) GetBook(ctx context.Context, userID, bookHash string) (*BookRow, error) {
	var b BookRow
	var data string
	err := s.db.QueryRowContext(ctx, `
		SELECT id,book_hash,meta_hash,updated_at,deleted_at,synced_at,data FROM books
		WHERE user_id=? AND book_hash=?`, userID, bookHash).Scan(&b.ID, &b.BookHash, &b.MetaHash, &b.UpdatedAt, &b.DeletedAt, &b.SyncedAt, &data)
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

// StampBookUploaded sets the upload marker in a single conditional UPDATE.
// Doing it as GetBook -> mutate -> UpsertBook re-applied a snapshot read before
// a concurrent push: the stamp's fresh updated_at then won row-level LWW and
// mergeBookFieldsClientWins grafted the stale fields back over the new row.
// Deleted rows are left alone so a stray re-upload cannot fight a tombstone.
func (s *SqliteStore) StampBookUploaded(ctx context.Context, userID, bookHash, isoNow string, nowMs int64) (bool, error) {
	res, err := s.db.ExecContext(ctx, `
		UPDATE books
		   SET data = json_set(data,
		                       '$.uploaded_at', ?,
		                       '$.updated_at', ?,
		                       '$.synced_at', ?),
		       updated_at = ?,
		       synced_at = ?
		 WHERE user_id = ? AND book_hash = ?
		   AND deleted_at IS NULL
		   AND json_extract(data, '$.uploaded_at') IS NULL`,
		isoNow, isoNow, isoNow, nowMs, isoNow, userID, bookHash)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// bookFieldLWW lists (timestamp field, value field) pairs that are merged on
// their own updated_at timestamp when the incoming row loses at the row level.
// pinned_at travels on the metadata clock: pin/unpin bumps metadataUpdatedAt,
// so a peer's progress-only update (which doesn't touch metadataUpdatedAt)
// cannot silently clear another device's pin.
var bookFieldLWW = [][2]string{
	{"reading_status_updated_at", "reading_status"},
	{"cover_updated_at", "cover_hash"},
	{"metadata_updated_at", "metadata"},
	{"metadata_updated_at", "pinned_at"},
	// Group membership rides its own clock (client issue #5911): a group edit
	// does not bump updated_at, so without these pairs a peer's page-turn
	// progress could overwrite another device's grouping.
	{"group_updated_at", "group_id"},
	{"group_updated_at", "group_name"},
}

// mergeBookFields grafts the newer of the client's mutable fields onto the
// server row. It returns whether any field was grafted and the max updated_at.
// Used in the server-wins path: server data is the base, client's newer fields
// are grafted on top.
func mergeBookFields(server, client map[string]interface{}) (bool, string) {
	merged := false
	maxTS := ""
	// Snapshot original server timestamps so that multiple value fields sharing
	// the same clock (e.g. metadata_updated_at → metadata + pinned_at) all
	// compare against the pre-merge value instead of the already-grafted one.
	origServerTS := make(map[string]string)
	for _, p := range bookFieldLWW {
		if sf, ok := server[p[0]].(string); ok {
			origServerTS[p[0]] = sf
		}
	}
	for _, p := range bookFieldLWW {
		tsField, valField := p[0], p[1]
		cf, _ := client[tsField].(string)
		sf := origServerTS[tsField]
		if cf != "" && cf > sf {
			server[tsField] = cf
			if v, ok := client[valField]; ok {
				server[valField] = v
			} else {
				delete(server, valField)
			}
			if cf > maxTS {
				maxTS = cf
			}
			merged = true
		}
	}
	return merged, maxTS
}

// mergeBookFieldsClientWins is the counterpart of mergeBookFields for the
// client-wins path. When the incoming row wins at the level (newer updated_at
// or deleted_at), we still need to preserve server-side field values whose
// timestamp is >= the client's. Without this, a peer's progress-only update
// (which bumps updated_at but not metadataUpdatedAt) would silently drop
// fields like pinned_at that were set by another device on the metadata clock.
//
// Parameters: client (the incoming row, mutated in place), server (the
// existing row on disk, read-only).
func mergeBookFieldsClientWins(client, server map[string]interface{}) bool {
	merged := false
	// Snapshot original server timestamps so that multiple value fields sharing
	// the same clock (e.g. metadata_updated_at → metadata + pinned_at) all
	// compare against the pre-merge value instead of the already-restored one.
	origServerTS := make(map[string]string)
	for _, p := range bookFieldLWW {
		if sf, ok := server[p[0]].(string); ok {
			origServerTS[p[0]] = sf
		}
	}
	for _, p := range bookFieldLWW {
		tsField, valField := p[0], p[1]
		sf := origServerTS[tsField]
		cf, _ := client[tsField].(string)
		// Server's timestamp is present and >= client's → preserve server's field.
		// ">" catches the case where the server has a strictly newer field (e.g.,
		// a pin from another device); ">=" additionally handles the equal-
		// timestamp case where the client simply never sent this field.
		if sf != "" && sf >= cf {
			client[tsField] = sf
			if v, ok := server[valField]; ok {
				client[valField] = v
			} else {
				delete(client, valField)
			}
			merged = true
		}
	}
	return merged
}

// UpsertBook mirrors the official sync server's row- and field-level LWW:
//   - row-level: the incoming row wins if its deleted_at or updated_at is newer;
//   - field-level: reading_status, cover_hash and metadata are each grafted
//     onto the server row when the incoming field timestamp is newer.
func (s *SqliteStore) UpsertBook(ctx context.Context, b BookRow) error {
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
func (s *SqliteStore) UpsertBooks(ctx context.Context, userID string, books []BookRow) error {
	if len(books) == 0 {
		return nil
	}
	// De-duplicate by book_hash, keeping the last occurrence (matches the
	// client's last-wins behavior on push).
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
		if err := upsertBookRawTxSqlite(ctx, tx, final); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// fetchExistingBooks loads all existing rows for the given book hashes in a
// single query.
func (s *SqliteStore) fetchExistingBooks(ctx context.Context, q interface {
	QueryContext(ctx context.Context, query string, args ...interface{}) (*sql.Rows, error)
}, userID string, books []BookRow) (map[string]*BookRow, error) {
	hashes := make([]interface{}, len(books))
	for i, b := range books {
		hashes[i] = b.BookHash
	}
	placeholders := make([]string, len(hashes))
	for i := range hashes {
		placeholders[i] = "?"
	}
	query := `SELECT id,book_hash,meta_hash,updated_at,deleted_at,synced_at,data FROM books WHERE user_id=? AND book_hash IN (` +
		strings.Join(placeholders, ",") + `)`
	args := append([]interface{}{userID}, hashes...)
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

func (s *SqliteStore) upsertBookRaw(ctx context.Context, b BookRow) error {
	return upsertBookRawTxSqlite(ctx, s.db, b)
}

// upsertBookRawTxSqlite writes a single book row using the provided executor
// (either *sql.DB or *sql.Tx) so it can be reused inside a batched transaction.
func upsertBookRawTxSqlite(ctx context.Context, exec interface {
	ExecContext(ctx context.Context, query string, args ...interface{}) (sql.Result, error)
}, b BookRow) error {
	_, err := exec.ExecContext(ctx, `
		INSERT INTO books (id,user_id,book_hash,meta_hash,updated_at,deleted_at,synced_at,data)
		VALUES (?,?,?,?,?,?,?,?)
		ON CONFLICT(user_id,book_hash) DO UPDATE SET
			id=excluded.id, meta_hash=excluded.meta_hash, updated_at=excluded.updated_at,
			deleted_at=excluded.deleted_at, synced_at=excluded.synced_at, data=excluded.data`,
		b.ID, b.UserID, b.BookHash, b.MetaHash, b.UpdatedAt, b.DeletedAt, b.SyncedAt, string(b.Data))
	return err
}

// PullBooks returns one page of the books delta.
//
// book/metaHash narrow the result to a single book: the reader pulls one
// book's row by hash before opening it, and without the filter it received the
// whole library delta instead.
func (s *SqliteStore) PullBooks(ctx context.Context, userID, sinceISO string, limit int, book, metaHash string) ([]BookRow, error) {
	since := sinceISO
	if since == "" {
		since = "0001-01-01T00:00:00Z"
	}
	if limit <= 0 {
		limit = 1000
	}
	query := `
		SELECT id,book_hash,meta_hash,updated_at,deleted_at,synced_at,data FROM books
		WHERE user_id=? AND synced_at > ?`
	args := []interface{}{userID, since}
	if book != "" && metaHash != "" {
		query += ` AND (book_hash=? OR meta_hash=?)`
		args = append(args, book, metaHash)
	} else if book != "" {
		query += ` AND book_hash=?`
		args = append(args, book)
	} else if metaHash != "" {
		query += ` AND meta_hash=?`
		args = append(args, metaHash)
	}
	query += ` ORDER BY synced_at ASC LIMIT ?`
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
	// tie-completion: include all rows sharing the tail synced_at value, so a
	// strict `> cursor` walk never skips the rest of a batch that shares one
	// timestamp.
	if len(out) > 0 {
		tail := out[len(out)-1].SyncedAt
		seen := make(map[string]bool, len(out))
		for _, b := range out {
			seen[b.BookHash] = true
		}
		tie, err := s.db.QueryContext(ctx, `
			SELECT id,book_hash,meta_hash,updated_at,deleted_at,synced_at,data FROM books
			WHERE user_id=? AND synced_at=?`, userID, tail)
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

func (s *SqliteStore) UpsertNote(ctx context.Context, userID string, data []byte) error {
	var noteID string
	var updatedAt *int64
	var deletedAt *int64
	if err := jsonUnmarshalField(data, "id", &noteID); err != nil {
		return err
	}
	if err := jsonUnmarshalField(data, "updated_at", &updatedAt); err != nil {
		return err
	}
	if err := jsonUnmarshalField(data, "deleted_at", &deletedAt); err != nil {
		return err
	}
	// last-writer-wins: the incoming row wins if its deleted_at or updated_at
	// is newer (mirrors the official server's `clientDeletedAt > serverDeletedAt
	// || clientUpdatedAt > serverUpdatedAt`). This lets note deletions propagate.
	existing, _ := s.db.QueryContext(ctx, `SELECT updated_at, deleted_at FROM notes WHERE user_id=? AND note_id=?`, userID, noteID)
	var oldUpdated, oldDeleted *int64
	if existing != nil {
		defer existing.Close()
		if existing.Next() {
			var u, d sql.NullInt64
			if existing.Scan(&u, &d) == nil {
				if u.Valid {
					vv := u.Int64
					oldUpdated = &vv
				}
				if d.Valid {
					vv := d.Int64
					oldDeleted = &vv
				}
			}
		}
	}
	if oldUpdated != nil || oldDeleted != nil {
		clientNewer := false
		if deletedAt != nil && (oldDeleted == nil || *deletedAt > *oldDeleted) {
			clientNewer = true
		}
		if updatedAt != nil && (oldUpdated == nil || *updatedAt > *oldUpdated) {
			clientNewer = true
		}
		if !clientNewer {
			return nil
		}
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO notes (user_id,note_id,updated_at,deleted_at,data)
		VALUES (?,?,?,?,?)
		ON CONFLICT(user_id,note_id) DO UPDATE SET updated_at=excluded.updated_at, deleted_at=excluded.deleted_at, data=excluded.data`,
		userID, noteID, updatedAt, deletedAt, string(data))
	return err
}

func (s *SqliteStore) PullNotes(ctx context.Context, userID string, sinceMs int64, book, metaHash string) ([][]byte, error) {
	// Deleted notes only bump deleted_at, so the cursor must consider both
	// columns or deletions would never reach other devices.
	query := `
		SELECT data FROM notes
		WHERE user_id=? AND (COALESCE(updated_at,0) > ? OR COALESCE(deleted_at,0) > ?)`
	args := []interface{}{userID, sinceMs, sinceMs}
	query, args = filterJSONColumn(query, args, "data", book, metaHash)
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

// filterJSONColumn narrows a query to one book by reading the book hash and
// meta hash out of the stored JSON document.
//
// The per-book filter lives in SQL rather than in Go so a pull for one book
// does not walk the user's whole note/config history.
func filterJSONColumn(query string, args []interface{}, column, book, metaHash string) (string, []interface{}) {
	switch {
	case book != "" && metaHash != "":
		query += ` AND (json_extract(` + column + `,'$.book_hash')=? OR json_extract(` + column + `,'$.meta_hash')=?)`
		args = append(args, book, metaHash)
	case book != "":
		query += ` AND json_extract(` + column + `,'$.book_hash')=?`
		args = append(args, book)
	case metaHash != "":
		query += ` AND json_extract(` + column + `,'$.meta_hash')=?`
		args = append(args, metaHash)
	}
	return query, args
}

func (s *SqliteStore) UpsertConfig(ctx context.Context, userID string, data []byte) error {
	// One config row per book, keyed by book_hash.
	var configID string
	var updatedAt *int64
	if err := jsonUnmarshalField(data, "book_hash", &configID); err != nil {
		return err
	}
	if err := jsonUnmarshalField(data, "updated_at", &updatedAt); err != nil {
		return err
	}
	existing, _ := s.db.QueryContext(ctx, `SELECT updated_at FROM configs WHERE user_id=? AND config_id=?`, userID, configID)
	var old *int64
	if existing != nil {
		defer existing.Close()
		if existing.Next() {
			var v sql.NullInt64
			if existing.Scan(&v) == nil && v.Valid {
				vv := v.Int64
				old = &vv
			}
		}
	}
	if old != nil && updatedAt != nil && *updatedAt < *old {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO configs (user_id,config_id,updated_at,data)
		VALUES (?,?,?,?)
		ON CONFLICT(user_id,config_id) DO UPDATE SET updated_at=excluded.updated_at, data=excluded.data`,
		userID, configID, updatedAt, string(data))
	return err
}

func (s *SqliteStore) PullConfigs(ctx context.Context, userID string, sinceMs int64, book, metaHash string) ([][]byte, error) {
	query := `SELECT data FROM configs WHERE user_id=? AND COALESCE(updated_at,0) > ?`
	args := []interface{}{userID, sinceMs}
	query, args = filterJSONColumn(query, args, "data", book, metaHash)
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

// GetConfig returns the stored config document for a book, or nil.
func (s *SqliteStore) GetConfig(ctx context.Context, userID, bookHash string) ([]byte, error) {
	var data string
	err := s.db.QueryRowContext(ctx,
		`SELECT data FROM configs WHERE user_id=? AND config_id=?`, userID, bookHash).Scan(&data)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return []byte(data), nil
}

func (s *SqliteStore) UpsertStatBooks(ctx context.Context, rows []StatBookRow) error {
	for _, r := range rows {
		_, err := s.db.ExecContext(ctx, `
			INSERT INTO stat_books (user_id,book_hash,title,authors,updated_at_ms,deleted_at)
			VALUES (?,?,?,?,?,?)
			ON CONFLICT(user_id,book_hash) DO UPDATE SET
				title=excluded.title, authors=excluded.authors, updated_at_ms=excluded.updated_at_ms, deleted_at=excluded.deleted_at`,
			r.UserID, r.BookHash, r.Title, r.Authors, r.UpdatedAtMs, r.DeletedAt)
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *SqliteStore) PullStatBooks(ctx context.Context, userID string, sinceMs int64) ([]StatBookRow, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT book_hash,title,authors,updated_at_ms,deleted_at FROM stat_books
		WHERE user_id=? AND COALESCE(updated_at_ms,0) > ? ORDER BY updated_at_ms ASC`, userID, sinceMs)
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

func (s *SqliteStore) UpsertStatPages(ctx context.Context, rows []StatPageRow) error {
	for _, r := range rows {
		// Keep the longer-duration session for the same (book, page, session)
		// key (mirrors the official server's pickWinningPages). A duplicate key
		// inside one batch collapses to its longest duration, so the statement
		// never needs to update a row twice.
		var oldDur sql.NullInt64
		_ = s.db.QueryRowContext(ctx,
			`SELECT duration FROM stat_pages WHERE user_id=? AND book_hash=? AND page=? AND start_time=?`,
			r.UserID, r.BookHash, r.Page, r.StartTime).Scan(&oldDur)
		if oldDur.Valid && r.Duration < oldDur.Int64 {
			continue
		}
		_, err := s.db.ExecContext(ctx, `
			INSERT INTO stat_pages (user_id,book_hash,page,start_time,duration,total_pages,ext,updated_at_ms,deleted_at)
			VALUES (?,?,?,?,?,?,?,?,?)
			ON CONFLICT(user_id,book_hash,page,start_time) DO UPDATE SET
				duration=excluded.duration, total_pages=excluded.total_pages,
				ext=COALESCE(excluded.ext, stat_pages.ext),
				updated_at_ms=excluded.updated_at_ms, deleted_at=excluded.deleted_at`,
			r.UserID, r.BookHash, r.Page, r.StartTime, r.Duration, r.TotalPages,
			extOrNil(r.Ext), r.UpdatedAtMs, r.DeletedAt)
		if err != nil {
			return err
		}
	}
	return nil
}

// extOrNil stores an absent `ext` as NULL rather than "{}", so the read path
// can tell "no extras" from "empty extras".
func extOrNil(raw json.RawMessage) interface{} {
	if len(raw) == 0 || string(raw) == "null" || string(raw) == "{}" {
		return nil
	}
	return string(raw)
}

// PullStatPages returns page events since the cursor.
//
// limit<=0 returns everything (the client's un-paged path). A positive limit
// returns one page completed to the trailing updated_at_ms: batch pushes stamp
// one timestamp per statement, so a strict `> cursor` walk would otherwise
// skip the rest of a batch split by the page boundary.
func (s *SqliteStore) PullStatPages(ctx context.Context, userID string, sinceMs int64, book string, limit int) ([]StatPageRow, error) {
	query := `
		SELECT book_hash,page,start_time,duration,total_pages,ext,updated_at_ms,deleted_at FROM stat_pages
		WHERE user_id=? AND COALESCE(updated_at_ms,0) > ?`
	args := []interface{}{userID, sinceMs}
	if book != "" {
		query += ` AND book_hash=?`
		args = append(args, book)
	}
	query += ` ORDER BY updated_at_ms ASC`
	if limit > 0 {
		query += ` LIMIT ?`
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
	// Complete the page to the trailing timestamp so the cursor can advance
	// with a strict `>` without skipping ties.
	tail := out[len(out)-1].UpdatedAtMs
	if tail == nil {
		return out, nil
	}
	tieQuery := `
		SELECT book_hash,page,start_time,duration,total_pages,ext,updated_at_ms,deleted_at FROM stat_pages
		WHERE user_id=? AND updated_at_ms=?`
	tieArgs := []interface{}{userID, *tail}
	if book != "" {
		tieQuery += ` AND book_hash=?`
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

// hlcMax returns the lexicographically greater HLC (client HLC format guarantees
// lexicographic order == time order).
func hlcMax(a, b string) string {
	if a > b {
		return a
	}
	return b
}

// UpsertReplica merges one incoming replica row into the stored one and
// returns the merged state.
//
// The merge is field-level CRDT (see mergeReplicaRow), NOT a whole-row
// last-writer-wins: two devices editing different fields of the same replica
// concurrently must both keep their edit, a tombstone must never be revived by
// a field write, and a manifest-less push must not clear a committed manifest.
// A whole-row overwrite here silently dropped data.
func (s *SqliteStore) UpsertReplica(ctx context.Context, r ReplicaRow) (ReplicaRow, error) {
	existing, err := s.getReplica(ctx, r.UserID, r.Kind, r.ReplicaID)
	if err != nil {
		return ReplicaRow{}, err
	}
	final := r
	if existing != nil {
		final = mergeReplicaRow(*existing, r)
		final.UserID, final.Kind, final.ReplicaID = r.UserID, r.Kind, r.ReplicaID
	} else if len(final.FieldsJSONB) == 0 {
		// A brand-new row with no fields still needs a JSON object, matching
		// the column default in the official schema.
		final.FieldsJSONB = []byte("{}")
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO replicas (user_id,kind,replica_id,fields_jsonb,manifest_jsonb,deleted_at_ts,reincarnation,updated_at_ts,schema_version)
		VALUES (?,?,?,?,?,?,?,?,?)
		ON CONFLICT(user_id,kind,replica_id) DO UPDATE SET
			fields_jsonb=excluded.fields_jsonb, manifest_jsonb=excluded.manifest_jsonb,
			deleted_at_ts=excluded.deleted_at_ts, reincarnation=excluded.reincarnation,
			updated_at_ts=excluded.updated_at_ts, schema_version=excluded.schema_version`,
		final.UserID, final.Kind, final.ReplicaID, string(final.FieldsJSONB),
		nullableStringOrNil(final.ManifestJSONB),
		final.DeletedAtTS, final.Reincarnation, final.UpdatedAtTS, final.SchemaVersion); err != nil {
		return ReplicaRow{}, err
	}
	return final, nil
}

// getReplica loads one stored replica row, or nil when it does not exist.
func (s *SqliteStore) getReplica(ctx context.Context, userID, kind, replicaID string) (*ReplicaRow, error) {
	var r ReplicaRow
	var fields sql.NullString
	var manifest, deletedAtTS, reinc sql.NullString
	err := s.db.QueryRowContext(ctx, `
		SELECT fields_jsonb,manifest_jsonb,deleted_at_ts,reincarnation,updated_at_ts,schema_version
		FROM replicas WHERE user_id=? AND kind=? AND replica_id=?`,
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
//
// limit bounds the response like the official server's `.limit(1000)`: an
// unbounded pull over a replica kind with many rows would put the whole table
// in one response.
func (s *SqliteStore) PullReplicas(ctx context.Context, userID, kind string, sinceHlc *string, limit int) ([]ReplicaRow, error) {
	since := ""
	if sinceHlc != nil {
		since = *sinceHlc
	}
	if limit <= 0 {
		limit = defaultReplicaPullLimit
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT replica_id,fields_jsonb,manifest_jsonb,deleted_at_ts,reincarnation,updated_at_ts,schema_version
		FROM replicas WHERE user_id=? AND kind=? AND updated_at_ts > ? ORDER BY updated_at_ts ASC LIMIT ?`,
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
		// A NULL manifest means "binaries pending" to the client; keep it nil
		// rather than materialising an empty object.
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

func (s *SqliteStore) PullReplicasBatch(ctx context.Context, userID string, cursors []ReplicaCursor) (map[string][]ReplicaRow, error) {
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

func (s *SqliteStore) UpsertReplicaKey(ctx context.Context, userID, alg, saltID, salt string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO replica_keys (user_id,salt_id,alg,salt,created_at)
		VALUES (?,?,?,?,?)
		ON CONFLICT(user_id,salt_id) DO UPDATE SET alg=excluded.alg, salt=excluded.salt, created_at=excluded.created_at`,
		userID, saltID, alg, salt, time.Now().UTC().Format(time.RFC3339))
	return err
}

// ListReplicaKeys returns the user's salt envelopes, newest first.
//
// The order is part of the contract: the client takes `rows[0]` as the ACTIVE
// salt when deriving the encryption key (src/libs/crypto/session.ts). Returning
// the oldest first made a rotated passphrase keep encrypting under the old salt.
func (s *SqliteStore) ListReplicaKeys(ctx context.Context, userID string) ([]ReplicaKeyRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT salt_id,alg,salt,created_at FROM replica_keys WHERE user_id=? ORDER BY created_at DESC`, userID)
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
// Deleting only the salt rows left the ciphertext on disk, so the payload the
// user asked to be forgotten survived. Mirrors replica_keys_forget() in
// docker/volumes/db/migrations/010_replica_keys_forget.sql.
func (s *SqliteStore) DeleteReplicaKeys(ctx context.Context, userID string) error {
	if err := s.scrubReplicaCiphertext(ctx, userID); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM replica_keys WHERE user_id=?`, userID)
	return err
}

// scrubReplicaCiphertext strips cipher envelopes from every replica row of a
// user in one transaction, leaving plaintext fields untouched.
func (s *SqliteStore) scrubReplicaCiphertext(ctx context.Context, userID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx,
		`SELECT kind,replica_id,fields_jsonb FROM replicas WHERE user_id=?`, userID)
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
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	for _, t := range targets {
		stripped, changed := stripCipherEnvelopes([]byte(t.fields))
		if !changed {
			continue
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE replicas SET fields_jsonb=? WHERE user_id=? AND kind=? AND replica_id=?`,
			string(stripped), userID, t.kind, t.replicaID); err != nil {
			return err
		}
	}
	return tx.Commit()
}
