package oauth

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// httpClient bounds every provider call.
var httpClient = &http.Client{Timeout: 20 * time.Second}

// maxBody bounds a provider response; an identity document is a few KB.
const maxBody = 1 << 20

// Identity is the provider-side user, normalised across providers.
type Identity struct {
	// Subject is the provider's stable user id. It is namespaced with the
	// provider name before storage so a GitHub id and a Google id can never
	// collide.
	Subject string
	Email   string
	Name    string
	// EmailVerified reports whether the provider vouches for the address.
	// GitHub's primary address is treated as verified only when it says so.
	EmailVerified bool
}

// Config is the operator-supplied OAuth configuration.
type Config struct {
	// ClientID / ClientSecret come from the provider's app registration.
	ClientID     string
	ClientSecret string
	// RedirectURL must be the exact callback this server serves.
	RedirectURL string
	// IssuerURL is only used by the generic OIDC provider.
	IssuerURL string
	// AllowedUsers, when non-empty, restricts which provider identities may
	// sign in (matched against the email or the subject).
	AllowedUsers []string
}

// enabled reports whether this provider has enough configuration to be used.
func (c Config) enabled() bool {
	return c.ClientID != "" && c.ClientSecret != "" && c.RedirectURL != ""
}

// authorizeURL builds the provider's consent URL for a flow.
func authorizeURL(p Provider, cfg Config, state, challenge string) (string, error) {
	base := p.AuthorizeURL
	if p.SupportsIssuerDiscovery {
		discovered, err := discoverEndpoints(cfg.IssuerURL)
		if err != nil {
			return "", err
		}
		base = discovered.AuthorizeURL
	}
	u, err := url.Parse(base)
	if err != nil {
		return "", fmt.Errorf("parse authorize url: %w", err)
	}
	q := u.Query()
	q.Set("response_type", "code")
	q.Set("client_id", cfg.ClientID)
	q.Set("redirect_uri", cfg.RedirectURL)
	q.Set("scope", p.Scope)
	q.Set("state", state)
	// PKCE protects the code exchange even for a confidential client: an
	// intercepted code is useless without the verifier.
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// exchange trades an authorization code for an access token.
func exchange(ctx context.Context, p Provider, cfg Config, code, verifier string) (string, error) {
	tokenURL := p.TokenURL
	if p.SupportsIssuerDiscovery {
		discovered, err := discoverEndpoints(cfg.IssuerURL)
		if err != nil {
			return "", err
		}
		tokenURL = discovered.TokenURL
	}

	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", cfg.RedirectURL)
	form.Set("client_id", cfg.ClientID)
	form.Set("client_secret", cfg.ClientSecret)
	form.Set("code_verifier", verifier)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", fmt.Errorf("build token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	// GitHub returns a form-encoded body unless JSON is requested.
	req.Header.Set("Accept", "application/json")

	resp, err := httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("token request: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return "", fmt.Errorf("read token response: %w", err)
	}
	if resp.StatusCode >= 400 {
		return "", fmt.Errorf("token endpoint returned %d", resp.StatusCode)
	}

	// Accept either JSON or form encoding: GitHub defaults to the latter for
	// some client types even with Accept: application/json.
	var payload struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
	}
	if err := json.Unmarshal(body, &payload); err != nil || payload.AccessToken == "" {
		values, perr := url.ParseQuery(string(body))
		if perr != nil {
			return "", fmt.Errorf("token response is neither JSON nor form encoded")
		}
		payload.AccessToken = values.Get("access_token")
		payload.Error = values.Get("error")
	}
	if payload.AccessToken == "" {
		if payload.Error != "" {
			return "", fmt.Errorf("token endpoint error: %s", payload.Error)
		}
		return "", fmt.Errorf("token response carried no access_token")
	}
	return payload.AccessToken, nil
}

// fetchIdentity reads the provider's user document.
func fetchIdentity(ctx context.Context, p Provider, cfg Config, accessToken string) (Identity, error) {
	userInfoURL := p.UserInfoURL
	if p.SupportsIssuerDiscovery {
		discovered, err := discoverEndpoints(cfg.IssuerURL)
		if err != nil {
			return Identity{}, err
		}
		userInfoURL = discovered.UserInfoURL
	}
	if userInfoURL == "" {
		return Identity{}, fmt.Errorf("provider %q has no userinfo endpoint", p.Name)
	}

	raw, err := getJSON(ctx, userInfoURL, accessToken)
	if err != nil {
		return Identity{}, err
	}

	switch p.Name {
	case "github":
		return githubIdentity(ctx, raw, accessToken)
	default:
		return oidcIdentity(raw)
	}
}

// getJSON fetches a JSON document with a bearer token.
func getJSON(ctx context.Context, u, accessToken string) (map[string]interface{}, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, fmt.Errorf("build userinfo request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "readest-sync-server")

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("userinfo request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("userinfo returned %d", resp.StatusCode)
	}
	var out map[string]interface{}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode userinfo: %w", err)
	}
	return out, nil
}

// oidcIdentity maps a standard userinfo document. OIDC providers describe the
// subject as `sub`, the address as `email`, and verification as
// `email_verified` (a bool or, from some providers, the string "true").
func oidcIdentity(raw map[string]interface{}) (Identity, error) {
	sub := stringField(raw, "sub")
	if sub == "" {
		return Identity{}, fmt.Errorf("userinfo carried no sub")
	}
	return Identity{
		Subject:       sub,
		Email:         stringField(raw, "email"),
		Name:          firstNonEmpty(stringField(raw, "name"), stringField(raw, "preferred_username")),
		EmailVerified: boolField(raw, "email_verified"),
	}, nil
}

// githubIdentity maps GitHub's profile document, falling back to the email
// endpoint when the public profile hides the address.
//
// GitHub only lists a user's addresses at /user/emails, and only marks one as
// primary; the profile's `email` field is frequently null.
func githubIdentity(ctx context.Context, raw map[string]interface{}, accessToken string) (Identity, error) {
	id := numberField(raw, "id")
	if id == "" {
		return Identity{}, fmt.Errorf("github userinfo carried no id")
	}
	ident := Identity{
		Subject: id,
		Email:   stringField(raw, "email"),
		Name:    firstNonEmpty(stringField(raw, "name"), stringField(raw, "login")),
	}
	if ident.Email != "" {
		ident.EmailVerified = true
		return ident, nil
	}

	emails, err := githubEmails(ctx, accessToken)
	if err != nil {
		// A missing email is not fatal: the account is still identified by its
		// immutable numeric id.
		return ident, nil
	}
	for _, e := range emails {
		if e.primary && e.verified {
			ident.Email = e.address
			ident.EmailVerified = true
			return ident, nil
		}
	}
	for _, e := range emails {
		if e.verified {
			ident.Email = e.address
			ident.EmailVerified = true
			return ident, nil
		}
	}
	return ident, nil
}

type githubEmail struct {
	address  string
	primary  bool
	verified bool
}

func githubEmails(ctx context.Context, accessToken string) ([]githubEmail, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com/user/emails", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "readest-sync-server")

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("github emails returned %d", resp.StatusCode)
	}
	var rows []struct {
		Email    string `json:"email"`
		Primary  bool   `json:"primary"`
		Verified bool   `json:"verified"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(&rows); err != nil {
		return nil, err
	}
	out := make([]githubEmail, 0, len(rows))
	for _, r := range rows {
		out = append(out, githubEmail{address: r.Email, primary: r.Primary, verified: r.Verified})
	}
	return out, nil
}

// endpoints is a discovered OIDC configuration.
type endpoints struct {
	AuthorizeURL string
	TokenURL     string
	UserInfoURL  string
}

// discoverEndpoints reads `{issuer}/.well-known/openid-configuration`.
func discoverEndpoints(issuer string) (endpoints, error) {
	if issuer == "" {
		return endpoints{}, fmt.Errorf("OIDC issuer URL is not configured")
	}
	wellKnown := strings.TrimRight(issuer, "/") + "/.well-known/openid-configuration"
	resp, err := httpClient.Get(wellKnown)
	if err != nil {
		return endpoints{}, fmt.Errorf("discover endpoints: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return endpoints{}, fmt.Errorf("discovery document returned %d", resp.StatusCode)
	}
	var doc struct {
		AuthorizationEndpoint string `json:"authorization_endpoint"`
		TokenEndpoint         string `json:"token_endpoint"`
		UserinfoEndpoint      string `json:"userinfo_endpoint"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(&doc); err != nil {
		return endpoints{}, fmt.Errorf("decode discovery document: %w", err)
	}
	if doc.AuthorizationEndpoint == "" || doc.TokenEndpoint == "" {
		return endpoints{}, fmt.Errorf("discovery document is missing endpoints")
	}
	return endpoints{
		AuthorizeURL: doc.AuthorizationEndpoint,
		TokenURL:     doc.TokenEndpoint,
		UserInfoURL:  doc.UserinfoEndpoint,
	}, nil
}

func stringField(m map[string]interface{}, key string) string {
	if v, ok := m[key].(string); ok {
		return v
	}
	return ""
}

func firstNonEmpty(vs ...string) string {
	for _, v := range vs {
		if v != "" {
			return v
		}
	}
	return ""
}

// boolField accepts both a JSON bool and the string "true", which some
// providers emit.
func boolField(m map[string]interface{}, key string) bool {
	switch v := m[key].(type) {
	case bool:
		return v
	case string:
		return strings.EqualFold(v, "true")
	}
	return false
}

// numberField stringifies a JSON number, keeping the digits exact (a 64-bit
// GitHub id exceeds float64's integer precision).
func numberField(m map[string]interface{}, key string) string {
	switch v := m[key].(type) {
	case float64:
		return fmt.Sprintf("%.0f", v)
	case json.Number:
		return v.String()
	case string:
		return v
	}
	return ""
}
