package auth

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"readestsync/internal/store"
)

// Signed-in devices.
//
// The client's profile page lists the devices on the account and can sign
// another one out. It reads a specific shape (utils/syncDevices.ts):
//
//	{ devices: [{ id, client, os, lastActiveAt, current }], limit, blocked }
//
// The server groups raw sessions by device. Upstream does that grouping from the
// user agent; here the grouping key is the same, because a single device can hold
// several sessions (one per token refresh) and listing each would be noise.

// deviceLimit is the number of devices the plan syncs on, or 0 for "no limit".
// Every account here is `pro`, which the client treats as unlimited.
const deviceLimit = 0

// sessionsHandler serves GET/DELETE /api/auth/sessions.
func (h *Handler) Sessions(w http.ResponseWriter, r *http.Request) {
	claims := ClaimsFrom(r)
	if claims == nil {
		writeError(w, http.StatusForbidden, codeAuth, "not authenticated")
		return
	}
	switch r.Method {
	case http.MethodGet:
		h.listSessions(w, r, claims)
	case http.MethodDelete:
		h.deleteSession(w, r, claims)
	default:
		w.Header().Set("Allow", "GET, DELETE")
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (h *Handler) listSessions(w http.ResponseWriter, r *http.Request, claims *Claims) {
	rows, err := h.sessions.ListSessions(r.Context(), claims.Subject)
	if err != nil {
		slog.Error("list sessions", "user_id", claims.Subject, "error", err)
		writeError(w, http.StatusInternalServerError, codeServer, "internal server error")
		return
	}
	// Record this device if it is not known yet: a token minted before this table
	// existed would otherwise never appear in its own device list. Re-reading
	// rather than appending keeps one row per session — appending here produced a
	// second, agent-less entry for the same session, which showed up as a phantom
	// device.
	ua := r.Header.Get("User-Agent")
	if claims.SessionID != "" && !hasSession(rows, claims.SessionID) {
		now := nowRFC3339()
		if err := h.sessions.CreateSession(r.Context(), store.SessionRow{
			ID: claims.SessionID, UserID: claims.Subject, UserAgent: truncateAgent(ua),
			CreatedAt: now, LastActiveAt: now,
		}); err != nil {
			slog.Warn("record session", "user_id", claims.Subject, "error", err)
		} else if refreshed, err := h.sessions.ListSessions(r.Context(), claims.Subject); err == nil {
			rows = refreshed
		}
	}
	writeJSON(w, http.StatusOK, buildDevicesResponse(rows, claims.SessionID))
}

func (h *Handler) deleteSession(w http.ResponseWriter, r *http.Request, claims *Claims) {
	var body struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, codeValidation, "invalid JSON body")
		return
	}
	if body.ID == "" {
		writeError(w, http.StatusBadRequest, codeValidation, "missing device")
		return
	}
	rows, err := h.sessions.ListSessions(r.Context(), claims.Subject)
	if err != nil {
		slog.Error("list sessions", "user_id", claims.Subject, "error", err)
		writeError(w, http.StatusInternalServerError, codeServer, "internal server error")
		return
	}
	groups := groupSessions(rows, claims.SessionID)
	var target *deviceGroup
	for i := range groups {
		if groups[i].ID == body.ID && !groups[i].Current {
			target = &groups[i]
			break
		}
	}
	// The current device is refused on purpose: it signs out through Sign Out, so
	// an accidental click cannot kill the session making the request.
	if target == nil {
		writeError(w, http.StatusNotFound, codeValidation, "device not found")
		return
	}
	if err := h.sessions.DeleteSessions(r.Context(), claims.Subject, target.SessionIDs); err != nil {
		slog.Error("delete sessions", "user_id", claims.Subject, "error", err)
		writeError(w, http.StatusInternalServerError, codeServer, "internal server error")
		return
	}
	kept := make([]store.SessionRow, 0, len(rows))
	for _, row := range rows {
		if !containsString(target.SessionIDs, row.ID) {
			kept = append(kept, row)
		}
	}
	writeJSON(w, http.StatusOK, buildDevicesResponse(kept, claims.SessionID))
}

// syncDevice is one entry of the client's `devices` array.
type syncDevice struct {
	ID           string `json:"id"`
	Client       string `json:"client"`
	OS           string `json:"os"`
	LastActiveAt string `json:"lastActiveAt"`
	Current      bool   `json:"current"`
}

// devicesResponse is the body the client parses.
type devicesResponse struct {
	Devices []syncDevice `json:"devices"`
	Limit   int          `json:"limit"`
	Blocked bool         `json:"blocked"`
}

// deviceGroup is the internal grouping: several sessions can belong to one device.
type deviceGroup struct {
	ID           string
	Client       string
	OS           string
	LastActiveAt string
	Current      bool
	SessionIDs   []string
}

func buildDevicesResponse(rows []store.SessionRow, currentID string) devicesResponse {
	groups := groupSessions(rows, currentID)
	out := make([]syncDevice, 0, len(groups))
	for _, g := range groups {
		out = append(out, syncDevice{
			ID: g.ID, Client: g.Client, OS: g.OS,
			LastActiveAt: g.LastActiveAt, Current: g.Current,
		})
	}
	return devicesResponse{
		Devices: out,
		// 0 means "no limit" to the client, which is the case for every account
		// on a self-hosted server.
		Limit:   deviceLimit,
		Blocked: deviceLimit > 0 && len(out) > deviceLimit,
	}
}

// osPatterns mirrors the client's own table so the same agent yields the same
// label on both sides.
var osPatterns = []struct {
	re   *regexp.Regexp
	name string
}{
	{regexp.MustCompile(`(?i)iPad`), "iPad"},
	{regexp.MustCompile(`(?i)iPhone|iPod`), "iPhone"},
	{regexp.MustCompile(`(?i)Android`), "Android"},
	{regexp.MustCompile(`(?i)CrOS`), "ChromeOS"},
	{regexp.MustCompile(`(?i)Mac OS X|Macintosh`), "macOS"},
	{regexp.MustCompile(`(?i)Windows`), "Windows"},
	{regexp.MustCompile(`(?i)Linux`), "Linux"},
}

// clientPatterns name the app from its agent string.
var clientPatterns = []struct {
	re   *regexp.Regexp
	name string
}{
	{regexp.MustCompile(`(?i)Readest`), "Readest"},
	{regexp.MustCompile(`(?i)KOReader`), "KOReader"},
	{regexp.MustCompile(`(?i)Edg/`), "Edge"},
	{regexp.MustCompile(`(?i)Firefox/`), "Firefox"},
	{regexp.MustCompile(`(?i)Chrome/`), "Chrome"},
	{regexp.MustCompile(`(?i)Safari/`), "Safari"},
	{regexp.MustCompile(`(?i)okhttp|Dart|CFNetwork`), "App"},
}

// describeAgent turns a user agent into the (client, os) pair the UI shows.
func describeAgent(ua string) (client, osName string) {
	ua = strings.TrimSpace(ua)
	if ua == "" {
		return "", ""
	}
	for _, p := range clientPatterns {
		if p.re.MatchString(ua) {
			client = p.name
			break
		}
	}
	for _, p := range osPatterns {
		if p.re.MatchString(ua) {
			osName = p.name
			break
		}
	}
	return client, osName
}

// groupSessions folds sessions into devices, most recently active first.
func groupSessions(rows []store.SessionRow, currentID string) []deviceGroup {
	byKey := map[string]*deviceGroup{}
	order := make([]string, 0, len(rows))
	for _, row := range rows {
		client, osName := describeAgent(row.UserAgent)
		key := client + "|" + osName
		if key == "|" {
			// An unrecognisable agent still deserves its own entry rather than
			// being merged into one anonymous bucket with unrelated devices.
			key = "session:" + row.ID
		}
		g, ok := byKey[key]
		if !ok {
			g = &deviceGroup{ID: key, Client: client, OS: osName, LastActiveAt: row.LastActiveAt}
			byKey[key] = g
			order = append(order, key)
		}
		g.SessionIDs = append(g.SessionIDs, row.ID)
		// Rows arrive newest-first, so the first seen is the latest; keep the
		// comparison anyway so the function does not depend on caller ordering.
		if row.LastActiveAt > g.LastActiveAt {
			g.LastActiveAt = row.LastActiveAt
		}
		if row.ID == currentID {
			g.Current = true
		}
	}
	out := make([]deviceGroup, 0, len(order))
	for _, k := range order {
		out = append(out, *byKey[k])
	}
	// Newest device first, so "this device" is easy to find.
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].LastActiveAt > out[j-1].LastActiveAt; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	// The device that made the request is the "this device" group by definition;
	// a group is one device, so mark the one holding the current session.
	if currentID != "" {
		for i := range out {
			if containsString(out[i].SessionIDs, currentID) {
				out[i].Current = true
			}
		}
	}
	return out
}

func hasSession(rows []store.SessionRow, id string) bool {
	for _, r := range rows {
		if r.ID == id {
			return true
		}
	}
	return false
}

func containsString(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

// nowRFC3339 is the timestamp format the client parses for device lists.
func nowRFC3339() string { return time.Now().UTC().Format(time.RFC3339) }

// recordSession is called when a token is issued so the device list is complete
// without waiting for a later authenticated request.
func (h *Handler) recordSession(ctx context.Context, userID, sessionID, userAgent string) {
	if h.sessions == nil || sessionID == "" {
		return
	}
	now := nowRFC3339()
	if err := h.sessions.CreateSession(ctx, store.SessionRow{
		ID: sessionID, UserID: userID, UserAgent: truncateAgent(userAgent),
		CreatedAt: now, LastActiveAt: now,
	}); err != nil {
		// A failed bookkeeping write must not fail the login.
		slog.Warn("record session", "user_id", userID, "error", err)
	}
}

// maxStoredAgentLen bounds the stored agent. Some clients send very long strings,
// and the column only exists to label a device in a list.
const maxStoredAgentLen = 512

func truncateAgent(ua string) string {
	ua = strings.TrimSpace(ua)
	if len(ua) > maxStoredAgentLen {
		return ua[:maxStoredAgentLen]
	}
	return ua
}
