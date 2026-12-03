package proxy

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Azure Translator.
//
// The client posts the same shape it sends to DeepL/Yandex. Azure needs a key and
// a region, both of which only the operator can supply, so an unconfigured server
// answers with a reason instead of an empty translation.

// azureTranslateRequest is the body the client sends.
type azureTranslateRequest struct {
	Text       string `json:"text"`
	TargetLang string `json:"target_lang"`
	SourceLang string `json:"source_lang"`
}

// AzureTranslate serves POST /api/azure-translate.
func AzureTranslate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if strings.TrimSpace(services.AzureKey) == "" {
		writeServiceError(w, &notConfiguredError{"Azure translation"})
		return
	}
	var body azureTranslateRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		writeAPIError(w, http.StatusBadRequest, "VALIDATION", "invalid JSON body")
		return
	}
	if strings.TrimSpace(body.Text) == "" {
		writeAPIError(w, http.StatusBadRequest, "VALIDATION", "text is required")
		return
	}
	// Charge the daily allowance: Azure bills per character, so an uncounted
	// endpoint is an open invitation.
	if ok, used, limit := chargeTranslation(r.Context(), r, int64(len([]rune(body.Text)))); !ok {
		writeQuotaExceeded(w, used, limit)
		return
	}
	target := strings.TrimSpace(body.TargetLang)
	if target == "" {
		writeAPIError(w, http.StatusBadRequest, "VALIDATION", "target_lang is required")
		return
	}

	q := url.Values{}
	q.Set("api-version", "3.0")
	q.Set("to", target)
	if s := strings.TrimSpace(body.SourceLang); s != "" && s != "auto" {
		q.Set("from", s)
	}
	payload, _ := json.Marshal([]map[string]string{{"Text": body.Text}})

	ctx, cancel := contextWithTimeout(r, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		"https://api.cognitive.microsofttranslator.com/translate?"+q.Encode(),
		strings.NewReader(string(payload)))
	if err != nil {
		writeServiceError(w, err)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Ocp-Apim-Subscription-Key", services.AzureKey)
	// The region header is required for multi-region resources and harmless for
	// single-region ones, so it is always sent when known.
	if region := strings.TrimSpace(services.AzureRegion); region != "" {
		req.Header.Set("Ocp-Apim-Subscription-Region", region)
	}

	resp, err := serviceClient.Do(req)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		writeAPIError(w, http.StatusBadGateway, "SERVER",
			"Azure rejected the request ("+http.StatusText(resp.StatusCode)+")")
		return
	}
	var doc []struct {
		Translations []struct {
			Text string `json:"text"`
			To   string `json:"to"`
		} `json:"translations"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&doc); err != nil {
		writeAPIError(w, http.StatusBadGateway, "SERVER", "Azure returned an unreadable response")
		return
	}
	var translated string
	if len(doc) > 0 && len(doc[0].Translations) > 0 {
		translated = doc[0].Translations[0].Text
	}
	writeJSON(w, map[string]interface{}{
		"translated_text": translated,
		"target_lang":     target,
	})
}

// TTSNotConfigured answers the Readest Voice routes.
//
// Voice synthesis runs on a GPU worker that this deployment does not host. The
// routes are registered anyway so the voice picker can grey the premium voices
// out with a reason, rather than failing the whole voice list.
func TTSNotConfigured(w http.ResponseWriter, r *http.Request) {
	writeServiceError(w, &notConfiguredError{"Readest Voice"})
}
