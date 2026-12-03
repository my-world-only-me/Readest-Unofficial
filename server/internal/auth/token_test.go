package auth

import (
	"testing"

	"github.com/golang-jwt/jwt/v5"
)

// forgeHS512 signs a token with HS512 to prove the verifier pins the algorithm.
//
// Accepting any HMAC variant is a classic JWT weakness: an attacker who learns
// nothing more than the secret's existence can still claim a different
// guarantee level, and a verifier that trusts the header lets them.
func forgeHS512(t *testing.T, secret, subject string) string {
	t.Helper()
	claims := jwt.RegisteredClaims{Subject: subject}
	tok := jwt.NewWithClaims(jwt.SigningMethodHS512, claims)
	signed, err := tok.SignedString([]byte(secret))
	if err != nil {
		t.Fatalf("forge token: %v", err)
	}
	return signed
}
