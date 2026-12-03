package proxy

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
)

// sha256Sum is a small indirection so the derivation reads clearly above.
func sha256Sum(s string) [32]byte { return sha256.Sum256([]byte(s)) }

// Send to Readest.
//
// The feature is an inbound mail pipeline: users get `<slug>-<token>@<domain>`,
// mail to that address lands in an inbox table, and the client drains it. Running
// it needs an MX record plus a mail handler, which a sync server does not have.
//
// These endpoints exist so the settings page renders and can say *why* the
// feature is off, instead of failing all three of its parallel loads with a 404.
// The address is still generated and stored per account, because the client shows
// it and lets the user edit the slug; only delivery is missing.

// sendAddress derives the account's inert send address.
//
// The shape must match what the client parses (`slugOf` splits on '@' and takes
// the part before the first '-'), so a stable per-user token is appended.
type sendAddress struct {
	Address   string `json:"address"`
	Enabled   bool   `json:"enabled,omitempty"`
	CreatedAt string `json:"created_at,omitempty"`
	RotatedAt any    `json:"rotated_at"`
}

// SendAddressBase is the domain part of the generated address.
//
// Empty means "this deployment has no send domain", which is the honest default:
// inventing one would show users an address that cannot receive anything.
var sendAddressBase = ""

// slugPattern bounds the editable part of the address.
var slugPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,31}$`)

// defaultSlug builds a slug from the account id when the user has not chosen one.
func defaultSlug(userID string) string {
	// Keep it short and lowercase; the id already starts with "u_".
	s := strings.ToLower(userID)
	s = strings.TrimPrefix(s, "u_")
	if len(s) > 12 {
		s = s[:12]
	}
	if s == "" {
		s = "reader"
	}
	return s
}

// sendToken returns a short stable token for the address.
//
// Derived from the account id so it does not churn between calls: an address that
// changed on every page load would be useless even for display.
func sendToken(userID string) string {
	sum := sha256Sum(userID)
	return base64.RawURLEncoding.EncodeToString(sum[:6])
}

// SendAddress serves GET/POST /api/send/address.
func SendAddress(w http.ResponseWriter, r *http.Request) {
	uid := currentUserID(r)
	if uid == "" {
		writeAPIError(w, http.StatusForbidden, "AUTH", "not authenticated")
		return
	}
	slug := defaultSlug(uid)
	if r.Method == http.MethodPost {
		var body struct {
			Slug string `json:"slug"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body); err == nil {
			s := strings.ToLower(strings.TrimSpace(body.Slug))
			if s != "" && slugPattern.MatchString(s) {
				slug = s
			}
		}
	}
	addr := slug + "-" + sendToken(uid)
	if sendAddressBase != "" {
		addr += "@" + sendAddressBase
	}
	writeJSON(w, sendAddress{Address: addr, RotatedAt: nil})
}

// SendSenders serves GET/POST/DELETE /api/send/senders.
//
// A sender allow-list only means something when mail can arrive, so the list is
// empty and additions are refused with an explanation.
func SendSenders(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, map[string]interface{}{"senders": []interface{}{}})
	case http.MethodPost, http.MethodDelete:
		writeAPIError(w, http.StatusNotImplemented, "VALIDATION",
			"send-to-readest needs a mail domain, which this server does not run")
	default:
		w.Header().Set("Allow", "GET, POST, DELETE")
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// SendInbox serves GET /api/send/inbox.
//
// An empty list, not an error: the settings page loads this alongside the other
// two and a failure there would look like a broken page rather than a feature
// that is off.
func SendInbox(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]interface{}{"items": []interface{}{}})
}

// SendFeatureStatus reports why the feature is unavailable, for the settings page.
func SendFeatureStatus() map[string]interface{} {
	return map[string]interface{}{
		"available": sendAddressBase != "",
		"reason": "no mail domain is configured on this server; inbound mail is " +
			"what delivers books here",
	}
}

// SetSendAddressBase configures the domain part (SEND_ADDRESS_DOMAIN).
func SetSendAddressBase(domain string) {
	sendAddressBase = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(domain), "@"))
}

// currentUserID is wired by main to middleware.UserID, keeping this package free
// of a middleware import (middleware imports proxy, not the other way round).
var currentUserID = func(r *http.Request) string { return "" }

// SetCurrentUserID installs the user-id accessor.
func SetCurrentUserID(fn func(*http.Request) string) {
	if fn != nil {
		currentUserID = fn
	}
}
