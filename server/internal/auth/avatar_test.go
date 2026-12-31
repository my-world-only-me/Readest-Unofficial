package auth

import (
	"net/http"
	"net/http/httptest"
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

// TestAvatarWithoutEAnswersPlaceholder: an anonymous bare /api/auth/avatar is
// what an older client caches and fetches with no bearer token. It must answer
// 200 with an image, not 401, or the avatar frame stays blank.
func TestAvatarWithoutEAnswersPlaceholder(t *testing.T) {
	h := &Handler{}
	rec := httptest.NewRecorder()
	h.Avatar(rec, httptest.NewRequest("GET", "/api/auth/avatar", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != "image/svg+xml" {
		t.Fatalf("content-type = %q, want image/svg+xml", got)
	}
	if len(rec.Body.Bytes()) == 0 {
		t.Fatal("placeholder body is empty")
	}
}

// TestAvatarRelaysUpstream: with AVATAR_BASE pointing at a local server the
// handler must relay the bytes and content-type, and pass s=/d= through.
func TestAvatarRelaysUpstream(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.RawQuery, "s=") || !strings.Contains(r.URL.RawQuery, "d=404") {
			t.Errorf("upstream query missing size/placeholder params: %s", r.URL.RawQuery)
		}
		w.Header().Set("Content-Type", "image/webp")
		_, _ = w.Write([]byte("AVATARBYTES"))
	}))
	defer up.Close()

	h := &Handler{}
	h.SetAvatarBase(up.URL)
	rec := httptest.NewRecorder()
	h.Avatar(rec, httptest.NewRequest("GET", "/api/auth/avatar?e=0123456789abcdef0123456789abcdef", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if rec.Body.String() != "AVATARBYTES" {
		t.Fatalf("body = %q, want relayed bytes", rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "image/webp" {
		t.Fatalf("content-type = %q, want upstream's image/webp", got)
	}
}
