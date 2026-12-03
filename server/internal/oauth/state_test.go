package oauth

import (
	"testing"
	"time"
)

// TestReplayReturnsTheSameAnswer: an Android browser that cannot load the
// readest:// redirect re-requests the callback URL, and the first request already
// spent the state. The retry must get the same token pair instead of the expiry
// page the user would otherwise be looking at.
func TestReplayReturnsTheSameAnswer(t *testing.T) {
	s := NewStateStore()

	state, _, err := s.Create("oidc", "readest://auth-callback", "")
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	flow, err := s.Consume(state)
	if err != nil {
		t.Fatalf("first consume should succeed: %v", err)
	}
	if flow.RedirectTo != "readest://auth-callback" {
		t.Fatalf("redirect lost: %q", flow.RedirectTo)
	}

	s.Remember(state, "access-1", "refresh-1", "a@b.c", flow.RedirectTo)

	// A second Consume must still fail — state stays single-use.
	if _, err := s.Consume(state); err == nil {
		t.Fatal("state must not be reusable")
	}

	prev, ok := s.Recall(state)
	if !ok {
		t.Fatal("completed flow should be replayable inside the window")
	}
	if prev.Token != "access-1" || prev.Refresh != "refresh-1" || prev.Email != "a@b.c" {
		t.Fatalf("replay returned a different answer: %+v", prev)
	}
	if prev.RedirectTo != "readest://auth-callback" {
		t.Fatalf("replay lost the redirect target: %q", prev.RedirectTo)
	}
}

// TestReplayExpires: the window exists to absorb a browser retry, not to make a
// finished flow answerable forever.
func TestReplayExpires(t *testing.T) {
	s := NewStateStore()
	state, _, err := s.Create("oidc", "readest://auth-callback", "")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := s.Consume(state); err != nil {
		t.Fatalf("consume: %v", err)
	}
	s.Remember(state, "a", "r", "", "readest://auth-callback")

	// Age the record past the window.
	s.mu.Lock()
	r := s.results[state]
	r.At = time.Now().Add(-replayWindow - time.Second)
	s.results[state] = r
	s.mu.Unlock()

	if _, ok := s.Recall(state); ok {
		t.Fatal("a record older than replayWindow must not replay")
	}
}

// TestUnknownStateDoesNotReplay: an unfamiliar state is still an error, so the
// replay path cannot be used to probe for valid ones.
func TestUnknownStateDoesNotReplay(t *testing.T) {
	s := NewStateStore()
	if _, ok := s.Recall("never-issued"); ok {
		t.Fatal("unknown state must not produce a result")
	}
}
