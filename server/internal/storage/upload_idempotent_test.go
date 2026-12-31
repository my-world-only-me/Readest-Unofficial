package storage

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"readestsync/internal/middleware"
	"readestsync/internal/store"
)

// memFS is the smallest FileStore that can answer "how big is this object?".
// Only GetRange is exercised by the upload path; the rest exist to satisfy the
// interface.
type memFS struct{ objects map[string][]byte }

func newMemFS() *memFS { return &memFS{objects: map[string][]byte{}} }

func (m *memFS) Put(_ context.Context, key string, r io.Reader, _ int64) error {
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	m.objects[key] = b
	return nil
}

func (m *memFS) Get(_ context.Context, key string) (io.ReadCloser, error) {
	b, ok := m.objects[key]
	if !ok {
		return nil, io.EOF
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

// GetRange honours the probe form (length == 0): report the size, return no
// bytes. That is all blobHasSize reads.
func (m *memFS) GetRange(_ context.Context, key string, offset, length int64) (io.ReadCloser, int64, error) {
	b, ok := m.objects[key]
	if !ok {
		return nil, 0, io.EOF
	}
	total := int64(len(b))
	if length == 0 {
		return io.NopCloser(bytes.NewReader(nil)), total, nil
	}
	end := total
	if length > 0 && offset+length < end {
		end = offset + length
	}
	if offset > end {
		offset = end
	}
	return io.NopCloser(bytes.NewReader(b[offset:end])), total, nil
}

func (m *memFS) Delete(_ context.Context, key string) error {
	delete(m.objects, key)
	return nil
}

func (m *memFS) UploadURL(string) string               { return "" }
func (m *memFS) DownloadURL(string) string             { return "" }
func (m *memFS) List(string) ([]store.FileMeta, error) { return nil, nil }

// uploadOnce runs the upload handler for one request and returns the physical
// key the signed upload URL points at.
func uploadOnce(t *testing.T, h *StorageHandler, fileName string, fileSize int64) string {
	t.Helper()
	body, _ := json.Marshal(map[string]interface{}{
		"fileName": fileName,
		"fileSize": fileSize,
		"bookHash": "deadbeef",
	})
	req := httptest.NewRequest("POST", "/api/storage/upload", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(middleware.WithUserID(req.Context(), "u_abc"))
	w := httptest.NewRecorder()
	h.Upload(w, req)
	if w.Code != 200 {
		t.Fatalf("upload status %d: %s", w.Code, w.Body.String())
	}
	var resp struct {
		UploadURL   string `json:"uploadUrl"`
		DownloadURL string `json:"downloadUrl"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("bad body: %s", err)
	}
	u, err := url.Parse(resp.UploadURL)
	if err != nil {
		t.Fatalf("bad uploadUrl: %s", err)
	}
	return strings.TrimPrefix(u.Path, "/api/storage/blob/")
}

// TestUploadReusesExistingObject: re-uploading the same file must hand back the
// SAME object name. A fresh UUID each time is what turned every retry into an
// extra copy — the old ones were never deleted, quota filled with duplicates, and
// writes eventually started failing with QUOTA_EXCEEDED.
func TestUploadReusesExistingObject(t *testing.T) {
	fs := newMemFS()
	aliases := newMemAliases()
	h := &StorageHandler{fs: fs}
	h.AttachStorageAliases(aliases, true)

	const logical = "u_abc/Readest/Books/deadbeef/novel.epub"
	// Pretend the file is already stored: alias row plus real bytes of size 100.
	if err := aliases.SaveStorageAlias(context.Background(), "u_abc", logical, "u_abc/Readest/Books/deadbeef/known.epub"); err != nil {
		t.Fatal(err)
	}
	fs.objects["u_abc/Readest/Books/deadbeef/known.epub"] = make([]byte, 100)

	got := uploadOnce(t, h, "Readest/Books/deadbeef/novel.epub", 100)

	if got != "u_abc/Readest/Books/deadbeef/known.epub" {
		t.Fatalf("second upload minted a new name: %q (want the existing one)", got)
	}
}

// TestUploadMintsNewNameWhenSizeDiffers: a re-export or a different edition has
// the same path but different bytes, and must be written to a new object.
func TestUploadMintsNewNameWhenSizeDiffers(t *testing.T) {
	fs := newMemFS()
	aliases := newMemAliases()
	h := &StorageHandler{fs: fs}
	h.AttachStorageAliases(aliases, true)

	const logical = "u_abc/Readest/Books/deadbeef/novel.epub"
	if err := aliases.SaveStorageAlias(context.Background(), "u_abc", logical, "u_abc/Readest/Books/deadbeef/known.epub"); err != nil {
		t.Fatal(err)
	}
	fs.objects["u_abc/Readest/Books/deadbeef/known.epub"] = make([]byte, 100)

	got := uploadOnce(t, h, "Readest/Books/deadbeef/novel.epub", 999)

	if got == "u_abc/Readest/Books/deadbeef/known.epub" {
		t.Fatal("different size reused the old object; it must be rewritten")
	}
	// And the alias must now point at the new object, or reads would still hit
	// the stale bytes.
	if now, _ := aliases.ResolveStorageAlias(context.Background(), "u_abc", logical); now != got {
		t.Fatalf("alias not updated: %q, want %q", now, got)
	}
}

// TestUploadFirstTimeMintsOpaqueName: with no prior object the name must be a
// random one, not the readable path.
func TestUploadFirstTimeMintsOpaqueName(t *testing.T) {
	fs := newMemFS()
	h := &StorageHandler{fs: fs}
	h.AttachStorageAliases(newMemAliases(), true)

	got := uploadOnce(t, h, "Readest/Books/deadbeef/first.epub", 10)

	if strings.Contains(got, "first.epub") {
		t.Fatalf("readable name leaked into storage key: %q", got)
	}
	if !strings.HasSuffix(got, ".epub") {
		t.Fatalf("extension lost: %q", got)
	}
}
