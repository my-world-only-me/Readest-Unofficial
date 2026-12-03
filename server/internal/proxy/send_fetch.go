package proxy

import (
	"io"
	"net/http"
	"net/url"
	"strings"
)

// FetchURL serves GET /api/send/fetch-url?url=...
//
// The client uses it to pull a remote article's HTML for client-side extraction
// (utils/network.ts names it alongside /api/opds/proxy and /api/kosync as the
// three routes that fetch a caller-supplied URL). Because it is the same SSRF
// surface, it reuses the guard and the hop-by-hop re-check from outbound.go
// rather than growing a second implementation.
const fetchURLMaxBytes = 5 << 20 // matches the client's MAX_HTML_BYTES

// FetchURL is the handler.
type FetchURL struct {
	Policy *outboundPolicy
}

// NewFetchURL builds the handler.
func NewFetchURL(allowHosts []string) *FetchURL {
	return &FetchURL{Policy: &outboundPolicy{allowHosts: allowHosts}}
}

func (h *FetchURL) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	target := r.URL.Query().Get("url")
	if target == "" {
		writeAPIError(w, http.StatusBadRequest, "VALIDATION", "missing url")
		return
	}
	parsed, err := url.Parse(target)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		writeAPIError(w, http.StatusBadRequest, "VALIDATION", "invalid URL")
		return
	}

	headers := make(http.Header)
	// Identify this server rather than forwarding the caller's agent, so a site
	// owner can tell who fetched the page.
	headers.Set("User-Agent", "ReadestBot/1.0 (+self-hosted)")

	resp, err := h.Policy.fetchOutbound(r, http.MethodGet, target, nil, headers)
	if err != nil {
		writeProxyError(w, err)
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		writeAPIError(w, http.StatusBadGateway, "SERVER", "the page could not be fetched")
		return
	}
	// Only HTML is useful to the extractor; a PDF or image here means the caller
	// pasted the wrong link, and returning bytes would just fail downstream.
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if ct != "" && !strings.Contains(ct, "text/html") && !strings.Contains(ct, "application/xhtml") {
		writeAPIError(w, http.StatusUnsupportedMediaType, "VALIDATION",
			"URL did not return an HTML page")
		return
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, fetchURLMaxBytes+1))
	if err != nil {
		writeAPIError(w, http.StatusBadGateway, "SERVER", "could not read the page")
		return
	}
	if len(data) > fetchURLMaxBytes {
		writeAPIError(w, http.StatusRequestEntityTooLarge, "VALIDATION", "page is too large")
		return
	}

	final := target
	if resp.Request != nil && resp.Request.URL != nil {
		final = resp.Request.URL.String()
	}
	// The client reads {html, finalUrl}; finalUrl is where redirects landed, which
	// it uses to resolve relative links.
	writeJSON(w, map[string]interface{}{
		"html":     string(data),
		"finalUrl": final,
	})
}
