package proxy

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// OPDSProxy serves GET /api/opds/proxy?url=...
//
// OPDS catalogues are plain XML feeds that live on arbitrary hosts, often with
// Basic auth the browser cannot attach cross-origin. The proxy fetches them
// server-side; the SSRF guard is in outbound.go.
type OPDSProxy struct {
	Policy *outboundPolicy
}

// NewOPDSProxy builds the handler. allowHosts are hosts the operator explicitly
// permits even when they resolve to a private address.
func NewOPDSProxy(allowHosts []string) *OPDSProxy {
	return &OPDSProxy{Policy: &outboundPolicy{allowHosts: allowHosts}}
}

func (h *OPDSProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
	default:
		w.Header().Set("Allow", "GET, HEAD, OPTIONS")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	target := r.URL.Query().Get("url")
	if target == "" {
		writeAPIError(w, http.StatusBadRequest, "VALIDATION", "missing url")
		return
	}

	headers := make(http.Header)
	// Only the headers a catalogue needs are forwarded. Copying everything would
	// hand an attacker this server's own credentials on a redirect.
	for _, name := range []string{"Accept", "Accept-Language", "Authorization", "User-Agent"} {
		if v := r.Header.Get(name); v != "" {
			headers.Set(name, v)
		}
	}
	if headers.Get("Accept") == "" {
		headers.Set("Accept", "application/atom+xml, application/xml, text/xml, */*")
	}

	resp, err := h.Policy.fetchOutbound(r, r.Method, target, nil, headers)
	if err != nil {
		writeProxyError(w, err)
		return
	}
	defer resp.Body.Close()

	ct := resp.Header.Get("Content-Type")
	if ct == "" {
		ct = "application/atom+xml; charset=utf-8"
	}
	w.Header().Set("Content-Type", ct)
	if cl := resp.Header.Get("Content-Length"); cl != "" {
		w.Header().Set("Content-Length", cl)
	}
	w.WriteHeader(resp.StatusCode)
	// Capped: a hostile feed must not be able to stream unbounded data through
	// this server.
	_, _ = io.Copy(w, io.LimitReader(resp.Body, proxyMaxBodyBytes))
}

// KoSyncProxyPayload is the body the client posts to /api/kosync.
//
// The client cannot call a KOSync server directly from a browser (CORS, and the
// auth scheme), so it serialises the whole call and this server replays it. See
// services/sync/KOSyncClient.ts.
type KoSyncProxyPayload struct {
	ServerURL string            `json:"serverUrl"`
	Endpoint  string            `json:"endpoint"`
	Method    string            `json:"method"`
	Headers   map[string]string `json:"headers"`
	Body      json.RawMessage   `json:"body"`
}

// KoSyncProxy serves POST /api/kosync.
func (h *OPDSProxy) KoSyncProxy(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var payload KoSyncProxyPayload
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&payload); err != nil {
		writeAPIError(w, http.StatusBadRequest, "VALIDATION", "invalid JSON body")
		return
	}
	if payload.ServerURL == "" || payload.Endpoint == "" {
		writeAPIError(w, http.StatusBadRequest, "VALIDATION", "serverUrl and endpoint are required")
		return
	}
	// The endpoint is a path on the user's own server; anything that could
	// escape it (a scheme, a host) would turn this into an open proxy.
	endpoint := payload.Endpoint
	if strings.Contains(endpoint, "://") || strings.HasPrefix(endpoint, "//") {
		writeAPIError(w, http.StatusBadRequest, "VALIDATION", "invalid endpoint")
		return
	}
	if !strings.HasPrefix(endpoint, "/") {
		endpoint = "/" + endpoint
	}
	base, err := url.Parse(payload.ServerURL)
	if err != nil || base.Host == "" {
		writeAPIError(w, http.StatusBadRequest, "VALIDATION", "invalid serverUrl")
		return
	}
	base.Path = strings.TrimRight(base.Path, "/") + endpoint
	base.RawQuery = ""
	target := base.String()

	method := strings.ToUpper(payload.Method)
	switch method {
	case http.MethodGet, http.MethodPut, http.MethodPost, http.MethodDelete:
	case "":
		method = http.MethodGet
	default:
		writeAPIError(w, http.StatusBadRequest, "VALIDATION", "unsupported method")
		return
	}

	var body io.Reader
	if len(payload.Body) > 0 && method != http.MethodGet {
		body = bytes.NewReader(payload.Body)
	}
	headers := make(http.Header)
	for k, v := range payload.Headers {
		// The KOSync server sees the caller's KOSync credentials, not this
		// server's: only the headers the protocol defines are forwarded.
		switch http.CanonicalHeaderKey(k) {
		case "Authorization", "X-Auth-User", "X-Auth-Key", "Content-Type", "Accept":
			headers.Set(k, v)
		}
	}
	if body != nil && headers.Get("Content-Type") == "" {
		headers.Set("Content-Type", "application/json")
	}

	resp, err := h.Policy.fetchOutbound(r, method, target, body, headers)
	if err != nil {
		writeProxyError(w, err)
		return
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		writeAPIError(w, http.StatusBadGateway, "SERVER", "could not read the upstream response")
		return
	}
	ct := resp.Header.Get("Content-Type")
	if ct == "" {
		ct = "application/json"
	}
	w.Header().Set("Content-Type", ct)
	// The client reads the upstream status to tell "no position yet" (404) from
	// a real failure, so it is passed through.
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(data)
}
