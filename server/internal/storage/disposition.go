package storage

import (
	"net/url"
	"strings"
)

// Download response helpers.
//
// A blob URL opened in a browser must SAVE the file, not render it. Without a
// filename the browser receives `application/octet-stream` with no name, tries to
// display it inline, and appears to do nothing — which is exactly how "下载没反应"
// presents.

// blobFilename returns the last path segment of a storage key.
//
// The key is `<user>/Readest/Books/<hash>/<filename>`, so the last segment is the
// name the client uploaded. Anything that is not a plain name (empty, ".", "..",
// or containing a slash after trimming) yields "" so no header is invented.
func blobFilename(key string) string {
	trimmed := strings.Trim(key, "/")
	if trimmed == "" {
		return ""
	}
	if i := strings.LastIndexByte(trimmed, '/'); i >= 0 {
		trimmed = trimmed[i+1:]
	}
	if trimmed == "" || trimmed == "." || trimmed == ".." || strings.ContainsAny(trimmed, "\r\n") {
		return ""
	}
	return trimmed
}

// contentDisposition builds an attachment header that survives non-ASCII names.
//
// HTTP headers are latin-1, so a Chinese title cannot be placed raw in
// `filename=`. RFC 6266 / RFC 5987 solve this with an ASCII fallback plus a
// UTF-8 `filename*`; browsers prefer the latter. The fallback keeps the extension
// so a client that ignores `filename*` still saves a usable file.
func contentDisposition(name string) string {
	if isASCII(name) {
		return `attachment; filename="` + escapeQuoted(name) + `"`
	}
	ascii := asciiFallback(name)
	return `attachment; filename="` + escapeQuoted(ascii) + `"; filename*=UTF-8''` + rfc5987Escape(name)
}

// isASCII reports whether a string can go into a header verbatim.
func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// escapeQuoted escapes a value for a quoted-string header parameter.
func escapeQuoted(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return s
}

// asciiFallback reduces a name to a safe ASCII form, preserving the extension.
func asciiFallback(name string) string {
	ext := ""
	if i := strings.LastIndexByte(name, '.'); i > 0 && i < len(name)-1 {
		ext = name[i:]
	}
	base := strings.TrimSuffix(name, ext)
	var b strings.Builder
	for _, r := range base {
		switch {
		case r < 0x80 && r != '"' && r != '\\' && r != '\r' && r != '\n':
			b.WriteRune(r)
		case r == ' ':
			b.WriteByte('_')
		}
	}
	out := b.String()
	if strings.TrimSpace(out) == "" {
		out = "download"
	}
	// Keep the ASCII fallback short; the real name travels in filename*.
	if len(out) > 80 {
		out = out[:80]
	}
	return out + ext
}

// rfc5987Escape percent-encodes a UTF-8 name for `filename*=UTF-8”…`.
func rfc5987Escape(s string) string {
	// url.PathEscape leaves a few characters alone that RFC 5987 wants escaped,
	// so the result is post-processed to the attr-char set.
	escaped := url.PathEscape(s)
	escaped = strings.ReplaceAll(escaped, "+", "%2B")
	escaped = strings.ReplaceAll(escaped, "~", "%7E")
	escaped = strings.ReplaceAll(escaped, "'", "%27")
	escaped = strings.ReplaceAll(escaped, "(", "%28")
	escaped = strings.ReplaceAll(escaped, ")", "%29")
	return escaped
}
