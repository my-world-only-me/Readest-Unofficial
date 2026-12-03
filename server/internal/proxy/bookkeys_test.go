package proxy

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

// TestMakeSafeFilenameMatchesTheClient pins the transformation the storage key is
// built with (utils/misc.ts). A single divergent rule means the reconstructed key
// never matches the stored object, and the symptom is a share link that 404s.
func TestMakeSafeFilenameMatchesTheClient(t *testing.T) {
	cases := map[string]string{
		"平常人类的平凡生活":      "平常人类的平凡生活",
		"Book: A Memoir": "Book_ A Memoir",
		`A/B\C`:          "A_B_C",
		"What?":          "What_",
		"  padded  ":     "padded",
		"A&B+C!@~'`":     "A&B+C!@~'`",
		"con":            "con_",
		"CON":            "CON_",
		"nul":            "nul_",
		"com1":           "com1_",
	}
	for in, want := range cases {
		if got := makeSafeFilename(in); got != want {
			t.Fatalf("makeSafeFilename(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestMakeSafeFilenameCapsByBytes: the client truncates at 250 UTF-8 BYTES, not
// runes, because Android rejects longer names. Cutting by rune count would leave a
// longer name here and never match.
func TestMakeSafeFilenameCapsByBytes(t *testing.T) {
	long := ""
	for i := 0; i < 200; i++ {
		long += "书" // 3 bytes each
	}
	got := makeSafeFilename(long)
	if len(got) > 250 {
		t.Fatalf("result is %d bytes, want <= 250", len(got))
	}
	// A half-cut multi-byte character would be invalid UTF-8.
	for _, r := range got {
		if r == '\uFFFD' {
			t.Fatal("the truncation split a multi-byte character")
		}
	}
}

// TestBookExtensionCoversClientFormats: EXTS in libs/document.ts is the source of
// truth; a missing entry means shares for that format never resolve.
func TestBookExtensionCoversClientFormats(t *testing.T) {
	want := map[string]string{
		"EPUB": "epub", "PDF": "pdf", "MOBI": "mobi", "AZW": "azw", "AZW3": "azw3",
		"CBZ": "cbz", "FB2": "fb2", "FBZ": "fbz", "TXT": "txt", "MD": "md", "HTML": "html",
	}
	for format, ext := range want {
		if got := bookExtension(format); got != ext {
			t.Fatalf("bookExtension(%q) = %q, want %q", format, got, ext)
		}
	}
	// Unknown formats yield nothing rather than a made-up extension.
	if got := bookExtension("ABS"); got != "" {
		t.Fatalf("ABS should have no on-disk extension, got %q", got)
	}
}

// TestBookFileKeysOrder: the title-based key (what the local-disk uploader writes)
// must come first, because that is the shape this server actually receives.
func TestBookFileKeysOrder(t *testing.T) {
	keys := bookFileKeys("u_1", "abc123", "平常人类的平凡生活", "EPUB")
	if len(keys) < 2 {
		t.Fatalf("expected several candidates, got %v", keys)
	}
	want := "u_1/Readest/Books/abc123/平常人类的平凡生活.epub"
	if keys[0] != want {
		t.Fatalf("first candidate = %q, want %q", keys[0], want)
	}
	// The bare-hash fallback comes last so older shares still resolve.
	if keys[len(keys)-1] != "u_1/Readest/Books/abc123/abc123" {
		t.Fatalf("last candidate = %q", keys[len(keys)-1])
	}
}

// TestShareDownloadResolvesTheRealKey is the end-to-end regression: a share whose
// book is stored under its TITLE must produce a working URL, not a 404.
func TestShareDownloadResolvesTheRealKey(t *testing.T) {
	prev := currentUserID
	currentUserID = func(r *http.Request) string { return "u_owner" }
	defer func() { currentUserID = prev }()

	stored := map[string]bool{
		"u_owner/Readest/Books/abc123/平常人类的平凡生活.epub": true,
		"u_owner/Readest/Books/abc123/cover.png":      true,
	}
	s := NewShareStore(fakeSigner)
	s.SetExistenceCheck(func(ctx context.Context, key string) bool { return stored[key] })

	rec := shareReq(s, "POST", "/api/share/create",
		`{"bookHash":"abc123","expirationDays":7,"title":"平常人类的平凡生活","format":"EPUB"}`)
	var created struct {
		Token string `json:"token"`
	}
	jsonDecode(rec.Body.String(), &created)

	dl := shareReq(s, "GET", "/api/share/"+created.Token+"/download", "")
	if dl.Code != http.StatusOK {
		t.Fatalf("download got %d: %s", dl.Code, dl.Body.String())
	}
	if !strings.Contains(dl.Body.String(), "%E5%B9%B3%E5%B8%B8") &&
		!strings.Contains(dl.Body.String(), "平常人类的平凡生活") {
		t.Fatalf("the signed URL does not point at the titled file: %s", dl.Body.String())
	}
}

// TestShareDownloadReportsMissingFile: a share whose bytes are gone must say so
// rather than sign a URL that cannot work.
func TestShareDownloadReportsMissingFile(t *testing.T) {
	prev := currentUserID
	currentUserID = func(r *http.Request) string { return "u_owner" }
	defer func() { currentUserID = prev }()

	s := NewShareStore(fakeSigner)
	s.SetExistenceCheck(func(ctx context.Context, key string) bool { return false })

	rec := shareReq(s, "POST", "/api/share/create",
		`{"bookHash":"gone","expirationDays":7,"title":"Missing","format":"EPUB"}`)
	var created struct {
		Token string `json:"token"`
	}
	jsonDecode(rec.Body.String(), &created)

	dl := shareReq(s, "GET", "/api/share/"+created.Token+"/download", "")
	if dl.Code != http.StatusNotFound {
		t.Fatalf("got %d, want 404 for a missing file", dl.Code)
	}
}
