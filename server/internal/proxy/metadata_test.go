package proxy

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// envelope is the {success,data,error,timestamp} shape the client parses.
type envelope struct {
	Success   bool            `json:"success"`
	Data      json.RawMessage `json:"data"`
	Error     string          `json:"error"`
	Timestamp string          `json:"timestamp"`
}

func TestMetadataSearchRequiresQuery(t *testing.T) {
	// An empty search must be rejected by the server, not forwarded upstream.
	rec := httptest.NewRecorder()
	MetadataSearch(rec, httptest.NewRequest("POST", "/api/metadata/search",
		bytes.NewReader([]byte(`{}`))))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty search got %d, want 400", rec.Code)
	}
	var env envelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("error body is not JSON: %s", rec.Body.String())
	}
	if env.Success {
		t.Fatal("error response must not report success")
	}
}

func TestMetadataSearchRejectsBadJSON(t *testing.T) {
	rec := httptest.NewRecorder()
	MetadataSearch(rec, httptest.NewRequest("POST", "/api/metadata/search",
		bytes.NewReader([]byte(`{not json`))))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad JSON got %d, want 400", rec.Code)
	}
}

func TestMetadataSearchMethodNotAllowed(t *testing.T) {
	rec := httptest.NewRecorder()
	MetadataSearch(rec, httptest.NewRequest("PUT", "/api/metadata/search", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("PUT got %d, want 405", rec.Code)
	}
}

// TestMetadataSearchShape: the route accepts the client's POST and answers with
// the documented envelope. The provider call needs the network, so an upstream
// failure (502) is an acceptable outcome here — what must hold is the SHAPE,
// which is what broke every client lookup when the route was GET-only and
// returned a bare {results:[]}.
func TestMetadataSearchShape(t *testing.T) {
	body, _ := json.Marshal(map[string]string{"title": "Dune", "author": "Herbert"})
	rec := httptest.NewRecorder()
	MetadataSearch(rec, httptest.NewRequest("POST", "/api/metadata/search", bytes.NewReader(body)))
	if rec.Code != http.StatusOK && rec.Code != http.StatusBadGateway {
		t.Fatalf("unexpected code %d: %s", rec.Code, rec.Body.String())
	}
	var env envelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("response is not the expected envelope: %s", rec.Body.String())
	}
	if env.Timestamp == "" {
		t.Fatalf("envelope is missing its timestamp: %s", rec.Body.String())
	}
	if rec.Code == http.StatusOK {
		if !env.Success {
			t.Fatalf("200 without success=true: %s", rec.Body.String())
		}
		var results []MetadataResult
		if err := json.Unmarshal(env.Data, &results); err != nil {
			t.Fatalf("data is not a result list: %s", string(env.Data))
		}
	}
}

// TestMetadataSearchGetCompat: ?q= still works, so a plain link or the Calibre
// plugin can search without crafting a JSON body.
func TestMetadataSearchGetCompat(t *testing.T) {
	rec := httptest.NewRecorder()
	MetadataSearch(rec, httptest.NewRequest("GET", "/api/metadata/search?q=Dune", nil))
	if rec.Code != http.StatusOK && rec.Code != http.StatusBadGateway {
		t.Fatalf("GET got %d: %s", rec.Code, rec.Body.String())
	}
}
