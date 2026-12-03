package store

import "context"

// SessionRow is one signed-in device.
//
// A row is created whenever a token is issued, so the profile page can list the
// devices on the account and sign another one out. `ID` is the token's
// session_id claim, which is what makes "this device" distinguishable from the
// others without fingerprinting.
type SessionRow struct {
	ID           string
	UserID       string
	UserAgent    string
	CreatedAt    string
	LastActiveAt string
}

// SessionStore records signed-in devices.
type SessionStore interface {
	// CreateSession records a newly issued token.
	CreateSession(ctx context.Context, s SessionRow) error
	// TouchSession updates last_active_at, ignoring an unknown id so a token
	// issued before this table existed keeps working.
	TouchSession(ctx context.Context, id, lastActiveAt string) error
	// ListSessions returns the account's devices, most recently active first.
	ListSessions(ctx context.Context, userID string) ([]SessionRow, error)
	// DeleteSessions removes specific sessions, scoped to the owner so one
	// account can never sign out another's device.
	DeleteSessions(ctx context.Context, userID string, ids []string) error
	// DeleteOtherSessions signs out everything except keepID ("" = all), which
	// backs both "sign out other devices" and password changes.
	DeleteOtherSessions(ctx context.Context, userID, keepID string) error
}
