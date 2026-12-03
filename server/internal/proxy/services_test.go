package proxy

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// withServices installs a config for one test and restores the previous one.
func withServices(t *testing.T, c ServiceConfig) {
	t.Helper()
	prev := services
	if c.RequestTimeout == 0 {
		c.RequestTimeout = 5 * time.Second
	}
	services = c
	t.Cleanup(func() { services = prev })
}

// TestAIChatUnconfiguredIsExplicit: an operator with no key must be told, not
// handed an empty answer that looks like a model failure.
func TestAIChatUnconfiguredIsExplicit(t *testing.T) {
	withServices(t, ServiceConfig{})
	rec := httptest.NewRecorder()
	AIChat(rec, httptest.NewRequest("POST", "/api/ai/chat",
		strings.NewReader(`{"messages":[{"role":"user","content":"hi"}]}`)))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("got %d, want 503", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "not configured") {
		t.Fatalf("the reason is missing: %s", rec.Body.String())
	}
}

// TestAIChatStreamsProviderText: the adapters read the body as a token stream, so
// the SSE framing must be unwrapped here rather than in the client.
func TestAIChatStreamsProviderText(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer server-key" {
			t.Errorf("auth header = %q", got)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"Hello\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\" world\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer upstream.Close()

	withServices(t, ServiceConfig{AIBaseURL: upstream.URL, AIAPIKey: "server-key"})
	rec := httptest.NewRecorder()
	AIChat(rec, httptest.NewRequest("POST", "/api/ai/chat",
		strings.NewReader(`{"messages":[{"role":"user","content":"hi"}]}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Body.String(); got != "Hello world" {
		t.Fatalf("stream = %q, want %q", got, "Hello world")
	}
}

// TestAIChatCallerKeyWins: one deployment may serve several people who each hold
// their own key, so a request-supplied key must override the server's.
func TestAIChatCallerKeyWins(t *testing.T) {
	var seen string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Get("Authorization")
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer upstream.Close()

	withServices(t, ServiceConfig{AIBaseURL: upstream.URL, AIAPIKey: "server-key"})
	rec := httptest.NewRecorder()
	AIChat(rec, httptest.NewRequest("POST", "/api/ai/chat",
		strings.NewReader(`{"messages":[{"role":"user","content":"hi"}],"apiKey":"caller-key"}`)))
	if seen != "Bearer caller-key" {
		t.Fatalf("used %q, want the caller's key", seen)
	}
}

// TestAIChatSystemPromptBecomesLeadingMessage: that is what every
// OpenAI-compatible endpoint expects.
func TestAIChatSystemPromptBecomesLeadingMessage(t *testing.T) {
	var body string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := make([]byte, 4096)
		n, _ := r.Body.Read(buf)
		body = string(buf[:n])
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer upstream.Close()

	withServices(t, ServiceConfig{AIBaseURL: upstream.URL})
	rec := httptest.NewRecorder()
	AIChat(rec, httptest.NewRequest("POST", "/api/ai/chat",
		strings.NewReader(`{"messages":[{"role":"user","content":"hi"}],"system":"be brief"}`)))
	if !strings.Contains(body, `"role":"system"`) || !strings.Contains(body, "be brief") {
		t.Fatalf("system prompt missing from the upstream body: %s", body)
	}
	if !strings.Contains(body, `"stream":true`) {
		t.Fatalf("streaming not requested: %s", body)
	}
}

// TestAIChatRejectsEmptyMessages
func TestAIChatRejectsEmptyMessages(t *testing.T) {
	withServices(t, ServiceConfig{AIBaseURL: "https://example.com"})
	rec := httptest.NewRecorder()
	AIChat(rec, httptest.NewRequest("POST", "/api/ai/chat", strings.NewReader(`{"messages":[]}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("got %d, want 400", rec.Code)
	}
}

// TestAIEndpointNormalisation: operators paste the base URL in several forms, and
// all of them must work.
func TestAIEndpointNormalisation(t *testing.T) {
	cases := map[string]string{
		"https://api.openai.com":                     "https://api.openai.com/v1/chat/completions",
		"https://api.openai.com/":                    "https://api.openai.com/v1/chat/completions",
		"https://api.openai.com/v1":                  "https://api.openai.com/v1/chat/completions",
		"https://api.openai.com/v1/chat/completions": "https://api.openai.com/v1/chat/completions",
		"http://localhost:8000/v1":                   "http://localhost:8000/v1/chat/completions",
	}
	for in, want := range cases {
		if got := aiEndpoint(in); got != want {
			t.Fatalf("aiEndpoint(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestAzureTranslateUnconfigured
func TestAzureTranslateUnconfigured(t *testing.T) {
	withServices(t, ServiceConfig{})
	rec := httptest.NewRecorder()
	AzureTranslate(rec, httptest.NewRequest("POST", "/api/azure-translate",
		strings.NewReader(`{"text":"hi","target_lang":"zh"}`)))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("got %d, want 503", rec.Code)
	}
}

// TestAzureTranslateValidation
func TestAzureTranslateValidation(t *testing.T) {
	withServices(t, ServiceConfig{AzureKey: "k"})
	for _, body := range []string{`{"text":"","target_lang":"zh"}`, `{"text":"hi"}`} {
		rec := httptest.NewRecorder()
		AzureTranslate(rec, httptest.NewRequest("POST", "/api/azure-translate", strings.NewReader(body)))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("body %s got %d, want 400", body, rec.Code)
		}
	}
}

// TestTTSReportsUnavailable: the voice picker must be able to grey premium voices
// out with a reason instead of failing the whole list.
func TestTTSReportsUnavailable(t *testing.T) {
	rec := httptest.NewRecorder()
	TTSNotConfigured(rec, httptest.NewRequest("POST", "/api/tts/readest/stream", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("got %d, want 503", rec.Code)
	}
	if !strings.Contains(strings.ToLower(rec.Body.String()), "not configured") {
		t.Fatalf("no reason given: %s", rec.Body.String())
	}
}
