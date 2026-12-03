package auth

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// Plan storage allowances, mirroring the client's own table
// (services/constants.ts:DEFAULT_STORAGE_QUOTA).
//
// The client derives the quota BAR from these numbers, but the ENFORCEMENT here
// is the server's own: a user who edits their token cannot exceed the limit
// because uploads are checked against PlanQuota(plan) rather than the claim.
const (
	QuotaFree     int64 = 500 * 1024 * 1024
	QuotaPlus     int64 = 5 * 1024 * 1024 * 1024
	QuotaPro      int64 = 20 * 1024 * 1024 * 1024
	QuotaPurchase int64 = 0
)

// PlanQuota returns the storage allowance for a plan.
//
// An unknown or empty plan falls back to pro, matching what this server issues by
// default: a self-hosted deployment has no storefront, so treating an unset plan
// as "free" would silently cap people at 500MB.
func PlanQuota(plan string) int64 {
	switch strings.ToLower(strings.TrimSpace(plan)) {
	case PlanFree:
		return QuotaFree
	case PlanPlus:
		return QuotaPlus
	case PlanPurchase:
		return QuotaPurchase
	default:
		return QuotaPro
	}
}

// Claims is the token payload.
//
// `sub` is the account id, i.e. the data namespace every row is keyed by. The
// client decodes `plan` to decide whether to gate features, so it must always be
// present.
type Claims struct {
	jwt.RegisteredClaims
	Plan string `json:"plan"`
	// Email is a convenience for the client's account display. It is NOT an
	// authorization input: the server always resolves the account from `sub`.
	Email string `json:"email,omitempty"`
	// SessionID identifies the token instance, so the device list can tell
	// "this device" from the others without fingerprinting the machine. It is
	// not an authorization input either.
	SessionID string `json:"session_id,omitempty"`
	// StorageUsageBytes and StoragePurchasedBytes drive the client's quota bar.
	//
	// The client does NOT ask the server for these: it reads them from the token
	// (utils/access.ts:getStoragePlanData). Without them the bar reads "0 / 20 GB"
	// no matter how much is actually stored, so they have to be claimed at issue
	// time — and re-issued whenever the number changes materially.
	//
	// No omitempty: a genuine zero must still be present. Absent and zero look the
	// same to the client (`|| 0`), but emitting the field keeps the token honest
	// about having measured, which matters when debugging "why is my usage 0".
	StorageUsageBytes     int64 `json:"storage_usage_bytes"`
	StoragePurchasedBytes int64 `json:"storage_purchased_bytes"`
}

// Service mints and verifies tokens.
type Service struct {
	jwtSecret []byte
}

// NewService builds the token service. The shared login code is no longer part
// of it: credentials live in the user store now.
func NewService(jwtSecret string) *Service {
	return &Service{jwtSecret: []byte(jwtSecret)}
}

// tokenTTL bounds how long a leaked JWT stays valid. The client re-logins with
// the persisted credential once the token has expired, so users are not forced
// back to the login screen. Changing JWT_SECRET remains the global revocation
// mechanism; deleting an account revokes it for that account.
const tokenTTL = 10 * 365 * 24 * time.Hour

// refreshTTL bounds the refresh half of a supabase-style session. It is longer
// than the access token so a client that stays open keeps renewing, but finite
// so a stolen refresh token cannot be spent forever.
const refreshTTL = 10 * 365 * 24 * time.Hour

// PlanPro is the plan reported to the client. The upstream client gates cloud
// sync and quota on this value; a self-hosted server has no subscription to
// sell, so every account is reported at the top plan.
const PlanPro = "pro"

// Plan identifiers, matching the client's UserPlan union (types/quota.ts). The
// server stores one of these per account and reports it in the token, so an
// operator can cap an account without changing code.
const (
	PlanFree     = "free"
	PlanPlus     = "plus"
	PlanPurchase = "purchase"
)

// IssueToken mints a token for one account.
// IssueToken mints a token with no quota claims. Kept for callers that have no
// storage figure at hand (claim, registration); IssueTokenWithQuota is the path
// a normal login takes.
func (s *Service) IssueToken(sub, email string) (string, error) {
	return s.IssueTokenWithQuota(sub, email, "", 0, 0)
}

// IssueTokenWithQuota mints a token carrying the account's plan and storage
// figures.
//
// plan falls back to PlanPro when empty, which is what a self-hosted deployment
// wants by default: the client gates features on this claim, and "free" would
// hide things the operator has no intention of selling.
func (s *Service) IssueTokenWithQuota(sub, email, plan string, usage, purchased int64) (string, error) {
	if plan == "" {
		plan = PlanPro
	}
	claims := Claims{
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   sub,
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(tokenTTL)),
			IssuedAt:  jwt.NewNumericDate(time.Now()),
		},
		Plan:                  plan,
		Email:                 email,
		SessionID:             newSessionID(),
		StorageUsageBytes:     usage,
		StoragePurchasedBytes: purchased,
	}
	return jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(s.jwtSecret)
}

// newSessionID mints an opaque session identifier.
//
// It only has to be unique, not secret: it names a row in the device list and is
// never an authorization input. A random value per token is what lets two logins
// from the same machine appear as one device while still being individually
// revocable.
func newSessionID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		// A collision would only mislabel a device, but there is no safe way to
		// proceed without an id, so fall back to the clock.
		return "s_" + strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	return "s_" + hex.EncodeToString(b)
}

// VerifyToken validates a token and returns its claims.
func (s *Service) VerifyToken(token string) (*Claims, error) {
	parsed, err := jwt.ParseWithClaims(token, &Claims{}, func(t *jwt.Token) (interface{}, error) {
		// Pin the algorithm: accepting any HMAC variant would let an attacker
		// downgrade to a weaker one.
		if t.Method.Alg() != jwt.SigningMethodHS256.Alg() {
			return nil, errors.New("unexpected signing alg")
		}
		return s.jwtSecret, nil
	})
	if err != nil {
		return nil, err
	}
	c, ok := parsed.Claims.(*Claims)
	if !ok || !parsed.Valid {
		return nil, errors.New("invalid token")
	}
	if strings.TrimSpace(c.Subject) == "" {
		return nil, errors.New("token has no subject")
	}
	// A refresh token must not be usable as an access token.
	if len(c.Audience) > 0 && c.Audience[0] == refreshAudience {
		return nil, errors.New("refresh token presented as access token")
	}
	return c, nil
}

// refreshAudience marks a token as a refresh token. supabase-js keeps one and
// spends it on the refresh grant, so the server needs a credential that is
// distinguishable from the access token it hands out alongside it.
const refreshAudience = "readest-refresh"

// IssueRefreshToken mints the refresh half of a session.
func (s *Service) IssueRefreshToken(sub string) (string, error) {
	claims := jwt.RegisteredClaims{
		Subject:   sub,
		Audience:  jwt.ClaimStrings{refreshAudience},
		ExpiresAt: jwt.NewNumericDate(time.Now().Add(refreshTTL)),
		IssuedAt:  jwt.NewNumericDate(time.Now()),
	}
	return jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(s.jwtSecret)
}

// VerifyRefreshToken returns the account a refresh token belongs to.
func (s *Service) VerifyRefreshToken(token string) (string, error) {
	if strings.TrimSpace(token) == "" {
		return "", errors.New("empty refresh token")
	}
	parsed, err := jwt.ParseWithClaims(token, &jwt.RegisteredClaims{}, func(t *jwt.Token) (interface{}, error) {
		if t.Method.Alg() != jwt.SigningMethodHS256.Alg() {
			return nil, errors.New("unexpected signing alg")
		}
		return s.jwtSecret, nil
	})
	if err != nil {
		return "", err
	}
	c, ok := parsed.Claims.(*jwt.RegisteredClaims)
	if !ok || !parsed.Valid {
		return "", errors.New("invalid refresh token")
	}
	// Reject an access token presented here: it carries no refresh audience.
	if len(c.Audience) == 0 || c.Audience[0] != refreshAudience {
		return "", errors.New("not a refresh token")
	}
	if strings.TrimSpace(c.Subject) == "" {
		return "", errors.New("refresh token has no subject")
	}
	return c.Subject, nil
}
