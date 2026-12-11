package storage

import (
	"context"
	"strings"
	"testing"

	"readestsync/internal/store"
)

// memAliases is an in-memory StorageAliasStore, enough to exercise resolution
// without pulling a SQLite file into a unit test.
type memAliases struct {
	fwd map[string]string
	rev map[string]string
}

func newMemAliases() *memAliases {
	return &memAliases{fwd: map[string]string{}, rev: map[string]string{}}
}

func (m *memAliases) SaveStorageAlias(_ context.Context, uid, logical, physical string) error {
	m.fwd[uid+"|"+logical] = physical
	m.rev[uid+"|"+physical] = logical
	return nil
}

func (m *memAliases) ResolveStorageAlias(_ context.Context, uid, logical string) (string, error) {
	return m.fwd[uid+"|"+logical], nil
}

func (m *memAliases) ReverseStorageAlias(_ context.Context, uid, physical string) (string, error) {
	return m.rev[uid+"|"+physical], nil
}

func (m *memAliases) DeleteStorageAlias(_ context.Context, uid, logical string) error {
	if p, ok := m.fwd[uid+"|"+logical]; ok {
		delete(m.rev, uid+"|"+p)
		delete(m.fwd, uid+"|"+logical)
	}
	return nil
}

var _ store.StorageAliasStore = (*memAliases)(nil)

// TestOpaqueKeyKeepsDirectoryAndExtension: the random name replaces only the
// filename. The directory carries the book hash the client navigates by, and the
// extension is what tells an epub from a cover — neither is part of the secret.
func TestOpaqueKeyKeepsDirectoryAndExtension(t *testing.T) {
	h := &StorageHandler{}
	logical := "u_abc/Readest/Books/deadbeef/杨小落的便宜奶爸.epub"
	got := h.opaqueKeyFor(logical)

	if !strings.HasPrefix(got, "u_abc/Readest/Books/deadbeef/") {
		t.Fatalf("directory changed: %s", got)
	}
	if !strings.HasSuffix(got, ".epub") {
		t.Fatalf("extension lost: %s", got)
	}
	if got == logical {
		t.Fatal("name was not replaced")
	}
	leaf := got[strings.LastIndex(got, "/")+1:]
	if strings.Contains(leaf, "杨") || strings.Contains(leaf, "奶爸") {
		t.Fatalf("original title leaked into the stored name: %s", leaf)
	}
	// 32 hex characters plus the extension.
	if len(leaf) != 32+len(".epub") {
		t.Fatalf("unexpected leaf shape: %q", leaf)
	}
}

// TestOpaqueKeyIsNotDerivedFromTheName: two objects with the same logical name
// must not collide, and the same object named twice must not map to the same
// stored name — a digest of the title would confirm a guessed title.
func TestOpaqueKeyIsFreshEachTime(t *testing.T) {
	h := &StorageHandler{}
	logical := "u_abc/Readest/Books/deadbeef/cover.png"
	a := h.opaqueKeyFor(logical)
	b := h.opaqueKeyFor(logical)
	if a == b {
		t.Fatalf("two calls returned the same name: %s", a)
	}
}

// TestPhysicalKeyFallsBackWithoutAlias: files uploaded before the feature existed
// have no alias row, and must keep resolving to their own name rather than 404.
func TestPhysicalKeyFallsBackWithoutAlias(t *testing.T) {
	ctx := context.Background()
	h := &StorageHandler{}
	h.AttachStorageAliases(newMemAliases(), true)

	logical := "u_abc/Readest/Books/deadbeef/old.epub"
	if got := h.physicalKey(ctx, "u_abc", logical); got != logical {
		t.Fatalf("unknown alias should fall through, got %q", got)
	}
}

// TestPhysicalKeyResolvesAlias covers the happy path: upload records the pair,
// later reads arrive with the logical key and are sent to the stored one.
func TestPhysicalKeyResolvesAlias(t *testing.T) {
	ctx := context.Background()
	aliases := newMemAliases()
	h := &StorageHandler{}
	h.AttachStorageAliases(aliases, true)

	logical := "u_abc/Readest/Books/deadbeef/new.epub"
	physical := h.opaqueKeyFor(logical)
	if err := aliases.SaveStorageAlias(ctx, "u_abc", logical, physical); err != nil {
		t.Fatalf("save: %v", err)
	}

	if got := h.physicalKey(ctx, "u_abc", logical); got != physical {
		t.Fatalf("physicalKey = %q, want %q", got, physical)
	}
	// And the list path maps back, so the client still sees what it wrote.
	if got, _ := aliases.ReverseStorageAlias(ctx, "u_abc", physical); got != logical {
		t.Fatalf("reverse = %q, want %q", got, logical)
	}
}

// TestOpaqueNamesDisabledByDefault: without the flag the handler must not touch
// the alias store at all — an existing deployment keeps its layout.
func TestOpaqueNamesDisabledByDefault(t *testing.T) {
	ctx := context.Background()
	aliases := newMemAliases()
	h := &StorageHandler{}
	h.AttachStorageAliases(aliases, false)

	logical := "u_abc/Readest/Books/deadbeef/x.epub"
	if got := h.physicalKey(ctx, "u_abc", logical); got != logical {
		t.Fatalf("disabled handler rewrote the key: %q", got)
	}
	if len(aliases.fwd) != 0 {
		t.Fatalf("disabled handler wrote aliases")
	}
}

// TestOpaqueNamesNeedAStore: enabling the flag on a backend without the table
// must leave the feature off instead of failing every read.
func TestOpaqueNamesNeedAStore(t *testing.T) {
	h := &StorageHandler{}
	h.AttachStorageAliases(nil, true)
	if h.opaqueNames {
		t.Fatal("opaque names enabled without an alias store")
	}
	logical := "u_abc/Readest/Books/deadbeef/x.epub"
	if got := h.physicalKey(context.Background(), "u_abc", logical); got != logical {
		t.Fatalf("got %q", got)
	}
}
