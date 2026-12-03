package proxy

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestDeepLMock(t *testing.T) {
	os.Unsetenv("DEEPL_API_KEY")
	os.Unsetenv("DEEPL_ENDPOINT")
	body, _ := json.Marshal(map[string]interface{}{"text": []string{"hello"}, "target_lang": "ZH"})
	rec := httptest.NewRecorder()
	DeepLTranslate(rec, httptest.NewRequest("POST", "/api/deepl/translate", bytes.NewReader(body)))
	if rec.Code != 200 {
		t.Fatalf("got %d", rec.Code)
	}
	var resp struct {
		Translations []map[string]string `json:"translations"`
	}
	json.Unmarshal(rec.Body.Bytes(), &resp)
	if len(resp.Translations) != 1 {
		t.Fatalf("want 1 translation got %d", len(resp.Translations))
	}
}

func TestDeepLRequiresText(t *testing.T) {
	os.Unsetenv("DEEPL_API_KEY")
	rec := httptest.NewRecorder()
	DeepLTranslate(rec, httptest.NewRequest("POST", "/api/deepl/translate",
		bytes.NewReader([]byte(`{"target_lang":"ZH"}`))))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty text got %d, want 400", rec.Code)
	}
}

// TestDeepLRejectsOversizedPayload: forwarding an unbounded body would let one
// request push a whole book through the operator's API key.
func TestDeepLRejectsOversizedPayload(t *testing.T) {
	items := make([]string, maxTranslateItems+1)
	for i := range items {
		items[i] = "x"
	}
	body, _ := json.Marshal(map[string]interface{}{"text": items, "target_lang": "ZH"})
	rec := httptest.NewRecorder()
	DeepLTranslate(rec, httptest.NewRequest("POST", "/api/deepl/translate", bytes.NewReader(body)))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("too many items got %d, want 413", rec.Code)
	}
}

// TestDeepLOmitsAutoSourceLang pins the fix for a real upstream failure: DeepL
// rejects "AUTO" as source_lang, so the field must be omitted to mean detect.
func TestDeepLOmitsAutoSourceLang(t *testing.T) {
	// Capture what would be forwarded by pointing the handler at a local stub.
	var got map[string]interface{}
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"text":"你好"}]`))
	}))
	defer stub.Close()

	t.Setenv("DEEPL_API_KEY", "test-key")
	t.Setenv("DEEPL_ENDPOINT", stub.URL)
	body, _ := json.Marshal(map[string]interface{}{
		"text":        []string{"hello"},
		"source_lang": "AUTO",
		"target_lang": "ZH",
	})
	rec := httptest.NewRecorder()
	DeepLTranslate(rec, httptest.NewRequest("POST", "/api/deepl/translate", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d: %s", rec.Code, rec.Body.String())
	}
	if _, present := got["source_lang"]; present {
		t.Fatalf("AUTO source_lang was forwarded upstream: %+v", got)
	}
	// DeepL's bare array must be wrapped into {translations:[]} for the client.
	var resp struct {
		Translations []map[string]string `json:"translations"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || len(resp.Translations) != 1 {
		t.Fatalf("array response not normalised: %s", rec.Body.String())
	}
}

// TestDeepLForwardsSourceLang: a concrete source language IS forwarded, and
// upper-cased as DeepL requires.
func TestDeepLForwardsSourceLang(t *testing.T) {
	var got map[string]interface{}
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = w.Write([]byte(`{"translations":[{"text":"你好"}]}`))
	}))
	defer stub.Close()

	t.Setenv("DEEPL_API_KEY", "test-key")
	t.Setenv("DEEPL_ENDPOINT", stub.URL)
	body, _ := json.Marshal(map[string]interface{}{
		"text":        []string{"hello"},
		"source_lang": "en",
		"target_lang": "ZH",
	})
	rec := httptest.NewRecorder()
	DeepLTranslate(rec, httptest.NewRequest("POST", "/api/deepl/translate", bytes.NewReader(body)))
	if got["source_lang"] != "EN" {
		t.Fatalf("source_lang not forwarded as EN: %+v", got)
	}
}

// TestYandexReadsFormBody is the regression test for the bug that made web
// translation return empty strings: the client posts a form body, and the
// handler used to read only the query string.
func TestYandexReadsFormBody(t *testing.T) {
	texts, lang, err := readYandexInput(
		httptest.NewRequest("POST", "/api/yandex-translate?endpoint=translate",
			bytes.NewReader([]byte("text=hello&text=world&lang=ru"))))
	if err != nil {
		t.Fatal(err)
	}
	if len(texts) != 2 || texts[0] != "hello" || texts[1] != "world" {
		t.Fatalf("form text not parsed: %+v", texts)
	}
	if lang != "ru" {
		t.Fatalf("form lang not parsed: %q", lang)
	}
}

// TestYandexReadsJsonBody: some callers post JSON instead of a form.
func TestYandexReadsJsonBody(t *testing.T) {
	texts, lang, err := readYandexInput(
		httptest.NewRequest("POST", "/api/yandex-translate",
			bytes.NewReader([]byte(`{"text":["hi"],"target_lang":"de"}`))))
	if err != nil {
		t.Fatal(err)
	}
	if len(texts) != 1 || texts[0] != "hi" || lang != "de" {
		t.Fatalf("json body not parsed: texts=%+v lang=%q", texts, lang)
	}
}

// TestYandexFallsBackToQuery keeps GET callers working.
func TestYandexFallsBackToQuery(t *testing.T) {
	texts, lang, err := readYandexInput(
		httptest.NewRequest("GET", "/api/yandex-translate?text=hi&lang=fr", nil))
	if err != nil {
		t.Fatal(err)
	}
	if len(texts) != 1 || texts[0] != "hi" || lang != "fr" {
		t.Fatalf("query not parsed: texts=%+v lang=%q", texts, lang)
	}
}

func TestYandexUnknownEndpoint(t *testing.T) {
	rec := httptest.NewRecorder()
	YandexTranslate(rec, httptest.NewRequest("GET", "/api/yandex-translate", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing endpoint got %d, want 400", rec.Code)
	}
}

// TestYandexForwardsBodyAndHeaders: the body is forwarded verbatim (the client
// builds the form itself) and the browser headers the upstream insists on are
// attached. The upstream host is fixed, so this asserts the parsed request
// against a recording transport.
func TestYandexForwardsBodyAndHeaders(t *testing.T) {
	var (
		gotBody    string
		gotReferer string
		gotOrigin  string
		gotQuery   string
	)
	orig := translateClient
	translateClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		raw, _ := io.ReadAll(r.Body)
		gotBody = string(raw)
		gotReferer = r.Header.Get("Referer")
		gotOrigin = r.Header.Get("Origin")
		gotQuery = r.URL.RawQuery
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"text":["привет"]}`)),
			Request:    r,
		}, nil
	})}
	defer func() { translateClient = orig }()

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/yandex-translate?endpoint=translate&sid=abc",
		bytes.NewReader([]byte("text=hello&lang=en-ru")))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	YandexTranslate(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("got %d: %s", rec.Code, rec.Body.String())
	}
	// The body must reach the provider unchanged: the client owns the form.
	if gotBody != "text=hello&lang=en-ru" {
		t.Fatalf("body not forwarded verbatim: %q", gotBody)
	}
	if gotReferer != yandexOrigin+"/" || gotOrigin != yandexOrigin {
		t.Fatalf("browser headers missing: origin=%q referer=%q", gotOrigin, gotReferer)
	}
	// Client query params ride along, minus the discriminator.
	if strings.Contains(gotQuery, "endpoint=") || !strings.Contains(gotQuery, "sid=abc") {
		t.Fatalf("query not forwarded correctly: %q", gotQuery)
	}
}

// TestYandexRejectsOversizedBody: a body beyond the cap is refused, not
// forwarded to the provider.
func TestYandexRejectsOversizedBody(t *testing.T) {
	big := strings.Repeat("a", maxYandexBodyChars+1)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/yandex-translate?endpoint=translate",
		strings.NewReader("text="+big))
	YandexTranslate(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body got %d, want 413", rec.Code)
	}
}

func TestYandexMethodNotAllowed(t *testing.T) {
	rec := httptest.NewRecorder()
	YandexTranslate(rec, httptest.NewRequest("DELETE", "/api/yandex-translate?endpoint=translate", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("DELETE got %d, want 405", rec.Code)
	}
}

// roundTripFunc adapts a function to http.RoundTripper so a test can intercept
// an outbound call without a live server.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
