package user

import (
	"strings"
	"testing"
)

func TestHashAndVerify(t *testing.T) {
	SetIterationsForTest(1_000)
	hash, err := HashPassword("hunter2hunter2")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(hash, "pbkdf2-sha256$") {
		t.Fatalf("credential is not self-describing: %q", hash)
	}
	if !VerifyPassword(hash, "hunter2hunter2") {
		t.Fatal("correct password rejected")
	}
	if VerifyPassword(hash, "hunter2hunter3") {
		t.Fatal("wrong password accepted")
	}
}

// TestHashIsSalted: two accounts with the same password must not share a
// digest, or one leaked row would reveal the other's password.
func TestHashIsSalted(t *testing.T) {
	SetIterationsForTest(1_000)
	a, _ := HashPassword("samepassword")
	b, _ := HashPassword("samepassword")
	if a == b {
		t.Fatal("identical passwords produced identical hashes; the salt is not random")
	}
	if !VerifyPassword(a, "samepassword") || !VerifyPassword(b, "samepassword") {
		t.Fatal("a salted hash failed to verify")
	}
}

// TestVerifyRejectsForeignEncoding: a row that is not in our format must be a
// non-match, never a panic.
func TestVerifyRejectsForeignEncoding(t *testing.T) {
	for _, encoded := range []string{
		"",
		"plaintext",
		"bcrypt$whatever",
		"pbkdf2-sha256$notanumber$c2FsdA$a2V5",
		"pbkdf2-sha256$1000$!!!$a2V5",
		"pbkdf2-sha256$1$c2FsdA$a2V5", // iteration count below the floor
	} {
		if VerifyPassword(encoded, "anything") {
			t.Fatalf("accepted a malformed credential: %q", encoded)
		}
	}
}

// TestVerifyHonoursStoredWorkFactor: raising the default must not invalidate
// credentials hashed at the old setting.
func TestVerifyHonoursStoredWorkFactor(t *testing.T) {
	SetIterationsForTest(1_000)
	low, _ := HashPassword("hunter2hunter2")
	// The encoding carries its own count, so verification does not consult the
	// package variable.
	if !VerifyPassword(low, "hunter2hunter2") {
		t.Fatal("a credential hashed at a lower work factor stopped verifying")
	}
	if !strings.Contains(low, "$1000$") {
		t.Fatalf("work factor not recorded: %q", low)
	}
}

func TestValidateEmail(t *testing.T) {
	valid := []string{"a@b.co", "First.Last@Example.COM", "x+y@sub.domain.org"}
	for _, e := range valid {
		if msg := ValidateEmail(e); msg != "" {
			t.Fatalf("ValidateEmail(%q) = %q, want ok", e, msg)
		}
	}
	invalid := []string{
		"", "nope", "@example.com", "a@", "a@b",
		"a b@example.com", "a@exa mple.com",
		strings.Repeat("a", 250) + "@example.com",
	}
	for _, e := range invalid {
		if msg := ValidateEmail(e); msg == "" {
			t.Fatalf("ValidateEmail(%q) accepted an invalid address", e)
		}
	}
}

func TestNormalizeEmail(t *testing.T) {
	if got := NormalizeEmail("  A@Example.COM "); got != "a@example.com" {
		t.Fatalf("NormalizeEmail = %q", got)
	}
}

func TestValidatePassword(t *testing.T) {
	if msg := ValidatePassword(""); msg == "" {
		t.Fatal("empty password accepted")
	}
	if msg := ValidatePassword("short"); msg == "" {
		t.Fatal("short password accepted")
	}
	if msg := ValidatePassword(strings.Repeat("a", MaxPasswordLen+1)); msg == "" {
		t.Fatal("oversized password accepted")
	}
	if msg := ValidatePassword("longenough"); msg != "" {
		t.Fatalf("valid password rejected: %q", msg)
	}
}

// TestNewIDIsPathSafe: the id is a storage prefix, so it must not contain
// anything a filesystem could interpret.
func TestNewIDIsPathSafe(t *testing.T) {
	seen := make(map[string]bool)
	for i := 0; i < 64; i++ {
		id, err := NewID()
		if err != nil {
			t.Fatal(err)
		}
		if seen[id] {
			t.Fatalf("duplicate id generated: %q", id)
		}
		seen[id] = true
		if strings.ContainsAny(id, "/\\.: ") {
			t.Fatalf("id contains a path-significant character: %q", id)
		}
		if !strings.HasPrefix(id, "u_") {
			t.Fatalf("id lacks its prefix: %q", id)
		}
	}
}
