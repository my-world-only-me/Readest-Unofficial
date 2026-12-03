package proxy

import (
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Outbound-fetch proxies: OPDS catalogues and KOSync.
//
// Both exist for the same reason as the upstream routes: a browser cannot set
// the headers or reach the origins these features need, so the server does the
// fetch. That makes them SSRF surfaces, and the guard against it is the part
// worth reading carefully.
//
// The policy here is deliberately stricter than "block private IPs":
//
//   - only http/https;
//   - the resolved address is re-checked on EVERY hop, after DNS resolution,
//     not just the hostname the caller typed (a public name can resolve to
//     127.0.0.1);
//   - redirects are followed manually so each hop is re-checked;
//   - cross-origin redirects drop the caller's credentials;
//   - the response body is capped.

const (
	proxyMaxHops      = 5
	proxyMaxBodyBytes = 32 << 20
	proxyTimeout      = 30 * time.Second
)

// proxyClient does not follow redirects: each hop is inspected first.
var proxyClient = &http.Client{
	Timeout: proxyTimeout,
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// blockedNets are the ranges a caller must never be able to reach through this
// server: loopback, private, link-local, unique-local, and CGNAT.
var blockedNets = func() []*net.IPNet {
	cidrs := []string{
		"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8",
		"169.254.0.0/16", "172.16.0.0/12", "192.0.0.0/24", "192.168.0.0/16",
		"198.18.0.0/15", "224.0.0.0/4", "240.0.0.0/4",
		"::1/128", "fc00::/7", "fe80::/10", "ff00::/8",
	}
	out := make([]*net.IPNet, 0, len(cidrs))
	for _, c := range cidrs {
		if _, n, err := net.ParseCIDR(c); err == nil {
			out = append(out, n)
		}
	}
	return out
}()

// allowPrivateHosts lists hosts an operator explicitly wants reachable, for a
// catalogue that lives on the LAN.
func (p *outboundPolicy) allowedHost(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	for _, h := range p.allowHosts {
		if host == h {
			return true
		}
	}
	return false
}

// outboundPolicy is the SSRF guard shared by both proxies.
type outboundPolicy struct {
	allowHosts []string
	// resolve lets tests inject a resolver; nil uses the system one.
	resolve func(host string) ([]net.IP, error)
}

func (p *outboundPolicy) lookup(host string) ([]net.IP, error) {
	if p.resolve != nil {
		return p.resolve(host)
	}
	return net.LookupIP(host)
}

// checkURL reports whether a URL may be fetched.
func (p *outboundPolicy) checkURL(raw string) (ok bool, reason string) {
	u, err := url.Parse(raw)
	if err != nil {
		return false, "invalid URL"
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
	default:
		return false, "only http and https URLs are allowed"
	}
	host := u.Hostname()
	if host == "" {
		return false, "URL has no host"
	}
	if p.allowedHost(host) {
		return true, ""
	}
	// A literal IP never reaches a resolver, so it must be checked directly.
	if ip := net.ParseIP(host); ip != nil {
		if isBlockedIP(ip) {
			return false, "that address is not reachable through this server"
		}
		return true, ""
	}
	ips, err := p.lookup(host)
	if err != nil || len(ips) == 0 {
		return false, "host could not be resolved"
	}
	// Every address the name resolves to must be acceptable: a name resolving to
	// both a public and a private address must not be reached at all, or DNS
	// rotation would occasionally bypass the check.
	for _, ip := range ips {
		if isBlockedIP(ip) {
			return false, "that host resolves to a private address"
		}
	}
	return true, ""
}

func isBlockedIP(ip net.IP) bool {
	for _, n := range blockedNets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// fetchOutbound performs the request, re-checking the target on every hop and
// dropping credentials when a redirect leaves the original origin.
func (p *outboundPolicy) fetchOutbound(r *http.Request, method, rawURL string, body io.Reader, headers http.Header) (*http.Response, error) {
	current := rawURL
	sameOrigin := true
	originOf := func(s string) string {
		u, err := url.Parse(s)
		if err != nil {
			return ""
		}
		return u.Scheme + "://" + u.Host
	}
	firstOrigin := originOf(rawURL)

	for hop := 0; hop < proxyMaxHops; hop++ {
		if ok, reason := p.checkURL(current); !ok {
			return nil, &proxyError{Status: http.StatusForbidden, Message: reason}
		}
		req, err := http.NewRequestWithContext(r.Context(), method, current, body)
		if err != nil {
			return nil, &proxyError{Status: http.StatusBadRequest, Message: "could not build the upstream request"}
		}
		for k, vs := range headers {
			for _, v := range vs {
				req.Header.Add(k, v)
			}
		}
		// The caller's credentials belong to the origin it named, not to
		// wherever a redirect points.
		if !sameOrigin {
			req.Header.Del("Authorization")
			req.Header.Del("Cookie")
		}
		req.Header.Del("Host")

		resp, err := proxyClient.Do(req)
		if err != nil {
			return nil, &proxyError{Status: http.StatusBadGateway, Message: "upstream request failed"}
		}
		loc := resp.Header.Get("Location")
		if resp.StatusCode < 300 || resp.StatusCode >= 400 || loc == "" {
			return resp, nil
		}
		// Follow one hop manually.
		next, err := resp.Request.URL.Parse(loc)
		if err != nil {
			resp.Body.Close()
			return nil, &proxyError{Status: http.StatusBadGateway, Message: "upstream returned an invalid redirect"}
		}
		resp.Body.Close()
		current = next.String()
		sameOrigin = sameOrigin && originOf(current) == firstOrigin
		// Anything but a GET loses its body on redirect; that is the same
		// behaviour browsers have, and a replayed body would be unsound.
		if method != http.MethodGet && method != http.MethodHead {
			method = http.MethodGet
			body = nil
		}
	}
	return nil, &proxyError{Status: http.StatusBadGateway, Message: "too many redirects"}
}

// proxyError carries the status and message a proxy should answer with.
type proxyError struct {
	Status  int
	Message string
}

func (e *proxyError) Error() string { return e.Message }

// writeProxyError renders a proxyError, or a generic upstream failure.
func writeProxyError(w http.ResponseWriter, err error) {
	if pe, ok := err.(*proxyError); ok {
		writeAPIError(w, pe.Status, "VALIDATION", pe.Message)
		return
	}
	writeAPIError(w, http.StatusBadGateway, "SERVER", "upstream request failed")
}
