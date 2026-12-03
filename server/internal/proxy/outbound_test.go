package proxy

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestSSRFBlocksPrivateTargets is the security boundary for both outbound
// proxies: a caller names a URL, so without this guard the server becomes a way
// to reach its own metadata service or the LAN.
func TestSSRFBlocksPrivateTargets(t *testing.T) {
	p := &outboundPolicy{}
	blocked := []string{
		"http://127.0.0.1/",
		"http://127.0.0.1:8080/api/auth/config",
		"http://localhost/",
		"http://169.254.169.254/latest/meta-data/", // cloud metadata
		"http://10.0.0.1/",
		"http://192.168.1.1/",
		"http://172.20.0.1:8080/",
		"http://[::1]/",
		"http://0.0.0.0/",
	}
	for _, u := range blocked {
		if ok, _ := p.checkURL(u); ok {
			t.Fatalf("%s must be refused", u)
		}
	}
}

// TestSSRFBlocksNonHTTPSchemes: file://, gopher:// and friends have no business
// here.
func TestSSRFBlocksNonHTTPSchemes(t *testing.T) {
	p := &outboundPolicy{}
	for _, u := range []string{
		"file:///etc/passwd", "gopher://127.0.0.1:6379/_INFO", "ftp://example.com/",
	} {
		if ok, _ := p.checkURL(u); ok {
			t.Fatalf("%s must be refused", u)
		}
	}
}

// TestSSRFBlocksNamesResolvingToPrivate: a public-looking name that resolves to
// loopback is the classic bypass, so the guard checks the ADDRESS, not the name.
func TestSSRFBlocksNamesResolvingToPrivate(t *testing.T) {
	p := &outboundPolicy{resolve: func(host string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("127.0.0.1")}, nil
	}}
	if ok, reason := p.checkURL("http://looks-public.example.com/"); ok {
		t.Fatalf("a name resolving to loopback must be refused: %s", reason)
	}
}

// TestSSRFRefusesMixedResolution: a name resolving to both a public and a private
// address must be refused entirely — allowing it would let DNS rotation walk
// past the guard on some requests.
func TestSSRFRefusesMixedResolution(t *testing.T) {
	p := &outboundPolicy{resolve: func(host string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("93.184.216.34"), net.ParseIP("10.0.0.5")}, nil
	}}
	if ok, _ := p.checkURL("http://mixed.example.com/"); ok {
		t.Fatal("a name with any private address must be refused")
	}
}

// TestSSRFAllowListIsExplicit: a LAN catalogue needs an operator opt-in.
func TestSSRFAllowListIsExplicit(t *testing.T) {
	p := &outboundPolicy{allowHosts: []string{"calibre.lan"}}
	if ok, _ := p.checkURL("http://calibre.lan/opds"); !ok {
		t.Fatal("an explicitly allowed host must pass")
	}
	if ok, _ := p.checkURL("http://other.lan/opds"); ok {
		t.Fatal("a host that is not on the list must not pass")
	}
}

// TestOPDSProxyRequiresURL
func TestOPDSProxyRequiresURL(t *testing.T) {
	h := NewOPDSProxy(nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/opds/proxy", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("got %d, want 400", rec.Code)
	}
}

// TestOPDSProxyRejectsLoopback: the guard runs before any fetch.
func TestOPDSProxyRejectsLoopback(t *testing.T) {
	h := NewOPDSProxy(nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET",
		"/api/opds/proxy?url="+urlQueryEscape("http://127.0.0.1:8080/api/auth/config"), nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("got %d, want 403", rec.Code)
	}
}

// TestKoSyncRejectsHostInEndpoint: the endpoint is a path on the caller's own
// server; letting it carry a host would make this an open proxy.
func TestKoSyncRejectsHostInEndpoint(t *testing.T) {
	h := NewOPDSProxy(nil)
	for _, endpoint := range []string{"https://evil.example/x", "//evil.example/x"} {
		body := `{"serverUrl":"https://kosync.example.com","endpoint":"` + endpoint + `"}`
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/api/kosync", strings.NewReader(body))
		h.KoSyncProxy(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("endpoint %q got %d, want 400", endpoint, rec.Code)
		}
	}
}

// TestKoSyncRejectsLoopbackServer: the relay must not be usable against this
// server's own API.
func TestKoSyncRejectsLoopbackServer(t *testing.T) {
	h := NewOPDSProxy(nil)
	body := `{"serverUrl":"http://127.0.0.1:8080","endpoint":"/api/auth/config"}`
	rec := httptest.NewRecorder()
	h.KoSyncProxy(rec, httptest.NewRequest("POST", "/api/kosync", strings.NewReader(body)))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("got %d, want 403", rec.Code)
	}
}

func urlQueryEscape(s string) string {
	// A tiny escape for the test's one query value.
	r := strings.NewReplacer(":", "%3A", "/", "%2F", "?", "%3F", "&", "%26", "=", "%3D")
	return r.Replace(s)
}
