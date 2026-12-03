package main

import (
	"os"
	"strings"
	"testing"
)

// TestDeviceEndpointsHaveTheRightAuthBoundary pins where each device route lives.
//
// The RFC 8628 flow has an unusual shape: `code` and `token` are called BY the
// device, which has no token yet, so they must be anonymous; `approve` is the
// owner acting from a signed-in browser, so it must NOT be. Registering all three
// inside the bearer group made the first two answer 401 and broke the flow
// end to end — a mistake that only shows up against a running server.
//
// This reads main.go rather than the router because main() wires the routes
// inline; the assertion is on the ORDER of the group boundary and the route lines,
// which is exactly what was wrong.
func TestDeviceEndpointsHaveTheRightAuthBoundary(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	text := string(src)

	groupIdx := strings.Index(text, "r.Group(func(r chi.Router) {")
	if groupIdx < 0 {
		t.Fatal("could not find the protected-route group in main.go")
	}

	// Anonymous by necessity.
	for _, route := range []string{
		`r.Post("/api/auth/device/code"`,
		`r.Post("/api/auth/device/token"`,
	} {
		idx := strings.Index(text, route)
		if idx < 0 {
			t.Fatalf("%s is not registered", route)
		}
		if idx > groupIdx {
			t.Fatalf("%s must be registered OUTSIDE the bearer group (before it)", route)
		}
	}

	// Requires the owner's session.
	idx := strings.Index(text, `r.Post("/api/auth/device/approve"`)
	if idx < 0 {
		t.Fatal("device/approve is not registered")
	}
	if idx < groupIdx {
		t.Fatal("device/approve must be INSIDE the bearer group: approving without a session lets anyone claim a code they saw")
	}
}
