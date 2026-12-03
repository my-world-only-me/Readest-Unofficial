package auth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"readestsync/internal/store"
)

// TestConfigReportsSignInChannels is the point of the endpoint: a client that
// renders buttons for providers this deployment does not have shows the user a
// dead end. The list says what actually works here.
func TestConfigReportsSignInChannels(t *testing.T) {
	h := newTestHandlerAllowRegister(t)
	h.SetPublicBaseURL("https://sync.example.com")
	h.AttachDeviceCodeStore(newDeviceCodeStore(t))

	rec := httptest.NewRecorder()
	h.Config(rec, httptest.NewRequest("GET", "/api/auth/config", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d: %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Channels []SignInChannel `json:"channels"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}

	ids := map[string]bool{}
	for _, c := range out.Channels {
		ids[c.ID] = true
		if c.Kind == "" {
			t.Fatalf("channel %q has no kind", c.ID)
		}
	}
	if !ids["password"] {
		t.Fatal("password is always available but was not listed")
	}
	if !ids["device_code"] {
		t.Fatal("device sign-in is wired but was not listed")
	}
}

// TestConfigListsOAuthProviders: a configured provider must appear, with a start
// URL the client can navigate to.
func TestConfigListsOAuthProviders(t *testing.T) {
	h := newTestHandlerAllowRegister(t)
	h.SetPublicBaseURL("https://sync.example.com")
	h.AttachOAuthProviders([]string{"oidc"})

	rec := httptest.NewRecorder()
	h.Config(rec, httptest.NewRequest("GET", "/api/auth/config", nil))
	var out struct {
		Channels []SignInChannel `json:"channels"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}

	var found *SignInChannel
	for i := range out.Channels {
		if out.Channels[i].ID == "oidc" {
			found = &out.Channels[i]
		}
	}
	if found == nil {
		t.Fatal("the configured oidc provider is missing from the channel list")
	}
	if found.Kind != "oauth" {
		t.Fatalf("kind = %q, want oauth", found.Kind)
	}
	want := "https://sync.example.com/api/auth/oauth/oidc/start"
	if found.StartURL != want {
		t.Fatalf("startUrl = %q, want %q", found.StartURL, want)
	}
}

// TestConfigWithoutExtrasStillOffersPassword: a bare deployment must not report
// "no way to sign in".
func TestConfigWithoutExtrasStillOffersPassword(t *testing.T) {
	h := newTestHandlerAllowRegister(t)
	rec := httptest.NewRecorder()
	h.Config(rec, httptest.NewRequest("GET", "/api/auth/config", nil))

	var out struct {
		Channels []SignInChannel `json:"channels"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Channels) != 1 || out.Channels[0].ID != "password" {
		t.Fatalf("channels = %+v, want only password", out.Channels)
	}
}

// newDeviceCodeStore returns an in-memory device-code store for these tests.
func newDeviceCodeStore(t *testing.T) store.DeviceCodeStore {
	t.Helper()
	ms, err := store.NewSqliteStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	return ms
}
