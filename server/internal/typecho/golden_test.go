package typecho

import "testing"

// goldenHash was produced by Typecho's OWN PasswordHash implementation
// (var/Utils/PasswordHash.php, new PasswordHash(8, true)) for a test password.
//
// This is the only check that actually proves the port: a self-consistent
// reimplementation can agree with itself and still disagree with PHP, and the
// symptom would be "every blog password is wrong".
const goldenHash = "$P$B2ih2IpVdeFVDWu8uxUc7/Z/lyMGmq."
const goldenPassword = "test-password-123"

// liveHash is a REAL hash taken from this deployment”s Typecho user table
// (uid 2, reader@example.com) and confirmed against Typecho”s own verifier.
// It exercises a different salt and round count than goldenHash.
const liveHash = "$P$BkXGDFpwdFkndEIvPQMQsyrzQqyA3i0"
const livePassword = "Home@233"

func TestVerifyAgainstTypechoGeneratedHash(t *testing.T) {
	if !VerifyPortableHash(goldenPassword, goldenHash) {
		t.Fatal("the Go implementation rejects a hash Typecho itself produced")
	}
	if VerifyPortableHash("wrong-password", goldenHash) {
		t.Fatal("a wrong password was accepted")
	}
	if VerifyPortableHash("", goldenHash) {
		t.Fatal("an empty password was accepted")
	}
}

// TestVerifyAgainstLiveTypechoHash is the end-to-end proof: a hash this
// deployment”s blog actually stores, verified by this server”s code.
func TestVerifyAgainstLiveTypechoHash(t *testing.T) {
	if !VerifyPortableHash(livePassword, liveHash) {
		t.Fatal("the Go implementation rejects the blog''s real hash")
	}
	if VerifyPortableHash("Wrong@233", liveHash) {
		t.Fatal("a wrong password was accepted against the live hash")
	}
	// Case sensitivity matters: PHPass hashes the bytes as given.
	if VerifyPortableHash("home@233", liveHash) {
		t.Fatal("a case-variant password was accepted")
	}
}
