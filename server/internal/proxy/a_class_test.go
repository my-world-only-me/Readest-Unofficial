package proxy

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestAIEmbedUnconfiguredIsExplicit: same rule as /api/ai/chat — no provider is a
// clear 503, not an empty answer that looks like a model failure.
func TestAIEmbedUnconfiguredIsExplicit(t *testing.T) {
	withServices(t, ServiceConfig{})
	rec := httptest.NewRecorder()
	AIEmbed(rec, httptest.NewRequest("POST", "/api/ai/embed",
		strings.NewReader(`{"texts":["hello"]}`)))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("got %d, want 503", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "not configured") {
		t.Fatalf("the reason is missing: %s", rec.Body.String())
	}
}

// TestAIEmbedReturnsBothShapes: the client reads `embedding` when it sent one
// text and `embeddings` otherwise, so both keys are returned for a single value.
func TestAIEmbedReturnsBothShapes(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/embedding") && !strings.HasSuffix(r.URL.Path, "/embeddings") {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		var body struct {
			Model string   `json:"model"`
			Input []string `json:"input"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		if len(body.Input) != 1 || body.Input[0] != "hello" {
			t.Errorf("input was %v", body.Input)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"embedding":[0.1,0.2],"index":0}]}`))
	}))
	defer upstream.Close()

	withServices(t, ServiceConfig{AIBaseURL: upstream.URL})
	rec := httptest.NewRecorder()
	AIEmbed(rec, httptest.NewRequest("POST", "/api/ai/embed",
		strings.NewReader(`{"texts":["hello"],"single":true}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d: %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Embedding  []float64   `json:"embedding"`
		Embeddings [][]float64 `json:"embeddings"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Embedding) != 2 {
		t.Fatalf("`embedding` missing for a single text: %s", rec.Body.String())
	}
	if len(out.Embeddings) != 1 {
		t.Fatalf("`embeddings` missing: %s", rec.Body.String())
	}
}

// TestAIEmbedRejectsEmptyTexts
func TestAIEmbedRejectsEmptyTexts(t *testing.T) {
	withServices(t, ServiceConfig{AIBaseURL: "https://example.com"})
	rec := httptest.NewRecorder()
	AIEmbed(rec, httptest.NewRequest("POST", "/api/ai/embed", strings.NewReader(`{"texts":[]}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("got %d, want 400", rec.Code)
	}
}

// TestAIEmbedEndpointNormalisation: operators paste the base URL in several forms.
func TestAIEmbedEndpointNormalisation(t *testing.T) {
	cases := map[string]string{
		"https://api.openai.com":               "https://api.openai.com/v1/embeddings",
		"https://api.openai.com/v1":            "https://api.openai.com/v1/embeddings",
		"https://api.openai.com/v1/embeddings": "https://api.openai.com/v1/embeddings",
	}
	for in, want := range cases {
		if got := embedEndpoint(in); got != want {
			t.Fatalf("embedEndpoint(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestFetchURLBlocksSSRF: the route fetches a caller-supplied URL, so it must
// reuse the same guard as the OPDS proxy.
func TestFetchURLBlocksSSRF(t *testing.T) {
	h := NewFetchURL(nil)
	for _, target := range []string{
		"http://127.0.0.1/", "http://169.254.169.254/latest/meta-data/", "http://10.0.0.1/",
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET",
			"/api/send/fetch-url?url="+urlQueryEscape(target), nil))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s got %d, want 403", target, rec.Code)
		}
	}
}

// TestFetchURLRequiresURL
func TestFetchURLRequiresURL(t *testing.T) {
	h := NewFetchURL(nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/send/fetch-url", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("got %d, want 400", rec.Code)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/send/fetch-url?url=notaurl", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad url got %d, want 400", rec.Code)
	}
}

// TestReservedBillingIsGatedNotMissing: both routes exist but report "disabled"
// until a token is configured, matching the upstream gate shape.
func TestReservedBillingIsGatedNotMissing(t *testing.T) {
	t.Setenv(StripeCheckTokenEnv, "")
	t.Setenv(GiftReconcileTokenEnv, "")

	rec := httptest.NewRecorder()
	StripeCheck(rec, httptest.NewRequest("POST", "/api/stripe/check", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("stripe/check got %d, want 503", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "disabled") {
		t.Fatalf("stripe/check should say it is disabled: %s", rec.Body.String())
	}

	rec = httptest.NewRecorder()
	GiftReconcile(rec, httptest.NewRequest("POST", "/api/gift/reconcile", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("gift/reconcile got %d, want 503", rec.Code)
	}
}

// TestGiftReconcileRejectsBadToken: with a token configured, a wrong header is 401.
func TestGiftReconcileRejectsBadToken(t *testing.T) {
	t.Setenv(GiftReconcileTokenEnv, "secret-token")
	req := httptest.NewRequest("POST", "/api/gift/reconcile", nil)
	req.Header.Set("x-gift-token", "wrong")
	rec := httptest.NewRecorder()
	GiftReconcile(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("got %d, want 401", rec.Code)
	}

	req2 := httptest.NewRequest("POST", "/api/gift/reconcile", nil)
	req2.Header.Set("x-gift-token", "secret-token")
	rec2 := httptest.NewRecorder()
	GiftReconcile(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("correct token got %d: %s", rec2.Code, rec2.Body.String())
	}
}
