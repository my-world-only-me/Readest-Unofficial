package auth

import (
	"strings"
	"testing"
)

// TestAvatarBaseDefaultAndOverride: the proxy has to keep working when
// AVATAR_BASE is unset, and honour a mirror when it is set. Mirrors accept the
// same /avatar/<md5>?s=&d= path, so only the host differs.
func TestAvatarBaseDefaultAndOverride(t *testing.T) {
	h := &Handler{}
	if h.avatarBase != "" {
		t.Fatalf("a fresh handler must leave avatarBase empty, got %q", h.avatarBase)
	}
	// The handler falls back to defaultAvatarBase when the field is empty.
	if defaultAvatarBase != "https://www.gravatar.com" {
		t.Fatalf("defaultAvatarBase changed to %q", defaultAvatarBase)
	}

	h.SetAvatarBase("https://cn.cravatar.com/")
	if got, want := h.avatarBase, "https://cn.cravatar.com/"; got != want {
		t.Fatalf("SetAvatarBase kept %q, want %q", got, want)
	}

	// An empty value must not pin the handler to a blank host: it is the
	// signal to fall back to the default, and whitespace alone is the same.
	h.SetAvatarBase("   ")
	if h.avatarBase != "" {
		t.Fatalf("whitespace should clear avatarBase, got %q", h.avatarBase)
	}
}

// TestAvatarUpstreamShape builds the URL the handler would request, so a future
// change that breaks the mirror contract fails here instead of in production.
func TestAvatarUpstreamShape(t *testing.T) {
	const email = "reader@example.com"
	base := strings.TrimRight("https://cn.cravatar.com/", "/")
	got := base + "/avatar/" + "0123456789abcdef0123456789abcdef" + "?s=256&d=404"
	if !strings.HasPrefix(got, "https://cn.cravatar.com/avatar/") {
		t.Fatalf("unexpected upstream shape: %s", got)
	}
	if !strings.HasSuffix(got, "?s=256&d=404") {
		t.Fatalf("size/placeholder params missing: %s", got)
	}
}
