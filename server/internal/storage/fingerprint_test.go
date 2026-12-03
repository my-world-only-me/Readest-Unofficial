package storage

import (
	"context"
	"io"
	"strings"
	"sync"
	"testing"
)

// fakeFingerprints is an in-memory BookFingerprintStore.
type fakeFingerprints struct {
	mu   sync.Mutex
	rows map[string]string // "uid|fingerprint" -> key
	// byKey is the reverse index, so re-uploading a different key with the same
	// bytes is detectable the way the real store detects it.
	byKey map[string]string
}

func newFakeFingerprints() *fakeFingerprints {
	return &fakeFingerprints{rows: map[string]string{}, byKey: map[string]string{}}
}

func (f *fakeFingerprints) SaveBookFingerprint(_ context.Context, uid, key, fp string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rows[uid+"|"+fp] = key
	f.byKey[uid+"|"+key] = fp
	return nil
}

func (f *fakeFingerprints) FindBookByFingerprint(_ context.Context, uid, fp string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.rows[uid+"|"+fp], nil
}

func (f *fakeFingerprints) DeleteBookFingerprint(_ context.Context, uid, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if fp, ok := f.byKey[uid+"|"+key]; ok {
		delete(f.rows, uid+"|"+fp)
		delete(f.byKey, uid+"|"+key)
	}
	return nil
}

// TestFingerprintReaderHashesWhatItReads: the digest must cover exactly the bytes
// that were stored, or the duplicate check compares the wrong thing.
func TestFingerprintReaderHashesWhatItReads(t *testing.T) {
	body := "hello fingerprinted world"
	fp := newFingerprintReader(strings.NewReader(body))
	got, err := io.ReadAll(fp)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != body {
		t.Fatalf("reader altered the body: %q", got)
	}
	if len(fp.Sum()) != 64 {
		t.Fatalf("digest = %q, want 64 hex chars", fp.Sum())
	}

	// The same bytes through a fresh reader must produce the same digest.
	fp2 := newFingerprintReader(strings.NewReader(body))
	_, _ = io.ReadAll(fp2)
	if fp.Sum() != fp2.Sum() {
		t.Fatal("the same content produced different digests")
	}
}

// TestFingerprintReaderEmptyBody: an empty upload has no digest, so it never
// looks like a duplicate.
func TestFingerprintReaderEmptyBody(t *testing.T) {
	fp := newFingerprintReader(strings.NewReader(""))
	_, _ = io.ReadAll(fp)
	if fp.Sum() != "" {
		t.Fatalf("empty body produced digest %q", fp.Sum())
	}
}

// TestIsBookBytes: only a book's own bytes are fingerprinted; covers and sidecars
// must not be, or re-uploading a cover would be refused as a duplicate book.
func TestIsBookBytes(t *testing.T) {
	const uid = "u_abc"
	cases := map[string]bool{
		uid + "/Readest/Books/h1/三体.epub":   true,
		uid + "/Readest/Books/h1/book.mobi": true,
		uid + "/Readest/Books/h1/book.azw3": true,
		// Any other filename under Books/<hash>/ is the book's bytes: Readest
		// supports more formats than EPUB, so the rule is an exclusion list.
		uid + "/Readest/Books/h1/other.bin":   true,
		uid + "/Readest/Books/h1/cover.png":   false,
		uid + "/Readest/Books/h1/config.json": false,
		uid + "/Readest/Books/h1/nav.json":    false,
		uid + "/Readest/Books/h1/search.db":   false,
		// Ownership is checked by validUserKey before this runs; isBookBytes only
		// looks at the path shape, so a foreign uid still reads as book-shaped.
		"other/Readest/Books/h1/x.epub":        true,
		uid + "/Readest/Configs/settings.json": false,
		uid + "/Other/Books/h1/x.epub":         false,
		uid + "/Readest/Books/h1":              false,
	}
	for key, want := range cases {
		if got := isBookBytes(key); got != want {
			t.Fatalf("isBookBytes(%q) = %v, want %v", key, got, want)
		}
	}
}

// TestBookHashOf: extracting the hash keeps the 409 body useful.
func TestBookHashOf(t *testing.T) {
	if got := bookHashOf("u_a/Readest/Books/H1/file.epub"); got != "H1" {
		t.Fatalf("bookHashOf = %q, want H1", got)
	}
	if got := bookHashOf("nonsense"); got != "" {
		t.Fatalf("bookHashOf(nonsense) = %q, want empty", got)
	}
}

// TestDuplicateLookupIsPerAccount: the same book under two accounts is two
// accounts' data. A lookup that ignored the account would tell one user what
// another owns.
func TestDuplicateLookupIsPerAccount(t *testing.T) {
	h := &StorageHandler{}
	store := newFakeFingerprints()
	h.AttachFingerprintStore(store)
	ctx := context.Background()

	const sum = "deadbeef"
	if err := store.SaveBookFingerprint(ctx, "u_a", "u_a/Readest/Books/h1/a.epub", sum); err != nil {
		t.Fatal(err)
	}

	if key, dup := h.LookupBookFingerprint(ctx, "u_a", sum); !dup || key == "" {
		t.Fatal("u_a should see its own book as a duplicate")
	}
	if _, dup := h.LookupBookFingerprint(ctx, "u_b", sum); dup {
		t.Fatal("u_b must not see u_a's fingerprint")
	}
}

// TestDuplicateLookupWithoutStoreIsSafe: a deployment that never wires the store
// must keep uploading, not panic.
func TestDuplicateLookupWithoutStoreIsSafe(t *testing.T) {
	h := &StorageHandler{}
	if _, dup := h.LookupBookFingerprint(context.Background(), "u_a", "abc"); dup {
		t.Fatal("no store must mean no duplicate")
	}
	h.RecordBookFingerprint(context.Background(), "u_a", "u_a/Readest/Books/h/x.epub", "abc")
}
