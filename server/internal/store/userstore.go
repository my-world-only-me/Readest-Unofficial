package store

import (
	"context"
	"errors"
)

// ErrUserExists reports a registration attempt for an address that already has
// an account. It is a sentinel so the handler can map it to 409 without parsing
// driver error text.
var ErrUserExists = errors.New("user already exists")

// ErrIdentityExists reports an identity already linked to an account.
var ErrIdentityExists = errors.New("identity already linked")

// UserRow is a stored account.
type UserRow struct {
	ID           string
	Email        string
	PasswordHash string
	Plan         string
	// DisplayName is the nickname the profile header shows. Empty means "fall
	// back to the email", which is what the client does with a missing value.
	DisplayName string
	// AvatarURL is an absolute http(s) URL, or empty for the placeholder.
	AvatarURL string
	CreatedAt string
	UpdatedAt string
}

// IdentityRow links an external provider subject to a local account.
type IdentityRow struct {
	Provider  string // "github" | "google" | "oidc"
	Subject   string // the provider's own user id
	UserID    string
	Email     string
	CreatedAt string
}

// UserStore is the account side of the metadata backend.
//
// It is separate from MetadataStore so the sync/storage handlers never gain a
// way to enumerate accounts: only the auth paths take this interface.
type UserStore interface {
	// CreateUser inserts an account. It returns ErrUserExists when the address
	// is already taken (including a concurrent insert).
	CreateUser(ctx context.Context, u UserRow) error
	// CreateFirstUser inserts an account only when no account exists yet, so a
	// fresh deployment can be claimed exactly once. Returns ErrUserExists when
	// someone already got there.
	CreateFirstUser(ctx context.Context, u UserRow) error
	GetUserByID(ctx context.Context, id string) (*UserRow, error)
	GetUserByEmail(ctx context.Context, email string) (*UserRow, error)
	// CountUsers reports how many accounts exist; used to decide whether the
	// deployment is still claimable.
	CountUsers(ctx context.Context) (int, error)
	// UpdateUserPassword replaces the stored credential.
	UpdateUserPassword(ctx context.Context, id, passwordHash, updatedAt string) error
	// UpdateUserEmail changes the address, refusing one already in use.
	UpdateUserEmail(ctx context.Context, id, email, updatedAt string) error
	// UpdateDisplayName sets the nickname shown in the profile header.
	UpdateDisplayName(ctx context.Context, id, displayName string) error
	// UpdateAvatarURL sets the avatar image URL.
	UpdateAvatarURL(ctx context.Context, id, avatarURL string) error
	// DeleteUser removes the account and every row it owns.
	DeleteUser(ctx context.Context, id string) error
	// DeleteUserLibrary erases the account's synced library but keeps the
	// account itself (the profile page's "delete all books").
	DeleteUserLibrary(ctx context.Context, id string) error

	GetIdentity(ctx context.Context, provider, subject string) (*IdentityRow, error)
	CreateIdentity(ctx context.Context, i IdentityRow) error
	// ListIdentities returns the links of one account.
	ListIdentities(ctx context.Context, userID string) ([]IdentityRow, error)
	// DeleteIdentity unlinks one provider identity.
	DeleteIdentity(ctx context.Context, provider, subject string) error
}
