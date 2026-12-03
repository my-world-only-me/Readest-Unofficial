// Package user holds the account model and the credential primitives shared by
// the login handler and the OAuth callback.
//
// It deliberately depends on nothing else in the server: the store persists
// these values, the auth package turns them into tokens, and neither has to
// know how a password is hashed.
package user

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
)

// Account is the identity a token is minted for.
type Account struct {
	// ID is the data namespace: every row in every table is keyed by it.
	ID string
	// Email is optional; an OAuth provider may not release one.
	Email string
	// Plan is what the client reads to decide whether to gate features. This
	// server always reports a paid-equivalent plan so the client does not apply
	// the upstream subscription limits.
	Plan string
}

// hashIterations is the PBKDF2 work factor. OWASP's current guidance for
// PBKDF2-HMAC-SHA256 is 600k; the cost is ~0.2s per login on a small VPS, which
// the login limiter already bounds.
//
// It is a variable so tests can lower it: hashing 600k rounds per test case
// would dominate the suite's runtime.
var hashIterations = 600_000

// SetIterationsForTest lowers the work factor for a test binary. It is a no-op
// in production code, which never calls it, and it never raises the value above
// the production default.
func SetIterationsForTest(n int) {
	if n > 0 && n < hashIterations {
		hashIterations = n
	}
}

// hashAlgorithm tags the stored encoding so the work factor can be raised later
// without invalidating existing hashes.
const hashAlgorithm = "pbkdf2-sha256"

// HashPassword returns a self-describing credential string:
//
//	pbkdf2-sha256$<iterations>$<salt base64>$<derived key base64>
//
// Storing the parameters alongside the digest is what makes a future work-factor
// bump a no-op for existing accounts: VerifyPassword reads them back out.
func HashPassword(password string) (string, error) {
	if password == "" {
		return "", fmt.Errorf("empty password")
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("generate salt: %w", err)
	}
	key, err := pbkdf2.Key(sha256.New, password, salt, hashIterations, 32)
	if err != nil {
		return "", fmt.Errorf("derive key: %w", err)
	}
	return fmt.Sprintf("%s$%d$%s$%s",
		hashAlgorithm,
		hashIterations,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key),
	), nil
}

// VerifyPassword reports whether password matches the stored credential.
//
// A malformed or foreign encoding is a non-match, never an error: a caller
// cannot distinguish "unknown account" from "wrong password", which is exactly
// what the login handler needs, and a corrupted row must not crash a request.
func VerifyPassword(encoded, password string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 4 || parts[0] != hashAlgorithm {
		return false
	}
	iterations, err := strconv.Atoi(parts[1])
	if err != nil || iterations < 1000 {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[2])
	if err != nil {
		return false
	}
	want, err := base64.RawStdEncoding.DecodeString(parts[3])
	if err != nil {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, password, salt, iterations, len(want))
	if err != nil {
		return false
	}
	// Constant-time: a byte-wise short-circuit would leak how much of the
	// digest matched.
	return subtle.ConstantTimeCompare(got, want) == 1
}

// NormalizeEmail lower-cases and trims an address so the same person cannot end
// up with two accounts by capitalising differently.
func NormalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

// maxEmailLen bounds an address; RFC 5321 caps the whole path at 254.
const maxEmailLen = 254

// ValidateEmail reports why an address is unusable, or "" when it is fine.
//
// This is a shape check, not RFC 5322: the only thing the server needs is an
// unambiguous, bounded key it can look an account up by.
func ValidateEmail(email string) string {
	e := NormalizeEmail(email)
	if e == "" {
		return "email is required"
	}
	if len(e) > maxEmailLen {
		return "email is too long"
	}
	at := strings.LastIndex(e, "@")
	if at <= 0 || at == len(e)-1 {
		return "email is not a valid address"
	}
	if strings.ContainsAny(e, " \t\r\n") {
		return "email must not contain whitespace"
	}
	if !strings.Contains(e[at+1:], ".") {
		return "email is not a valid address"
	}
	return ""
}

// MinPasswordLen is the shortest accepted password. Length is the only rule: a
// composition requirement would push users towards "Password1!" rather than
// something actually hard to guess.
const MinPasswordLen = 8

// MaxPasswordLen bounds the input so a multi-megabyte "password" cannot be used
// to burn CPU in PBKDF2.
const MaxPasswordLen = 1024

// ValidatePassword reports why a password is unusable, or "" when it is fine.
func ValidatePassword(password string) string {
	if password == "" {
		return "password is required"
	}
	if len(password) < MinPasswordLen {
		return fmt.Sprintf("password must be at least %d characters", MinPasswordLen)
	}
	if len(password) > MaxPasswordLen {
		return "password is too long"
	}
	return ""
}

// NewID returns a fresh, filesystem-safe account id.
//
// The id is also the local storage prefix ("<id>/Readest/..."), so it must
// contain nothing a path could interpret: lower-case hex only.
func NewID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate id: %w", err)
	}
	return "u_" + hex.EncodeToString(b), nil
}
