package store

import (
	"context"
	"testing"
)

// TestDeleteUserRemovesSessions: device rows carry the account id, so an account
// deletion must take them with it. Otherwise a later account reusing the id would
// inherit the old device list.
func TestDeleteUserRemovesSessions(t *testing.T) {
	s, err := NewSqliteStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	u := UserRow{
		ID: "u_x", Email: "a@example.com", PasswordHash: "h", Plan: "pro",
		CreatedAt: "2026-01-01T00:00:00Z", UpdatedAt: "2026-01-01T00:00:00Z",
	}
	if err := s.CreateUser(ctx, u); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateSession(ctx, SessionRow{
		ID: "s_1", UserID: "u_x", UserAgent: "Readest",
		CreatedAt: "2026-01-01T00:00:00Z", LastActiveAt: "2026-01-01T00:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}

	if err := s.DeleteUser(ctx, "u_x"); err != nil {
		t.Fatal(err)
	}
	rows, err := s.ListSessions(ctx, "u_x")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Fatalf("%d session rows survived the account deletion", len(rows))
	}
}

// TestDeleteOtherSessionsKeepsCurrent: a password change signs out the other
// devices but must not lock the user out of the screen they just used.
func TestDeleteOtherSessionsKeepsCurrent(t *testing.T) {
	s, err := NewSqliteStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, id := range []string{"s_keep", "s_other"} {
		if err := s.CreateSession(ctx, SessionRow{
			ID: id, UserID: "u_x", UserAgent: "Readest",
			CreatedAt: "2026-01-01T00:00:00Z", LastActiveAt: "2026-01-01T00:00:00Z",
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.DeleteOtherSessions(ctx, "u_x", "s_keep"); err != nil {
		t.Fatal(err)
	}
	rows, err := s.ListSessions(ctx, "u_x")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ID != "s_keep" {
		t.Fatalf("kept %+v, want only s_keep", rows)
	}
}

// TestDeleteSessionsIsOwnerScoped: a session id from another account must not be
// deletable, so the ownership predicate has to be in the statement itself.
func TestDeleteSessionsIsOwnerScoped(t *testing.T) {
	s, err := NewSqliteStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := s.CreateSession(ctx, SessionRow{
		ID: "s_victim", UserID: "u_victim", UserAgent: "Readest",
		CreatedAt: "2026-01-01T00:00:00Z", LastActiveAt: "2026-01-01T00:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}

	// Attempt the deletion as a different account.
	if err := s.DeleteSessions(ctx, "u_attacker", []string{"s_victim"}); err != nil {
		t.Fatal(err)
	}
	rows, err := s.ListSessions(ctx, "u_victim")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatal("another account's session was deleted")
	}
}

// TestTouchSessionIsIdempotent: an unknown id is not an error — tokens issued
// before this table existed must keep working.
func TestTouchSessionIsIdempotent(t *testing.T) {
	s, err := NewSqliteStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := s.TouchSession(ctx, "s_unknown", "2026-01-01T00:00:00Z"); err != nil {
		t.Fatalf("touching an unknown session returned an error: %v", err)
	}
	if err := s.TouchSession(ctx, "", "2026-01-01T00:00:00Z"); err != nil {
		t.Fatalf("an empty id must be a no-op: %v", err)
	}
}
