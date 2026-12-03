package proxy

import (
	"encoding/json"
	"log/slog"
	"net/http"
)

// writeJSON writes a 200 response with a JSON body.
func writeJSON(w http.ResponseWriter, v interface{}) {
	writeJSONStatus(w, http.StatusOK, v)
}

// writeJSONStatus writes a JSON response with an explicit status code, so the
// Content-Type is always application/json.
func writeJSONStatus(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeAPIError writes the documented error envelope.
func writeAPIError(w http.ResponseWriter, status int, code, message string) {
	writeJSONStatus(w, status, map[string]string{"error": message, "code": code})
}

// writeError reports an internal failure without leaking the underlying error
// text (upstream URLs, driver messages, file paths) to the client.
func writeError(w http.ResponseWriter, err error) {
	slog.Error("proxy request failed", "error", err)
	writeAPIError(w, http.StatusInternalServerError, "SERVER", "internal server error")
}
