package proxy

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

// SearchRequest is the body the client posts (services/metadata/types.ts).
type SearchRequest struct {
	Title    string `json:"title"`
	ISBN     string `json:"isbn"`
	Author   string `json:"author"`
	Language string `json:"language"`
}

// MetadataResult is one candidate book.
type MetadataResult struct {
	Title       string                 `json:"title"`
	Authors     []string               `json:"authors"`
	Description string                 `json:"description,omitempty"`
	Cover       string                 `json:"cover,omitempty"`
	PublishYear int64                  `json:"publishYear,omitempty"`
	Publisher   string                 `json:"publisher,omitempty"`
	Language    string                 `json:"language,omitempty"`
	PageCount   int64                  `json:"pageCount,omitempty"`
	Identifiers map[string]interface{} `json:"identifiers,omitempty"`
	Source      string                 `json:"source,omitempty"`
}

// apiResponse is the envelope the client expects:
// {success, data, error, timestamp, responseTime}.
type apiResponse struct {
	Success      bool        `json:"success"`
	Data         interface{} `json:"data,omitempty"`
	Error        string      `json:"error,omitempty"`
	Source       string      `json:"source,omitempty"`
	Timestamp    string      `json:"timestamp"`
	ResponseTime int64       `json:"responseTime,omitempty"`
}

func writeEnvelope(w http.ResponseWriter, status int, resp apiResponse) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(resp)
}

// MetadataSearch serves the metadata lookup.
//
// The client posts a JSON SearchRequest and reads a {success,data,timestamp}
// envelope (src/libs/metadata.ts). This handler accepts both POST and GET so a
// caller can also hit it with ?q=; a GET-only route made every client lookup
// fail with 405, and a bare {results:[]} body made a successful lookup look
// like a failure because `success` was absent.
func MetadataSearch(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	var req SearchRequest
	switch r.Method {
	case http.MethodPost:
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeEnvelope(w, http.StatusBadRequest, apiResponse{
				Error:     "invalid JSON body",
				Timestamp: time.Now().UTC().Format(time.RFC3339),
			})
			return
		}
	case http.MethodGet, http.MethodHead:
		req.Title = r.URL.Query().Get("q")
		req.Title = strings.TrimSpace(req.Title)
		if req.Title == "" {
			req.Title = r.URL.Query().Get("title")
		}
		req.ISBN = r.URL.Query().Get("isbn")
	default:
		w.Header().Set("Allow", "GET, POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	if strings.TrimSpace(req.Title) == "" && strings.TrimSpace(req.ISBN) == "" {
		writeEnvelope(w, http.StatusBadRequest, apiResponse{
			Error:     "either title or isbn is required",
			Timestamp: time.Now().UTC().Format(time.RFC3339),
		})
		return
	}

	results, source, err := metadataServiceNow().search(r.Context(), req)
	if err != nil {
		// Name the provider: "unreachable" is actionable, "unavailable" is not.
		writeEnvelope(w, http.StatusBadGateway, apiResponse{
			Error:     "no metadata provider reachable (" + err.Error() + ")",
			Timestamp: time.Now().UTC().Format(time.RFC3339),
		})
		return
	}
	writeEnvelope(w, http.StatusOK, apiResponse{
		Success:      true,
		Data:         results,
		Source:       source,
		Timestamp:    time.Now().UTC().Format(time.RFC3339),
		ResponseTime: time.Since(started).Milliseconds(),
	})
}

func firstOrEmpty(v []string) string {
	if len(v) == 0 {
		return ""
	}
	return v[0]
}
