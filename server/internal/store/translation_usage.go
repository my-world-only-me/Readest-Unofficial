package store

import "context"

// Translation quota accounting.
//
// The client counts translation characters itself, in localStorage — which a user
// can clear, and which no server can see. The daily allowance (500K on `pro`) is
// therefore advisory unless the server counts too.
//
// This is that counter: one row per (account, UTC day), incremented by whatever a
// translate request actually sent upstream.
type TranslationUsageStore interface {
	// AddTranslationChars adds to an account's usage for the given UTC day and
	// returns the total after the increment.
	//
	// One call, not read-then-write: two concurrent translates would otherwise
	// both see the old total and both be allowed past the limit.
	AddTranslationChars(ctx context.Context, userID, day string, chars int64) (int64, error)
	// GetTranslationChars returns the account's usage for the day, 0 when absent.
	GetTranslationChars(ctx context.Context, userID, day string) (int64, error)
	// DeleteTranslationUsage clears the account's counters, for account deletion.
	DeleteTranslationUsage(ctx context.Context, userID string) error
}
