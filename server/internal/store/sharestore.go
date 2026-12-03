package store

import "context"

// ShareRow is one persisted share.
//
// Shares used to live in memory, which meant every restart silently broke every
// link that had been handed out — a link the recipient already has in a chat
// window cannot be reissued. Persisting them costs one small table.
type ShareRow struct {
	Token     string
	UserID    string
	BookHash  string
	Title     string
	Author    string
	Format    string
	CFI       string
	CreatedAt string
	ExpiresAt string
	RevokedAt string
	Downloads int64
}

// ShareStore persists book shares.
//
// Deliberately separate from MetadataStore: shares are a small, self-contained
// concern, and the sync interface is already wide enough that adding six methods
// to it for this would make every backend implement more than it needs.
type ShareStore interface {
	// CreateShare records a new share.
	CreateShare(ctx context.Context, s ShareRow) error
	// GetShare returns one share by token, or nil when absent.
	GetShare(ctx context.Context, token string) (*ShareRow, error)
	// ListShares returns an account's shares, newest first.
	ListShares(ctx context.Context, userID string) ([]ShareRow, error)
	// RevokeShare marks a share revoked, scoped to the owner so one account cannot
	// revoke another's link.
	RevokeShare(ctx context.Context, userID, token, revokedAt string) error
	// IncrementShareDownloads bumps the counter.
	IncrementShareDownloads(ctx context.Context, token string) error
	// DeleteExpiredShares removes shares past their expiry, so the table does not
	// grow without bound on a long-lived deployment.
	DeleteExpiredShares(ctx context.Context, before string) (int64, error)
}
