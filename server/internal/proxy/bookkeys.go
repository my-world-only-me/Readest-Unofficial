package proxy

import (
	"strings"
	"unicode/utf8"
)

// Reconstructing a book's storage filename.
//
// The client sends only `bookHash`, `title` and `format` when it creates a share —
// NOT the object key. The key is
//
//	<user>/Readest/Books/<hash>/<makeSafeFilename(title)>.<ext>
//
// (apps/readest-app/src/utils/book.ts:getLocalBookFilename, which is what the
// uploader uses for the local-disk backend). Guessing `<hash>/<hash>` — which an
// earlier version of this file did — produces a URL that is perfectly signed and
// always 404, which is exactly the "分享页下载没反应" symptom.

// bookExtensions mirrors libs/document.ts:EXTS. Only the on-disk formats matter
// here; ABS streams and never writes a file.
var bookExtensions = map[string]string{
	"EPUB": "epub",
	"PDF":  "pdf",
	"MOBI": "mobi",
	"AZW":  "azw",
	"AZW3": "azw3",
	"CBZ":  "cbz",
	"FB2":  "fb2",
	"FBZ":  "fbz",
	"TXT":  "txt",
	"MD":   "md",
	"HTML": "html",
}

// bookExtension returns the file extension for a format, or "" when unknown.
func bookExtension(format string) string {
	if e, ok := bookExtensions[strings.ToUpper(strings.TrimSpace(format))]; ok {
		return e
	}
	// Some clients send the extension itself ("epub").
	f := strings.ToLower(strings.TrimSpace(format))
	for _, e := range bookExtensions {
		if f == e {
			return e
		}
	}
	return ""
}

// makeSafeFilename mirrors utils/misc.ts:makeSafeFilename.
//
// The exact same rules must apply or the reconstructed key silently differs from
// the stored one: Windows-restricted characters and control characters become
// "_", leading/trailing space is trimmed, reserved device names get a suffix, and
// the result is capped at 250 UTF-8 bytes (Android's filename limit).
func makeSafeFilename(name string) string {
	const replacement = '_'
	unsafe := func(r rune) bool {
		switch r {
		case '<', '>', ':', '%', '#', '"', '/', '\\', '|', '?', '*':
			return true
		}
		return r < 0x20
	}
	var b strings.Builder
	for _, r := range name {
		if unsafe(r) {
			b.WriteRune(replacement)
			continue
		}
		b.WriteRune(r)
	}
	safeName := strings.TrimSpace(b.String())

	switch strings.ToLower(safeName) {
	case "con", "prn", "aux", "nul",
		"com1", "com2", "com3", "com4", "com5", "com6", "com7", "com8", "com9",
		"lpt1", "lpt2", "lpt3", "lpt4", "lpt5", "lpt6", "lpt7", "lpt8", "lpt9":
		safeName += string(replacement)
	}

	// Cap by BYTES, cutting whole runes: the client measures UTF-8 length, and a
	// half-cut multi-byte character would never match the stored key.
	for len(safeName) > 250 {
		_, size := utf8.DecodeLastRuneInString(safeName)
		safeName = safeName[:len(safeName)-size]
	}
	return safeName
}

// bookFileKeys returns the candidate keys for a book, most likely first.
//
// Several candidates rather than one because the client's naming depends on the
// storage backend it believes it is talking to (r2 uses the title, s3 uses the
// bare hash) and older uploads used a third shape. Trying them in order and
// stopping at the first that exists is what makes a share link work regardless of
// which client wrote the object.
func bookFileKeys(uid, hash, title, format string) []string {
	dir := uid + "/Readest/Books/" + hash + "/"
	ext := bookExtension(format)

	var keys []string
	if name := makeSafeFilename(title); name != "" && ext != "" {
		keys = append(keys, dir+name+"."+ext)
	}
	// The s3 shape: the hash itself as the filename.
	if ext != "" {
		keys = append(keys, dir+hash+"."+ext)
	}
	// The bare-hash shape an earlier version of this file produced, kept last so a
	// share created before the fix keeps resolving.
	keys = append(keys, dir+hash)
	return keys
}

// bookCoverKeys returns the candidate cover keys.
func bookCoverKeys(uid, hash string) []string {
	return []string{uid + "/Readest/Books/" + hash + "/cover.png"}
}
