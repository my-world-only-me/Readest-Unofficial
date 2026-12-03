package oauth

import (
	"errors"
	"fmt"
	"strings"
)

// Provider describes one OAuth2/OIDC identity provider. The server acts as an
// OAuth2 CLIENT: it redirects the browser to the provider, receives the
// authorization code on its callback, exchanges it for the provider's token,
// reads the user's identity, and only then mints its own HS256 JWT.
//
// Nothing about the provider's token is forwarded to the Readest client: the
// client keeps using the same `Authorization: Bearer <jwt>` contract as the
// login-code flow, so no client change is needed to accept an OAuth session.
type Provider struct {
	// Name is the URL path segment (`/api/auth/oauth/{name}/start`).
	Name string
	// DisplayName is shown on the error page and in logs.
	DisplayName string

	AuthorizeURL string
	TokenURL     string
	// UserInfoURL returns the identity document for an access token.
	UserInfoURL string
	// Scope is the space-separated scope list.
	Scope string
	// EmailScope, when non-empty, replaces Scope on the second attempt if the
	// first identity response carries no email address.
	EmailScope string

	// DefaultEndpoints, when true, lets an operator point the provider at a
	// different deployment by naming a well-known issuer instead of every URL.
	// GitHub and Google have fixed endpoints, so their providers leave this
	// false.
	SupportsIssuerDiscovery bool
}

// ErrUnknownProvider is returned for a provider name that is not configured.
var ErrUnknownProvider = errors.New("unknown oauth provider")

// KnownProviders lists the providers this server can speak.
//
// GitHub and Google are first-class because they are what most self-hosters
// already have an app for. `oidc` is the generic option: any standards-
// compliant OpenID Connect provider (Keycloak, Authentik, Authelia, Zitadel,
// Pocket ID…) works by supplying its issuer URL.
var KnownProviders = []Provider{
	{
		Name:         "github",
		DisplayName:  "GitHub",
		AuthorizeURL: "https://github.com/login/oauth/authorize",
		TokenURL:     "https://github.com/login/oauth/access_token",
		UserInfoURL:  "https://api.github.com/user",
		// GitHub needs `user:email` for the primary address, which the plain
		// profile endpoint does not return.
		Scope:      "read:user user:email",
		EmailScope: "read:user user:email",
	},
	{
		Name:         "google",
		DisplayName:  "Google",
		AuthorizeURL: "https://accounts.google.com/o/oauth2/v2/auth",
		TokenURL:     "https://oauth2.googleapis.com/token",
		UserInfoURL:  "https://openidconnect.googleapis.com/v1/userinfo",
		Scope:        "openid email profile",
		// The OIDC userinfo document already carries `email`, so no retry is
		// needed; the id_token is not parsed because userinfo covers it.
	},
	{
		Name:                    "oidc",
		DisplayName:             "Single sign-on",
		Scope:                   "openid email profile",
		SupportsIssuerDiscovery: true,
	},
}

// FindProvider returns the provider definition for name.
func FindProvider(name string) (Provider, error) {
	for _, p := range KnownProviders {
		if strings.EqualFold(p.Name, name) {
			return p, nil
		}
	}
	return Provider{}, fmt.Errorf("%w: %q", ErrUnknownProvider, name)
}
