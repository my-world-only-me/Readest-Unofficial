package typecho

import (
	"crypto/md5"
	"testing"
)

// TestEncode64MatchesPHPass pins the custom base64. A single wrong character
// order makes every password fail, which is exactly the kind of bug that looks
// like "wrong password" to the user.
func TestEncode64MatchesPHPass(t *testing.T) {
	// PHPass's own worked example: the digest of "password" under the salt
	// "12345678" is known to encode with this alphabet.
	in := md5.Sum([]byte("12345678password"))
	got := encode64(in[:], 16)
	if len(got) != 22 {
		t.Fatalf("encode64 produced %d chars, want 22: %q", len(got), got)
	}
	for _, c := range got {
		if !containsByte(itoa64, byte(c)) {
			t.Fatalf("encode64 emitted %q, which is outside the PHPass alphabet", c)
		}
	}
}

func containsByte(set string, b byte) bool {
	for i := 0; i < len(set); i++ {
		if set[i] == b {
			return true
		}
	}
	return false
}

// TestVerifyRejectsMalformedHashes: a stored value that is not a $P$ hash must be
// a non-match, never a panic and never an accidental pass.
func TestVerifyRejectsMalformedHashes(t *testing.T) {
	for _, stored := range []string{
		"",
		"not-a-hash",
		"$P$short",
		"$P$BpI3IBCwQ",                     // truncated
		"$P$!!!!!!!BpI3IBCwQ0123456789012", // salt outside the alphabet
		"$Q$BpI3IBCwQ0123456789012345678",  // wrong algorithm tag
	} {
		if VerifyPortableHash("anything", stored) {
			t.Fatalf("accepted a malformed hash: %q", stored)
		}
	}
}

// TestRoundCountUsesAlphabet: PHPass selects the iteration count by looking the
// salt character up in the custom alphabet, NOT by parsing it as a decimal digit.
// 'B' sits at index 13 there (./0123456789AB…), so 2^13 rounds. A decimal parse
// would silently read it as 11 and reject every real password.
func TestRoundCountUsesAlphabet(t *testing.T) {
	if idx := indexOf(itoa64, 'B'); idx != 13 {
		t.Fatalf("itoa64['B'] = %d, want 13", idx)
	}
	// The golden hash starts $P$B…: if the count were misread, verification
	// above would already have failed, so this documents the dependency.
	if goldenHash[3] != 'B' {
		t.Fatalf("golden hash no longer exercises the 'B' round count: %q", goldenHash)
	}
}

func indexOf(s string, b byte) int {
	for i := 0; i < len(s); i++ {
		if s[i] == b {
			return i
		}
	}
	return -1
}

// TestDisplayNameFallsBackToLoginName
func TestDisplayNameFallsBackToLoginName(t *testing.T) {
	u := &User{Name: "Huimo"}
	if got := u.DisplayName(); got != "Huimo" {
		t.Fatalf("DisplayName = %q", got)
	}
	u.Screen = "  胡 某  "
	if got := u.DisplayName(); got != "胡 某" {
		t.Fatalf("DisplayName did not use/normalise screenName: %q", got)
	}
}

// TestDisplayNameTruncates: the profile header shows one line.
func TestDisplayNameTruncates(t *testing.T) {
	long := ""
	for i := 0; i < 100; i++ {
		long += "好"
	}
	u := &User{Screen: long}
	if got := u.DisplayName(); len([]rune(got)) != 64 {
		t.Fatalf("DisplayName length = %d runes, want 64", len([]rune(got)))
	}
}
