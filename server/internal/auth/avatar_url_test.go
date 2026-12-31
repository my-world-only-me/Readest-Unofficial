package auth

import (
	"crypto/md5"
	"encoding/hex"
	"strings"
	"testing"
)

// TestAvatarURLForCarriesTheGravatarDigest: the URL must be anonymous-capable,
// i.e. the email digest travels in the query so the endpoint needs no token.
func TestAvatarURLForCarriesTheGravatarDigest(t *testing.T) {
	got := avatarURLFor("Someone@Example.COM")

	sum := md5.Sum([]byte("someone@example.com"))
	want := avatarPath + "?e=" + hex.EncodeToString(sum[:])

	if got != want {
		t.Fatalf("avatarURLFor = %q, want %q", got, want)
	}
	// Case and surrounding space must not change the digest, otherwise the same
	// account would get two different avatars depending on how it was entered.
	if a, b := avatarURLFor(" someone@example.com "), avatarURLFor("Someone@Example.com"); a != b {
		t.Fatalf("normalisation is not stable: %q vs %q", a, b)
	}
}

func TestIsMD5Hex(t *testing.T) {
	cases := []struct {
		in   string
		want bool
	}{
		{strings.Repeat("a", 32), true},
		{strings.Repeat("F", 32), true},
		{"0123456789abcdef0123456789abcdef", true},
		{strings.Repeat("a", 31), false},
		{strings.Repeat("a", 33), false},
		{"../../etc/passwd", false},
		{strings.Repeat("g", 32), false},
		{"", false},
		{"0123456789abcdef0123456789abcde?", false},
	}
	for _, c := range cases {
		if got := isMD5Hex(c.in); got != c.want {
			t.Errorf("isMD5Hex(%q) = %v, want %v", c.in, got, c.want)
		}
	}
}
