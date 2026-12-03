package store

import "context"

// DeviceCodeRow is one pending device sign-in (RFC 8628).
//
// Only the digest of the device code is stored: the plaintext is returned once to
// the device, and a database read must not be able to mint a token. The user code
// is stored as shown because the owner types it into a browser.
type DeviceCodeRow struct {
	DeviceCodeHash string
	UserCode       string
	// UserID is empty until the owner approves the code.
	UserID    string
	Username  string
	ExpiresAt string
	CreatedAt string
}

// DeviceCodeStore persists device authorization grants.
type DeviceCodeStore interface {
	// CreateDeviceCode records a new pending code.
	CreateDeviceCode(ctx context.Context, row DeviceCodeRow) error
	// ApproveDeviceCode binds a pending, unexpired user code to an account. It
	// reports false when no such code is waiting.
	ApproveDeviceCode(ctx context.Context, userCode, userID, username, now string) (bool, error)
	// ClaimDeviceCode deletes and returns an approved, unexpired code, so exactly
	// one poll can mint a token.
	ClaimDeviceCode(ctx context.Context, deviceCodeHash, now string) (*DeviceCodeRow, error)
	// DeleteExpiredDeviceCodes clears codes past their expiry.
	DeleteExpiredDeviceCodes(ctx context.Context, now string) (int64, error)
}
