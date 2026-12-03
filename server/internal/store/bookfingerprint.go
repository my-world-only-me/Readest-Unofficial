package store

import "context"

// BookFingerprintStore maps a book's content digest to the account that stored it.
//
// The digest is per account: two accounts holding the same book is normal, and a
// lookup that ignored the account would tell one user what another has.
type BookFingerprintStore interface {
	// SaveBookFingerprint records that key now holds a book whose bytes hash to
	// fingerprint. Re-recording the same pair is a no-op.
	SaveBookFingerprint(ctx context.Context, userID, key, fingerprint string) error
	// FindBookByFingerprint returns the key this account stored with that digest,
	// or "" when it has none.
	FindBookByFingerprint(ctx context.Context, userID, fingerprint string) (string, error)
	// DeleteBookFingerprint drops the record for a key, used when the file goes.
	DeleteBookFingerprint(ctx context.Context, userID, key string) error
}
