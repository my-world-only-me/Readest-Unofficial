package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// Backends holds the configuration needed to construct storage backends.
// It is decoupled from the main Config to avoid an import cycle.
type Backends struct {
	MetadataBackend string // "sqlite" | "postgres"
	MetadataDSN     string // sqlite file path or postgres URL
	StorageKind     string // "local" | "s3"
	LocalRoot       string
	S3Endpoint      string
	S3Bucket        string
	S3AccessKey     string
	S3SecretKey     string
	S3Region        string
	S3UsePathStyle  bool
	// S3Secure selects https for the endpoint. Hosted S3 providers all require it;
	// a local MinIO without TLS needs false.
	S3Secure bool
	// S3UserAgent, when set, replaces the User-Agent on every request. Some
	// providers bind a credential to a client application and reject others.
	S3UserAgent string
	// S3Prefix puts every object under one directory in the bucket. A
	// provider-issued bucket is usually shared, so Readest's tree should not sit at
	// the root. Empty keeps the old root-level layout.
	S3Prefix string
	// S3CacheDir spools objects locally so ranged reads do not re-transfer them
	// from a provider that ignores Range. Empty disables the cache.
	S3CacheDir string
	// S3CacheBytes bounds that spool. Zero uses 2 GiB.
	S3CacheBytes int64
}

type BookRow struct {
	ID        string
	UserID    string
	BookHash  string
	MetaHash  string
	UpdatedAt *int64 // epoch ms
	DeletedAt *int64
	SyncedAt  string // ISO
	Data      []byte // DB-shaped BookRecord JSON (see sync/transform.go)
}

type ReplicaRow struct {
	UserID        string
	Kind          string
	ReplicaID     string
	FieldsJSONB   []byte
	ManifestJSONB []byte
	DeletedAtTS   *string // Hlc
	Reincarnation *string
	UpdatedAtTS   string // Hlc
	SchemaVersion int
}

type StatBookRow struct {
	UserID      string `json:"user_id"`
	BookHash    string `json:"book_hash"`
	Title       string `json:"title"`
	Authors     string `json:"authors"`
	UpdatedAtMs *int64 `json:"updated_at_ms"`
	DeletedAt   *int64 `json:"deleted_at"`
}

type StatPageRow struct {
	UserID     string `json:"user_id"`
	BookHash   string `json:"book_hash"`
	Page       int    `json:"page"`
	StartTime  int64  `json:"start_time"`
	Duration   int64  `json:"duration"`
	TotalPages int64  `json:"total_pages"`
	// Ext carries reader-specific extras (reading speed, device) that the
	// client stores opaquely. Dropping it silently loses the reading-speed
	// samples the stats view is built from.
	Ext         json.RawMessage `json:"ext,omitempty"`
	UpdatedAtMs *int64          `json:"updated_at_ms"`
	DeletedAt   *int64          `json:"deleted_at"`
}

type ReplicaKeyRow struct {
	SaltID    string `json:"saltId"`
	Alg       string `json:"alg"`
	Salt      string `json:"salt"`
	CreatedAt string `json:"createdAt"`
}

type ReplicaCursor struct {
	Kind  string
	Since *string
}

// defaultReplicaPullLimit bounds one replica pull page, matching the official
// server's `.limit(1000)` on /api/sync/replicas.
const defaultReplicaPullLimit = 1000

type FileMeta struct {
	Key       string
	Size      int64
	BookHash  *string
	UpdatedAt string
}

type MetadataStore interface {
	UpsertBook(ctx context.Context, b BookRow) error
	UpsertBooks(ctx context.Context, userID string, books []BookRow) error
	GetBook(ctx context.Context, userID, bookHash string) (*BookRow, error)
	// StampBookUploaded marks a book row as uploaded (uploaded_at/updated_at/
	// synced_at) only when it carries no upload marker yet. Implementations MUST
	// do it as ONE conditional statement: a read-modify-write lets a stale
	// snapshot win row-level LWW and revert a push that landed in between.
	StampBookUploaded(ctx context.Context, userID, bookHash, isoNow string, nowMs int64) (bool, error)
	// PullBooks returns one page of the books delta ordered by the synced_at
	// cursor. book/metaHash narrow the pull to a single book, which the reader
	// uses when it pulls one book's row before opening it.
	PullBooks(ctx context.Context, userID, sinceISO string, limit int, book, metaHash string) ([]BookRow, error)
	UpsertNote(ctx context.Context, userID string, data []byte) error
	PullNotes(ctx context.Context, userID string, sinceMs int64, book, metaHash string) ([][]byte, error)
	UpsertConfig(ctx context.Context, userID string, data []byte) error
	PullConfigs(ctx context.Context, userID string, sinceMs int64, book, metaHash string) ([][]byte, error)
	// GetConfig returns the stored config document for a book, or nil.
	GetConfig(ctx context.Context, userID, bookHash string) ([]byte, error)
	UpsertStatBooks(ctx context.Context, rows []StatBookRow) error
	PullStatBooks(ctx context.Context, userID string, sinceMs int64) ([]StatBookRow, error)
	UpsertStatPages(ctx context.Context, rows []StatPageRow) error
	// PullStatPages returns page events. limit<=0 means "everything since the
	// cursor"; a positive limit returns one page, completed to the trailing
	// updated_at_ms so a strict `> cursor` walk cannot skip ties.
	PullStatPages(ctx context.Context, userID string, sinceMs int64, book string, limit int) ([]StatPageRow, error)
	UpsertReplica(ctx context.Context, r ReplicaRow) (ReplicaRow, error)
	PullReplicas(ctx context.Context, userID, kind string, sinceHlc *string, limit int) ([]ReplicaRow, error)
	PullReplicasBatch(ctx context.Context, userID string, cursors []ReplicaCursor) (map[string][]ReplicaRow, error)
	UpsertReplicaKey(ctx context.Context, userID, alg, saltID, salt string) error
	ListReplicaKeys(ctx context.Context, userID string) ([]ReplicaKeyRow, error)
	// DeleteReplicaKeys burns every cipher envelope on the user's replica rows
	// and drops the salts (see replica_keys_forget in the official schema).
	DeleteReplicaKeys(ctx context.Context, userID string) error

	// Vocabulary builder. The pull is a keyset over (updated_at, id): a batch
	// push stamps one timestamp for the whole batch, so an id tiebreak is what
	// keeps a page boundary from skipping rows.
	PullVocabulary(ctx context.Context, userID, sinceTs, sinceID string, limit int) ([]VocabularyRow, error)
	GetVocabularyRows(ctx context.Context, userID string, ids []string) ([]VocabularyRow, error)
	UpsertVocabulary(ctx context.Context, rows []VocabularyRow) error
	DeleteVocabulary(ctx context.Context, userID string) error
}

// NewMetadataStore constructs the configured metadata backend.
func NewMetadataStore(b Backends) (MetadataStore, error) {
	switch b.MetadataBackend {
	case "postgres":
		return NewPostgresStore(b.MetadataDSN)
	case "sqlite", "":
		dsn := strings.TrimPrefix(b.MetadataDSN, "file:")
		return NewSqliteStore(dsn)
	default:
		return nil, fmt.Errorf("unknown METADATA_BACKEND=%q", b.MetadataBackend)
	}
}
