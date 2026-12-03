package proxy

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// jsonDecode keeps the tests free of repeated error plumbing.
func jsonDecode(body string, v any) error { return json.Unmarshal([]byte(body), v) }

// withUser installs a fake user-id accessor for the duration of a test.
func withUser(t *testing.T, uid string) {
	t.Helper()
	prev := currentUserID
	currentUserID = func(r *http.Request) string { return uid }
	t.Cleanup(func() { currentUserID = prev })
}

// TestSendAddressIsStableAndParsable: the client splits the address on '@' and
// '-', so the shape matters, and a value that churned between loads would be
// useless for display.
func TestSendAddressIsStableAndParsable(t *testing.T) {
	withUser(t, "u_33d3d8850fa53b762000e544bafe7e96")

	first := httptest.NewRecorder()
	SendAddress(first, httptest.NewRequest("GET", "/api/send/address", nil))
	if first.Code != http.StatusOK {
		t.Fatalf("got %d: %s", first.Code, first.Body.String())
	}
	var a struct {
		Address string `json:"address"`
	}
	if err := jsonDecode(first.Body.String(), &a); err != nil {
		t.Fatal(err)
	}
	if a.Address == "" {
		t.Fatal("no address returned")
	}
	if !strings.Contains(a.Address, "-") {
		t.Fatalf("address has no slug-token separator: %q", a.Address)
	}

	second := httptest.NewRecorder()
	SendAddress(second, httptest.NewRequest("GET", "/api/send/address", nil))
	var b struct {
		Address string `json:"address"`
	}
	jsonDecode(second.Body.String(), &b)
	if a.Address != b.Address {
		t.Fatalf("the address changed between calls: %q vs %q", a.Address, b.Address)
	}
}

// TestSendAddressRequiresAuth
func TestSendAddressRequiresAuth(t *testing.T) {
	withUser(t, "")
	rec := httptest.NewRecorder()
	SendAddress(rec, httptest.NewRequest("GET", "/api/send/address", nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("got %d, want 403", rec.Code)
	}
}

// TestSendSettingsPageLoadsAllThree: the settings page fetches address, senders
// and inbox in parallel; one 404 would break the whole panel.
func TestSendSettingsPageLoadsAllThree(t *testing.T) {
	withUser(t, "u_abc")
	for _, c := range []struct {
		name string
		h    http.HandlerFunc
		key  string
	}{
		{"address", SendAddress, "address"},
		{"senders", SendSenders, "senders"},
		{"inbox", SendInbox, "items"},
	} {
		rec := httptest.NewRecorder()
		c.h(rec, httptest.NewRequest("GET", "/", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s got %d, want 200", c.name, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), c.key) {
			t.Fatalf("%s response lacks %q: %s", c.name, c.key, rec.Body.String())
		}
	}
}

// TestSendSendersRefusesAdditionsHonestly: a list that silently accepted an
// address would promise delivery this server cannot provide.
func TestSendSendersRefusesAdditionsHonestly(t *testing.T) {
	rec := httptest.NewRecorder()
	SendSenders(rec, httptest.NewRequest("POST", "/api/send/senders",
		strings.NewReader(`{"email":"a@b.co"}`)))
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("got %d, want 501", rec.Code)
	}
	if rec.Body.Len() == 0 {
		t.Fatal("expected an explanation")
	}
}

// TestStatsArchiveReportsUnavailable: upstream's own route answers 503 when a
// deployment has no bucket configured, so a cron job is never told the archive
// happened when it did not.
func TestStatsArchiveReportsUnavailable(t *testing.T) {
	rec := httptest.NewRecorder()
	StatsCompact(rec, httptest.NewRequest("POST", "/api/stats/compact", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("compact got %d, want 503", rec.Code)
	}

	rec = httptest.NewRecorder()
	StatsRestore(rec, httptest.NewRequest("POST", "/api/stats/restore", nil))
	if rec.Code != http.StatusConflict {
		t.Fatalf("restore got %d, want 409", rec.Code)
	}
}

// TestStatsArchiveRejectsGET
func TestStatsArchiveRejectsGET(t *testing.T) {
	for _, h := range []http.HandlerFunc{StatsCompact, StatsRestore} {
		rec := httptest.NewRecorder()
		h(rec, httptest.NewRequest("GET", "/", nil))
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("got %d, want 405", rec.Code)
		}
	}
}
