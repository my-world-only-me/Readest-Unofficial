package proxy

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestShareLandingRendersADownload: the share URL is a PAGE, not an API route.
// Before this handler existed the link was well formed and 404'd, which makes the
// whole feature useless.
func TestShareLandingRendersADownload(t *testing.T) {
	s, restore := newShareStore(t, "u_owner")
	defer restore()

	rec := shareReq(s, "POST", "/api/share/create",
		`{"bookHash":"abc","expirationDays":7,"title":"Dune","format":"EPUB"}`)
	var created struct {
		Token string `json:"token"`
	}
	jsonDecode(rec.Body.String(), &created)

	page := httptest.NewRecorder()
	s.ShareLanding(page, httptest.NewRequest("GET", "/s/"+created.Token, nil))
	if page.Code != http.StatusOK {
		t.Fatalf("landing page got %d: %s", page.Code, page.Body.String())
	}
	body := page.Body.String()
	if !strings.Contains(body, "Dune") {
		t.Fatalf("the title is missing: %s", body)
	}
	if !strings.Contains(body, "sig=test") {
		t.Fatalf("no download link on the page: %s", body)
	}
	// A share is private: never indexed, and the token must not leak via Referer.
	if got := page.Header().Get("X-Robots-Tag"); !strings.Contains(got, "noindex") {
		t.Fatalf("X-Robots-Tag = %q", got)
	}
	if got := page.Header().Get("Referrer-Policy"); got != "no-referrer" {
		t.Fatalf("Referrer-Policy = %q", got)
	}
}

// TestShareLandingHidesTheTokenFromSearchAndReferers is covered above; this pins
// the escaping of a hostile title.
func TestShareLandingEscapesTheTitle(t *testing.T) {
	s, restore := newShareStore(t, "u_owner")
	defer restore()

	rec := shareReq(s, "POST", "/api/share/create",
		`{"bookHash":"abc","expirationDays":1,"title":"<script>alert(1)</script>"}`)
	var created struct {
		Token string `json:"token"`
	}
	jsonDecode(rec.Body.String(), &created)

	page := httptest.NewRecorder()
	s.ShareLanding(page, httptest.NewRequest("GET", "/s/"+created.Token, nil))
	body := page.Body.String()
	if strings.Contains(body, "<script>alert(1)</script>") {
		t.Fatalf("the title was not escaped: %s", body)
	}
}

// TestShareLandingExpiredIs404: an expired or revoked link and a made-up token
// look identical, so a visitor cannot confirm that a token once existed.
func TestShareLandingExpiredIs404(t *testing.T) {
	s, restore := newShareStore(t, "u_owner")
	defer restore()

	rec := shareReq(s, "POST", "/api/share/create", `{"bookHash":"abc","expirationDays":1}`)
	var created struct {
		Token string `json:"token"`
	}
	jsonDecode(rec.Body.String(), &created)
	shareReq(s, "POST", "/api/share/"+created.Token+"/revoke", "")

	page := httptest.NewRecorder()
	s.ShareLanding(page, httptest.NewRequest("GET", "/s/"+created.Token, nil))
	if page.Code != http.StatusNotFound {
		t.Fatalf("revoked link got %d, want 404", page.Code)
	}
	if !strings.Contains(page.Body.String(), "expired") {
		t.Fatalf("no explanation: %s", page.Body.String())
	}
}

// TestHumanSize keeps the size hint honest at the unit boundaries.
func TestHumanSize(t *testing.T) {
	cases := map[int64]string{
		512:             "512 B",
		1024:            "1.0 KB",
		1536:            "1.5 KB",
		1024 * 1024:     "1.0 MB",
		5 * 1024 * 1024: "5.0 MB",
	}
	for in, want := range cases {
		if got := humanSize(in); got != want {
			t.Fatalf("humanSize(%d) = %q, want %q", in, got, want)
		}
	}
}
