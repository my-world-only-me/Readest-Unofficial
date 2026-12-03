package proxy

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// translateClient bounds upstream translation calls. Using http.DefaultClient
// (no timeout) let one stalled provider pin a server goroutine forever.
var translateClient = &http.Client{Timeout: 20 * time.Second}

// maxTranslateItems / maxTranslateChars mirror the official route's caps: an
// unbounded request could forward a whole book to the provider.
const (
	maxTranslateItems = 100
	maxTranslateChars = 50000
)

// DeepLTranslate proxies DeepL.
//
// When DEEPL_API_KEY is unset the handler returns a harmless echo, so a
// deployment without a key still works end to end (translation is a no-op
// rather than an error).
func DeepLTranslate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Text       []string `json:"text"`
		SourceLang string   `json:"source_lang"`
		TargetLang string   `json:"target_lang"`
		UseCache   bool     `json:"use_cache"`
		Splitting  string   `json:"splitting"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeAPIError(w, http.StatusBadRequest, "VALIDATION", "invalid JSON body")
		return
	}
	if len(body.Text) == 0 {
		writeAPIError(w, http.StatusBadRequest, "VALIDATION", "text is required")
		return
	}
	if len(body.Text) > maxTranslateItems {
		writeAPIError(w, http.StatusRequestEntityTooLarge, "VALIDATION", "too many text items")
		return
	}
	total := 0
	for _, t := range body.Text {
		total += len(t)
	}
	if total > maxTranslateChars {
		writeAPIError(w, http.StatusRequestEntityTooLarge, "VALIDATION", "text is too long")
		return
	}
	// Charge the account's daily allowance before spending provider quota. The
	// client counts characters locally in localStorage, which a user can clear;
	// this is the half that cannot be bypassed.
	//
	// Measured from the DECODED body, not from r.Body: the decoder above has
	// already consumed the stream, so re-reading it would charge 0.
	var charged int64
	for _, t := range body.Text {
		charged += int64(len([]rune(t)))
	}
	if ok, used, limit := chargeTranslation(r.Context(), r, charged); !ok {
		writeQuotaExceeded(w, used, limit)
		return
	}

	key := os.Getenv("DEEPL_API_KEY")
	endpoint := os.Getenv("DEEPL_ENDPOINT")
	if key == "" || endpoint == "" {
		// Mock: echo the input so the client's translation pipeline still runs.
		translations := make([]map[string]string, 0, len(body.Text))
		for _, t := range body.Text {
			translations = append(translations, map[string]string{"text": t})
		}
		writeJSON(w, map[string]interface{}{"translations": translations})
		return
	}

	payload := map[string]interface{}{
		"text":        body.Text,
		"target_lang": body.TargetLang,
	}
	// DeepL rejects "AUTO" as a source language; the field must be omitted
	// entirely to mean "detect". Forwarding it made every auto-detect request
	// fail upstream.
	if src := strings.TrimSpace(body.SourceLang); src != "" && !strings.EqualFold(src, "auto") {
		payload["source_lang"] = strings.ToUpper(src)
	}
	if body.Splitting != "" {
		payload["splitting"] = body.Splitting
	}
	raw, _ := json.Marshal(payload)

	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "SERVER", "could not build the upstream request")
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "DeepL-Auth-Key "+key)

	resp, err := translateClient.Do(req)
	if err != nil {
		writeAPIError(w, http.StatusBadGateway, "SERVER", "translation provider unavailable")
		return
	}
	defer resp.Body.Close()
	// DeepL's v2 API returns a bare array; the client expects {translations:[]}.
	// Normalise both shapes so the client's parser has one contract.
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		writeAPIError(w, http.StatusBadGateway, "SERVER", "could not read the provider response")
		return
	}
	if resp.StatusCode >= 400 {
		writeAPIError(w, http.StatusBadGateway, "SERVER", "translation provider rejected the request")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	var asArray []map[string]interface{}
	if err := json.Unmarshal(data, &asArray); err == nil {
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"translations": asArray})
		return
	}
	_, _ = w.Write(data)
}

// Yandex upstream endpoints, mirroring services/translators/providers/
// yandexShared.ts. Only these two fixed URLs are ever fetched, so there is no
// SSRF surface: the caller cannot name a URL, only "session" or "translate".
const (
	yandexOrigin       = "https://translate.yandex.ru"
	yandexSessionURL   = yandexOrigin + "/props/api/v1.0/sessions"
	yandexTranslateURL = "https://translate.yandex.net/api/v1/tr.json/translate"

	yandexUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 " +
		"(KHTML, like Gecko) Chrome/148.0.0.0 YaBrowser/26.6.0.0 Safari/537.36"

	// maxYandexBodyChars bounds the forwarded body. The provider chunks texts at
	// 600 chars, so anything far beyond this is abuse rather than a real request.
	maxYandexBodyChars = 100_000
)

// YandexTranslate proxies the Yandex Translate web API.
//
// The session endpoint validates a translate.yandex.ru Referer, which a browser
// cannot send cross-origin; that is the entire reason this proxy exists. The
// request body is forwarded VERBATIM as application/x-www-form-urlencoded, and
// the upstream status/content-type are passed through — exactly what the
// official route does. Rebuilding the form server-side (the previous approach)
// both dropped the client's own parameters and pointed at a retired endpoint.
func YandexTranslate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodGet {
		w.Header().Set("Allow", "POST, GET")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	endpoint := r.URL.Query().Get("endpoint")
	var upstream string
	switch endpoint {
	case "session":
		upstream = yandexSessionURL
	case "translate":
		upstream = yandexTranslateURL
	default:
		writeAPIError(w, http.StatusBadRequest, "VALIDATION", "unknown endpoint")
		return
	}

	// The client's own query parameters ride along, minus the discriminator —
	// the session endpoint keys off a `sid` passed this way.
	target, err := url.Parse(upstream)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "SERVER", "could not build the upstream request")
		return
	}
	q := target.Query()
	for key, values := range r.URL.Query() {
		if key == "endpoint" {
			continue
		}
		for _, v := range values {
			q.Add(key, v)
		}
	}
	target.RawQuery = q.Encode()

	var body []byte
	if r.Method == http.MethodPost {
		body, err = io.ReadAll(io.LimitReader(r.Body, maxYandexBodyChars+1))
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "VALIDATION", "could not read the request body")
			return
		}
		if len(body) > maxYandexBodyChars {
			writeAPIError(w, http.StatusRequestEntityTooLarge, "VALIDATION", "request body too large")
			return
		}
	}

	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, target.String(), bytes.NewReader(body))
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "SERVER", "could not build the upstream request")
		return
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", yandexUserAgent)
	req.Header.Set("Origin", yandexOrigin)
	req.Header.Set("Referer", yandexOrigin+"/")

	resp, err := translateClient.Do(req)
	if err != nil {
		writeAPIError(w, http.StatusBadGateway, "SERVER", "translation provider unavailable")
		return
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		writeAPIError(w, http.StatusBadGateway, "SERVER", "could not read the provider response")
		return
	}
	ct := resp.Header.Get("Content-Type")
	if ct == "" {
		ct = "application/json"
	}
	w.Header().Set("Content-Type", ct)
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(data)
}

// readYandexInput parses text/lang out of a client request. Retained as a
// small, tested helper: it documents the body shapes the client has used and is
// what a caller reaches for when it needs the translated text rather than a raw
// proxied response.
func readYandexInput(r *http.Request) ([]string, string, error) {
	if r.Method == http.MethodPost {
		body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			return nil, "", err
		}
		if len(bytes.TrimSpace(body)) > 0 {
			if values, err := url.ParseQuery(string(body)); err == nil {
				texts := values["text"]
				lang := values.Get("lang")
				if lang == "" {
					lang = values.Get("target_lang")
				}
				if len(texts) > 0 {
					return texts, lang, nil
				}
			}
			var payload struct {
				Text       []string `json:"text"`
				Lang       string   `json:"lang"`
				TargetLang string   `json:"target_lang"`
			}
			if json.Unmarshal(body, &payload) == nil && len(payload.Text) > 0 {
				lang := payload.Lang
				if lang == "" {
					lang = payload.TargetLang
				}
				return payload.Text, lang, nil
			}
		}
	}
	q := r.URL.Query()
	lang := q.Get("lang")
	if lang == "" {
		lang = q.Get("target_lang")
	}
	return q["text"], lang, nil
}

// basicAuthHeader builds a Basic auth header for upstream providers that want
// one. Kept here so both proxies share a single implementation.
func basicAuthHeader(user, pass string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
}

var _ = fmt.Sprintf
