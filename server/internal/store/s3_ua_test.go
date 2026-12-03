package store

import (
	"net/http"
	"strings"
	"testing"
)

// TestUserAgentTransportReplacesTheHeader: some providers bind a credential to a
// client application and reject every other agent with an opaque 401. CSTCloud's
// Data Capsule is one — an "Rclone" key only works as `rclone/vX.Y.Z`.
//
// minio-go assigns User-Agent unconditionally (api.go:setUserAgent), so a
// transport wrapper is the only way to send the exact string.
func TestUserAgentTransportReplacesTheHeader(t *testing.T) {
	var seen string
	inner := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		seen = r.Header.Get("User-Agent")
		return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
	})
	tr := &userAgentTransport{inner: inner, ua: "rclone/v1.68.0"}

	req, _ := http.NewRequest("GET", "https://example.com/", nil)
	req.Header.Set("User-Agent", "MinIO (linux; amd64) minio-go/v7.2.1")
	if _, err := tr.RoundTrip(req); err != nil {
		t.Fatal(err)
	}
	if seen != "rclone/v1.68.0" {
		t.Fatalf("sent User-Agent %q, want the configured one", seen)
	}
	// The caller's request must not be mutated: RoundTrip works on a clone.
	if got := req.Header.Get("User-Agent"); got != "MinIO (linux; amd64) minio-go/v7.2.1" {
		t.Fatalf("the caller's request was mutated: %q", got)
	}
}

// TestUserAgentTransportEmptyKeepsDefault: leaving S3_USER_AGENT unset must not
// send an empty header, which some servers reject outright.
func TestUserAgentTransportEmptyKeepsDefault(t *testing.T) {
	var seen string
	inner := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		seen = r.Header.Get("User-Agent")
		return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
	})
	tr := &userAgentTransport{inner: inner, ua: ""}

	req, _ := http.NewRequest("GET", "https://example.com/", nil)
	req.Header.Set("User-Agent", "MinIO (linux; amd64) minio-go/v7.2.1")
	if _, err := tr.RoundTrip(req); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(seen, "minio-go") {
		t.Fatalf("the SDK's own agent was replaced by %q", seen)
	}
}

// roundTripFunc adapts a function to http.RoundTripper.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
