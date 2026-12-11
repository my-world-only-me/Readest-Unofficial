package store

import "context"

// StorageAliasStore maps the key a client sees to the key an object is stored
// under.
//
// The Readest client owns its own cloud file paths: it uploads to
// "Readest/Books/<hash>/<name>.epub" and later asks for that same path back. The
// key therefore cannot be rewritten freely — a deployment that renames objects
// has to remember both ends.
//
// That is what this store is for. With opaque storage names enabled, the object
// on disk carries a random name while the client keeps using the readable one;
// every read resolves logical -> physical and every list resolves back.
type StorageAliasStore interface {
	// SaveStorageAlias records that logicalKey is stored as physicalKey.
	// Re-recording the same pair is a no-op.
	SaveStorageAlias(ctx context.Context, userID, logicalKey, physicalKey string) error
	// ResolveStorageAlias returns the physical key for a logical key, or "" when
	// this account has no alias for it (an upload from before the feature was
	// switched on, for example).
	ResolveStorageAlias(ctx context.Context, userID, logicalKey string) (string, error)
	// ReverseStorageAlias returns the logical key for a physical key, or "" when
	// the object was stored under its own name. List uses it so callers keep
	// seeing the paths they wrote.
	ReverseStorageAlias(ctx context.Context, userID, physicalKey string) (string, error)
	// DeleteStorageAlias drops the alias for a logical key, used when the object
	// goes away.
	DeleteStorageAlias(ctx context.Context, userID, logicalKey string) error
}
