package sync

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
)

func isoFromMs(ms int64) string {
	if ms <= 0 {
		return ""
	}
	return time.UnixMilli(ms).UTC().Format(time.RFC3339Nano)
}

// isoNowMs formats the current time as an ISO-8601 timestamp with millisecond
// (in fact microsecond-capable) precision.
//
// Precision is not cosmetic here: `synced_at` is the books pull cursor and the
// client advances it by +1 ms. Stamping whole seconds made every row written in
// the same second share one cursor value, so rows written after a device's
// pull were skipped forever. The official schema's timestamptz has microsecond
// resolution for exactly this reason.
func isoNowMs() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.000000Z07:00")
}

// isoFromTimeMs formats an epoch-ms value at millisecond precision.
func isoFromTimeMs(ms int64) string {
	return time.UnixMilli(ms).UTC().Format("2006-01-02T15:04:05.000000Z07:00")
}

// isoFromTimeMsPtr is isoFromTimeMs for an optional value.
func isoFromTimeMsPtr(ms *int64) *string {
	if ms == nil {
		return nil
	}
	s := isoFromTimeMs(*ms)
	return &s
}

// nowMilli is the server clock in epoch milliseconds, used for every
// server-stamped field and for the ServerTimeMs clock sample.
func nowMilli() int64 { return time.Now().UnixMilli() }

// writeJSON writes a 200 response with a JSON body.
func writeJSON(w http.ResponseWriter, v interface{}) {
	writeJSONStatus(w, http.StatusOK, v)
}

// writeJSONStatus writes a response with an explicit status code. Every JSON
// response goes through here so the Content-Type is always application/json —
// http.Error() would label a JSON body text/plain.
func writeJSONStatus(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeAPIError writes the documented error envelope:
// {"error": "...", "code": "AUTH|QUOTA_EXCEEDED|CLOCK_SKEW|VALIDATION|SERVER|..."}.
func writeAPIError(w http.ResponseWriter, status int, code, message string) {
	writeJSONStatus(w, status, map[string]string{"error": message, "code": code})
}

// writeError reports an internal failure without leaking the underlying error
// text (which can carry SQL, file paths and driver messages) to the client.
// The detail goes to the server log instead.
func writeError(w http.ResponseWriter, err error) {
	slog.Error("request failed", "error", err)
	writeAPIError(w, http.StatusInternalServerError, "SERVER", "internal server error")
}

func mustJSON(v interface{}) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		return []byte("{}")
	}
	return b
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := cryptoRead(b); err != nil {
		return "fallback"
	}
	return hex.EncodeToString(b)
}

// cryptoRead fills b from the system CSPRNG.
func cryptoRead(b []byte) (int, error) {
	return rand.Read(b)
}

// itoa is a local helper so error messages can index into a batch.
func itoa(i int) string { return strconv.Itoa(i) }

// hlcPhysicalMs extracts the physical (epoch-ms) component of an HLC string
// such as "0000000000064-00000000-dev-a".
func hlcPhysicalMs(h string) (int64, bool) {
	dash := strings.IndexByte(h, '-')
	if dash <= 0 {
		return 0, false
	}
	ms, err := strconv.ParseInt(h[:dash], 16, 64)
	if err != nil {
		return 0, false
	}
	return ms, true
}

// absDuration returns the absolute value of d.
func absDuration(d int64) int64 {
	if d < 0 {
		return -d
	}
	return d
}
