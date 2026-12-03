package auth

import (
	"net/url"
	"strings"
)

// Profile field rules.
//
// These live in auth rather than in the user package so the display-name rules
// stay next to the handler that enforces them; the password and email rules stay
// with the credential code.

// maxDisplayNameLen bounds the nickname. The profile header renders it on one
// line, so a longer value would only be truncated there.
const maxDisplayNameLen = 64

// maxAvatarURLLen bounds the stored avatar URL.
const maxAvatarURLLen = 2048

func trimSpace(s string) string { return strings.TrimSpace(s) }

// normalizeDisplayName trims and collapses whitespace.
func normalizeDisplayName(name string) string {
	return strings.Join(strings.Fields(name), " ")
}

// validateDisplayName reports why a nickname is unusable, or "" when it is fine.
//
// An empty nickname is allowed: it means "fall back to the email", which is what
// the header does with a missing name.
func validateDisplayName(name string) string {
	if name == "" {
		return ""
	}
	if len([]rune(name)) > maxDisplayNameLen {
		return "display name is too long"
	}
	// Control characters would break the single-line header and could be used to
	// spoof the layout; they have no place in a name.
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return "display name must not contain control characters"
		}
	}
	return ""
}

// validateAvatarURL reports why an avatar URL is unusable, or "" when it is fine.
//
// Only absolute http(s) URLs pass: the value is rendered as an image source in
// the account header, so a `javascript:` or `data:` URI must never reach it.
func validateAvatarURL(raw string) string {
	if raw == "" {
		return ""
	}
	if len(raw) > maxAvatarURLLen {
		return "avatar URL is too long"
	}
	lower := strings.ToLower(raw)
	if !strings.HasPrefix(lower, "https://") && !strings.HasPrefix(lower, "http://") {
		return "avatar URL must be an http(s) URL"
	}
	if _, err := url.Parse(raw); err != nil {
		return "avatar URL is not a valid URL"
	}
	return ""
}
