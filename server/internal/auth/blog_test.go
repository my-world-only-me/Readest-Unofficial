package auth

import (
	"testing"

	"readestsync/internal/typecho"
)

// The blog source is exercised through the real in-memory store: what matters is
// the mapping and the switch, and a hand-written stub would only test itself.

// TestBlogSourceIsOffByDefault: AUTH_SOURCE=local must never touch the blog.
func TestBlogSourceIsOffByDefault(t *testing.T) {
	h := newTestHandlerAllowRegister(t)
	if h.blogEnabled() {
		t.Fatal("the blog source must be off unless attached")
	}
	u, err := h.loginWithBlogSources(reqCtx(), "blogger@example.com", "pw")
	if err != nil {
		t.Fatal(err)
	}
	if u != nil {
		t.Fatal("a login with no blog source must not authenticate anyone")
	}
	if got, _ := h.users.GetUserByEmail(reqCtx(), "blogger@example.com"); got != nil {
		t.Fatal("a login with no blog source must not create an account")
	}
}

// TestBlogAccountCreatedFromBlogUser: the first blog login mints a normal Readest
// account carrying the blog's display name.
func TestBlogAccountCreatedFromBlogUser(t *testing.T) {
	h := newTestHandlerAllowRegister(t)

	blogUser := &typecho.User{UID: 7, Name: "Huimo", Email: "woner@example.com", Screen: "胡某"}
	acct, err := h.resolveBlogAccount(reqCtx(), blogUser)
	if err != nil {
		t.Fatal(err)
	}
	if acct == nil || acct.Email != "woner@example.com" {
		t.Fatalf("account not created: %+v", acct)
	}
	if acct.DisplayName != "胡某" {
		t.Fatalf("display name = %q, want the blog screenName", acct.DisplayName)
	}
	// No local password: the credential lives in the blog.
	if acct.PasswordHash != "" {
		t.Fatal("a blog-backed account should not carry a local password")
	}

	// A second login reuses the same account rather than creating another.
	again, err := h.resolveBlogAccount(reqCtx(), blogUser)
	if err != nil {
		t.Fatal(err)
	}
	if again == nil || again.ID != acct.ID {
		t.Fatalf("a repeat login created a second account")
	}
}

// TestBlogAccountAdoptsExistingEmail: someone who already registered locally
// with the same address keeps that identity — and therefore that library.
func TestBlogAccountAdoptsExistingEmail(t *testing.T) {
	h := newTestHandlerAllowRegister(t)
	claims := registerAndClaims(t, h) // a@example.com

	blogUser := &typecho.User{UID: 1, Name: "someone", Email: "a@example.com", Screen: "新名字"}
	acct, err := h.resolveBlogAccount(reqCtx(), blogUser)
	if err != nil {
		t.Fatal(err)
	}
	if acct.ID != claims.Subject {
		t.Fatalf("the existing account was not adopted: %s vs %s", acct.ID, claims.Subject)
	}
	if acct.DisplayName != "新名字" {
		t.Fatalf("display name not synced from the blog: %q", acct.DisplayName)
	}
}

// TestDetachingKeepsAccounts is the decoupling contract: flipping AUTH_SOURCE back
// to local removes the credential path but leaves every account and library.
func TestDetachingKeepsAccounts(t *testing.T) {
	h := newTestHandlerAllowRegister(t)
	claims := registerAndClaims(t, h)

	h.AttachBlogSource(nil)
	if h.blogEnabled() {
		t.Fatal("attaching nil must disable the blog path")
	}
	u, err := h.users.GetUserByID(reqCtx(), claims.Subject)
	if err != nil || u == nil {
		t.Fatal("disabling the blog source must not remove accounts")
	}
	// And a normal local login still works.
	if rec := post(h.Login, "/api/auth",
		`{"email":"a@example.com","password":"hunter2hunter2"}`); rec.Code != 200 {
		t.Fatalf("local login broke after detaching the blog: %d", rec.Code)
	}
}

// TestLocalPasswordWinsOverBlog: a locally set password is tried first, so an
// account with its own credential is not at the blog's mercy.
func TestLocalPasswordWinsOverBlog(t *testing.T) {
	h := newTestHandlerAllowRegister(t)
	claims := registerAndClaims(t, h)
	_ = claims

	u, err := h.loginWithBlogSources(reqCtx(), "a@example.com", "hunter2hunter2")
	if err != nil {
		t.Fatal(err)
	}
	if u == nil {
		t.Fatal("the local password did not authenticate")
	}
}
