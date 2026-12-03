package typecho

import (
	"crypto/md5"
	"encoding/hex"
	"strings"
	"testing"
)

// TestAvatarURLIsGravatarOfTheEmail: Typecho stores no avatar column. Its
// template derives the picture from Gravatar, keyed by the MD5 of the address —
// reproducing that is what makes the Readest profile show the blog's face.
func TestAvatarURLIsGravatarOfTheEmail(t *testing.T) {
	u := &User{Email: "Read@Example.COM"}
	got := u.AvatarURL("https://cn.cravatar.com/avatar/")

	sum := md5.Sum([]byte("read@example.com"))
	wantHash := hex.EncodeToString(sum[:])

	if !strings.HasPrefix(got, "https://cn.cravatar.com/avatar/"+wantHash) {
		t.Fatalf("avatar URL = %q, want it to contain %q", got, wantHash)
	}
	// The address is lower-cased first: Gravatar keys on the normalised address,
	// so a mixed-case address would otherwise render a different face.
	if strings.Contains(got, "Read") {
		t.Fatalf("avatar URL used the raw case: %q", got)
	}
}

// TestAvatarURLDefaultBase: an unset base falls back to the Typecho default.
func TestAvatarURLDefaultBase(t *testing.T) {
	u := &User{Email: "a@b.co"}
	got := u.AvatarURL("")
	if !strings.HasPrefix(got, DefaultAvatarBase) {
		t.Fatalf("avatar URL = %q, want the default base", got)
	}
}

// TestAvatarURLRequiresEmail: no address means no derivable picture, so nothing
// is claimed rather than a broken image URL.
func TestAvatarURLRequiresEmail(t *testing.T) {
	u := &User{Email: ""}
	if got := u.AvatarURL(""); got != "" {
		t.Fatalf("avatar URL = %q, want empty", got)
	}
}

// TestAvatarBaseTrailingSlash: a base without a trailing slash must not produce
// a doubled or missing separator.
func TestAvatarBaseTrailingSlash(t *testing.T) {
	u := &User{Email: "a@b.co"}
	a := u.AvatarURL("https://gravatar.com/avatar")
	b := u.AvatarURL("https://gravatar.com/avatar/")
	if a != b {
		t.Fatalf("trailing slash changed the URL:\n%s\n%s", a, b)
	}
	if !strings.HasPrefix(a, "https://gravatar.com/avatar/") {
		t.Fatalf("separator missing: %q", a)
	}
}
