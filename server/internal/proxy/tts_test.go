package proxy

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestEdgeTTSHandlerShape(t *testing.T) {
	// GET voices: network-dependent; just ensure it returns without panic.
	rec := httptest.NewRecorder()
	EdgeTTS(rec, httptest.NewRequest("GET", "/api/tts/edge", nil))
	// 200 (voices) or 502 (network blocked) are both acceptable.
	if rec.Code != http.StatusOK && rec.Code != http.StatusBadGateway {
		t.Fatalf("unexpected code %d", rec.Code)
	}
}

// TestEdgeTTSPostShape: the handler accepts the CURRENT client's field names
// ({input, voice, speed}). The old {text, voice, rate} contract meant a real
// client request failed validation.
func TestEdgeTTSPostShape(t *testing.T) {
	body, _ := json.Marshal(map[string]interface{}{
		"input": "hello",
		"voice": "en-US-AriaNeural",
		"speed": 1.0,
	})
	rec := httptest.NewRecorder()
	EdgeTTS(rec, httptest.NewRequest("POST", "/api/tts/edge", bytes.NewReader(body)))
	// 200 (audio) or 502 (network blocked) acceptable.
	if rec.Code != http.StatusOK && rec.Code != http.StatusBadGateway {
		t.Fatalf("unexpected code %d: %s", rec.Code, rec.Body.String())
	}
}

// TestEdgeTTSPostLegacyShape: the pre-alignment {text,...} body still works, so
// an older build does not break against a newer server.
func TestEdgeTTSPostLegacyShape(t *testing.T) {
	body, _ := json.Marshal(map[string]interface{}{
		"text":  "hello",
		"voice": "en-US-AriaNeural",
	})
	rec := httptest.NewRecorder()
	EdgeTTS(rec, httptest.NewRequest("POST", "/api/tts/edge", bytes.NewReader(body)))
	if rec.Code != http.StatusOK && rec.Code != http.StatusBadGateway {
		t.Fatalf("legacy shape got %d: %s", rec.Code, rec.Body.String())
	}
}

// TestEdgeTTSPostRequiresInput: a request with neither input nor ssml is a
// client bug and must be reported, not sent upstream as empty text.
func TestEdgeTTSPostRequiresInput(t *testing.T) {
	rec := httptest.NewRecorder()
	EdgeTTS(rec, httptest.NewRequest("POST", "/api/tts/edge",
		bytes.NewReader([]byte(`{"voice":"en-US-AriaNeural"}`))))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing input got %d, want 400: %s", rec.Code, rec.Body.String())
	}
}

func TestEdgeTTSMethodNotAllowed(t *testing.T) {
	rec := httptest.NewRecorder()
	EdgeTTS(rec, httptest.NewRequest("DELETE", "/api/tts/edge", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("DELETE got %d, want 405", rec.Code)
	}
}

// TestMapSpeedToRate pins the two-segment mapping the official route uses:
// speed 0.25→0.5, 1.0→1.0, 4.0→2.0, clamped outside.
func TestMapSpeedToRate(t *testing.T) {
	cases := []struct {
		speed float64
		want  float64
	}{
		{0.25, 0.5},
		{1.0, 1.0},
		{4.0, 2.0},
		{0.0, 0.5}, // clamped up
		{99, 2.0},  // clamped down
	}
	for _, c := range cases {
		if got := mapSpeedToRate(c.speed); got < c.want-1e-9 || got > c.want+1e-9 {
			t.Fatalf("mapSpeedToRate(%v) = %v, want %v", c.speed, got, c.want)
		}
	}
}

func TestLangFromVoice(t *testing.T) {
	cases := map[string]string{
		"en-US-AriaNeural":  "en-US",
		"zh-CN-YunxiNeural": "zh-CN",
		"weird":             "en-US",
	}
	for voice, want := range cases {
		if got := langFromVoice(voice); got != want {
			t.Fatalf("langFromVoice(%q) = %q, want %q", voice, got, want)
		}
	}
}
