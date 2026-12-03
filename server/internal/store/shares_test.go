package store

import (
	"context"
	"testing"
	"time"
)

// TestSharePersistsAcrossRestart is the reason this table exists: a share link is
// handed to someone else, and a process restart must not break a URL that is
// already in their chat window.
func TestSharePersistsAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	dsn := "file:" + dir + "/t.db"

	s1, err := NewSqliteStore(dsn)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	row := ShareRow{
		Token: "tok1", UserID: "u_1", BookHash: "abc", Title: "Dune", Format: "EPUB",
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
		ExpiresAt: time.Now().UTC().Add(time.Hour).Format(time.RFC3339),
	}
	if err := s1.CreateShare(ctx, row); err != nil {
		t.Fatal(err)
	}

	// A fresh handle on the same file stands in for a restarted process.
	s2, err := NewSqliteStore(dsn)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s2.GetShare(ctx, "tok1")
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("the share did not survive the restart")
	}
	if got.Title != "Dune" || got.BookHash != "abc" {
		t.Fatalf("share came back mangled: %+v", got)
	}
	// Close both handles before the temp directory is cleaned up: an open SQLite
	// file lock makes Windows refuse to remove it. The field is reachable because
	// this test lives in the same package.
	if err := s1.db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s2.db.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestRevokeShareIsOwnerScoped: one account must not be able to revoke another's
// link, so the ownership predicate lives in the statement.
func TestRevokeShareIsOwnerScoped(t *testing.T) {
	s, err := NewSqliteStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := s.CreateShare(ctx, ShareRow{
		Token: "tok1", UserID: "u_owner", BookHash: "abc",
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
		ExpiresAt: time.Now().UTC().Add(time.Hour).Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}

	// A stranger tries to revoke it.
	if err := s.RevokeShare(ctx, "u_stranger", "tok1", time.Now().UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	got, _ := s.GetShare(ctx, "tok1")
	if got.RevokedAt != "" {
		t.Fatal("a stranger revoked the share")
	}

	// The owner can.
	if err := s.RevokeShare(ctx, "u_owner", "tok1", time.Now().UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetShare(ctx, "tok1")
	if got.RevokedAt == "" {
		t.Fatal("the owner could not revoke")
	}
}

// TestListSharesIsOwnerScoped
func TestListSharesIsOwnerScoped(t *testing.T) {
	s, err := NewSqliteStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	now := time.Now().UTC()
	for _, row := range []ShareRow{
		{Token: "a", UserID: "u_1", BookHash: "h1", Title: "mine",
			CreatedAt: now.Format(time.RFC3339), ExpiresAt: now.Add(time.Hour).Format(time.RFC3339)},
		{Token: "b", UserID: "u_2", BookHash: "h2", Title: "theirs",
			CreatedAt: now.Format(time.RFC3339), ExpiresAt: now.Add(time.Hour).Format(time.RFC3339)},
	} {
		if err := s.CreateShare(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := s.ListShares(ctx, "u_1")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Token != "a" {
		t.Fatalf("list leaked another account's share: %+v", rows)
	}
}

// TestDeleteExpiredSharesKeepsRevoked: an expired share is garbage, but a revoked
// one is kept so its owner still sees it listed as revoked.
func TestDeleteExpiredSharesKeepsRevoked(t *testing.T) {
	s, err := NewSqliteStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	past := time.Now().UTC().Add(-48 * time.Hour).Format(time.RFC3339)
	for _, row := range []ShareRow{
		{Token: "expired", UserID: "u_1", BookHash: "h1", CreatedAt: past, ExpiresAt: past},
		{Token: "revoked", UserID: "u_1", BookHash: "h2", CreatedAt: past, ExpiresAt: past,
			RevokedAt: past},
	} {
		if err := s.CreateShare(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	n, err := s.DeleteExpiredShares(ctx, time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("deleted %d rows, want 1 (the revoked one must stay)", n)
	}
	if got, _ := s.GetShare(ctx, "revoked"); got == nil {
		t.Fatal("the revoked share was deleted")
	}
}

// TestIncrementShareDownloads
func TestIncrementShareDownloads(t *testing.T) {
	s, err := NewSqliteStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	now := time.Now().UTC()
	if err := s.CreateShare(ctx, ShareRow{
		Token: "t", UserID: "u_1", BookHash: "h",
		CreatedAt: now.Format(time.RFC3339), ExpiresAt: now.Add(time.Hour).Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if err := s.IncrementShareDownloads(ctx, "t"); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := s.GetShare(ctx, "t")
	if got.Downloads != 3 {
		t.Fatalf("downloads = %d, want 3", got.Downloads)
	}
}
