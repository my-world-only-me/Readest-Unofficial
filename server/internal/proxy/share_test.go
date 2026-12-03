package proxy

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// fakeSigner returns a deterministic "signed" URL.
func fakeSigner(userID, key, method string) (string, bool) {
	return "https://sync.example.com/api/storage/blob/" + key + "?sig=test&m=" + method, true
}

func newShareStore(t *testing.T, uid string) (*ShareStore, func()) {
	t.Helper()
	prev := currentUserID
	currentUserID = func(r *http.Request) string { return uid }
	s := NewShareStore(fakeSigner)
	return s, func() { currentUserID = prev }
}

func shareReq(s *ShareStore, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec
}

// TestShareRoundTrip: create → metadata → download, which is the whole flow a
// recipient follows.
func TestShareRoundTrip(t *testing.T) {
	s, restore := newShareStore(t, "u_owner")
	defer restore()

	rec := shareReq(s, "POST", "/api/share/create",
		`{"bookHash":"abc123","expirationDays":7,"title":"Dune","format":"EPUB"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("create got %d: %s", rec.Code, rec.Body.String())
	}
	var created struct {
		Token     string `json:"token"`
		ExpiresAt string `json:"expiresAt"`
	}
	if err := jsonDecode(rec.Body.String(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Token == "" {
		t.Fatal("no token issued")
	}

	// A recipient has no account: metadata must be readable anonymously, which
	// means the server sees no account id at all.
	currentUserID = func(r *http.Request) string { return "" }
	meta := shareReq(s, "GET", "/api/share/"+created.Token, "")
	if meta.Code != http.StatusOK {
		t.Fatalf("metadata got %d: %s", meta.Code, meta.Body.String())
	}
	if !strings.Contains(meta.Body.String(), `"title":"Dune"`) {
		t.Fatalf("metadata wrong: %s", meta.Body.String())
	}
	// Owner-only fields must not leak to an anonymous reader.
	if strings.Contains(meta.Body.String(), `"bookHash"`) {
		t.Fatalf("bookHash leaked to a recipient: %s", meta.Body.String())
	}
	if strings.Contains(meta.Body.String(), `"token"`) {
		t.Fatalf("token leaked to a recipient: %s", meta.Body.String())
	}

	dl := shareReq(s, "GET", "/api/share/"+created.Token+"/download", "")
	if dl.Code != http.StatusOK {
		t.Fatalf("download got %d: %s", dl.Code, dl.Body.String())
	}
	if !strings.Contains(dl.Body.String(), "sig=test") {
		t.Fatalf("download URL is not signed: %s", dl.Body.String())
	}
}

// TestShareCreateRejectsBadExpiry: the client only offers 1/3/7 days, so another
// value would create a share the UI cannot describe.
func TestShareCreateRejectsBadExpiry(t *testing.T) {
	s, restore := newShareStore(t, "u_owner")
	defer restore()
	for _, days := range []string{"0", "2", "30", "-1"} {
		rec := shareReq(s, "POST", "/api/share/create",
			`{"bookHash":"abc","expirationDays":`+days+`}`)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expirationDays=%s got %d, want 400", days, rec.Code)
		}
	}
}

// TestShareRevokeKillsTheLink: a shared URL is a bearer credential, so revoke is
// the only way to withdraw it.
func TestShareRevokeKillsTheLink(t *testing.T) {
	s, restore := newShareStore(t, "u_owner")
	defer restore()

	rec := shareReq(s, "POST", "/api/share/create", `{"bookHash":"abc","expirationDays":1}`)
	var created struct {
		Token string `json:"token"`
	}
	jsonDecode(rec.Body.String(), &created)

	if r := shareReq(s, "POST", "/api/share/"+created.Token+"/revoke", ""); r.Code != http.StatusNoContent {
		t.Fatalf("revoke got %d", r.Code)
	}
	// Both metadata and download are gone.
	if r := shareReq(s, "GET", "/api/share/"+created.Token, ""); r.Code != http.StatusNotFound {
		t.Fatalf("metadata after revoke got %d, want 404", r.Code)
	}
	if r := shareReq(s, "GET", "/api/share/"+created.Token+"/download", ""); r.Code != http.StatusNotFound {
		t.Fatalf("download after revoke got %d, want 404", r.Code)
	}
}

// TestShareRevokeIsOwnerOnly: a recipient must not be able to revoke, and the
// 404 (not 403) keeps tokens from being enumerable.
func TestShareRevokeIsOwnerOnly(t *testing.T) {
	s, restore := newShareStore(t, "u_owner")
	defer restore()

	rec := shareReq(s, "POST", "/api/share/create", `{"bookHash":"abc","expirationDays":1}`)
	var created struct {
		Token string `json:"token"`
	}
	jsonDecode(rec.Body.String(), &created)

	// Switch the caller to somebody else.
	currentUserID = func(r *http.Request) string { return "u_intruder" }
	r := shareReq(s, "POST", "/api/share/"+created.Token+"/revoke", "")
	if r.Code != http.StatusNotFound {
		t.Fatalf("foreign revoke got %d, want 404", r.Code)
	}
	// Still live for the real owner.
	currentUserID = func(r *http.Request) string { return "u_owner" }
	if rr := shareReq(s, "GET", "/api/share/"+created.Token, ""); rr.Code != http.StatusOK {
		t.Fatalf("the share was revoked by a stranger: %d", rr.Code)
	}
}

// TestShareExpiry: an expired share behaves like a missing one.
func TestShareExpiry(t *testing.T) {
	s, restore := newShareStore(t, "u_owner")
	defer restore()

	rec := shareReq(s, "POST", "/api/share/create", `{"bookHash":"abc","expirationDays":1}`)
	var created struct {
		Token string `json:"token"`
	}
	jsonDecode(rec.Body.String(), &created)

	// Age the record past its expiry.
	s.mu.Lock()
	s.byTok[created.Token].ExpiresAt = time.Now().UTC().Add(-time.Minute)
	s.mu.Unlock()

	if r := shareReq(s, "GET", "/api/share/"+created.Token, ""); r.Code != http.StatusNotFound {
		t.Fatalf("expired share got %d, want 404", r.Code)
	}
}

// TestShareListIsOwnerScoped: the management panel must not show other accounts'
// shares.
func TestShareListIsOwnerScoped(t *testing.T) {
	s, restore := newShareStore(t, "u_owner")
	defer restore()

	shareReq(s, "POST", "/api/share/create", `{"bookHash":"mine","expirationDays":1}`)
	currentUserID = func(r *http.Request) string { return "u_other" }
	shareReq(s, "POST", "/api/share/create", `{"bookHash":"theirs","expirationDays":1}`)

	currentUserID = func(r *http.Request) string { return "u_owner" }
	rec := shareReq(s, "GET", "/api/share/list", "")
	body := rec.Body.String()
	if !strings.Contains(body, `"mine"`) {
		t.Fatalf("own share missing: %s", body)
	}
	if strings.Contains(body, `"theirs"`) {
		t.Fatalf("another account's share leaked: %s", body)
	}
}

// TestShareCreateRequiresAuth
func TestShareCreateRequiresAuth(t *testing.T) {
	s, restore := newShareStore(t, "")
	defer restore()
	rec := shareReq(s, "POST", "/api/share/create", `{"bookHash":"abc","expirationDays":1}`)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("got %d, want 403", rec.Code)
	}
}

// TestShareDownloadWithoutSignerIsExplicit: a deployment with no signing key must
// say so rather than hand out a URL that will not work.
func TestShareDownloadWithoutSignerIsExplicit(t *testing.T) {
	prev := currentUserID
	currentUserID = func(r *http.Request) string { return "u_owner" }
	defer func() { currentUserID = prev }()

	s := NewShareStore(func(userID, key, method string) (string, bool) { return "", false })
	rec := shareReq(s, "POST", "/api/share/create", `{"bookHash":"abc","expirationDays":1}`)
	var created struct {
		Token string `json:"token"`
	}
	jsonDecode(rec.Body.String(), &created)

	dl := shareReq(s, "GET", "/api/share/"+created.Token+"/download", "")
	if dl.Code != http.StatusInternalServerError {
		t.Fatalf("got %d, want 500", dl.Code)
	}
}
