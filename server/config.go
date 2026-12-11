package main

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"strings"

	"github.com/joho/godotenv"
)

type Config struct {
	ListenAddr      string
	JWTSecret       string
	MetadataBackend string // "sqlite" | "postgres"
	MetadataDSN     string // sqlite file path or postgres URL
	StorageKind     string // "local" | "s3"
	LocalRoot       string
	S3Endpoint      string
	S3Bucket        string
	S3AccessKey     string
	S3SecretKey     string
	S3Region        string
	S3UsePathStyle  bool // MinIO needs true
	// S3Secure selects https. Default true, because every hosted S3 provider
	// requires TLS; set false only for a plain-HTTP local MinIO.
	S3Secure bool
	// S3UserAgent overrides the User-Agent on every S3 request.
	//
	// Needed for providers that bind a credential to a client application and
	// reject any other agent with an opaque 401 闁?CSTCloud's Data Capsule does
	// exactly this, and an "Rclone" key only works as `rclone/v1.68.0`.
	S3UserAgent string
	// S3Prefix puts every object under one directory in the bucket. A
	// provider-issued bucket is usually shared, so Readest's tree should not sit
	// at the root. Empty keeps the old root-level layout.
	S3Prefix string
	// S3PublicBase is the CDN origin that serves the same objects, e.g.
	// https://kodo.example.com. When set, GET /api/storage/blob/<key> verifies
	// the caller's signature exactly as before and then answers 302 to
	// <S3PublicBase>/<S3Prefix><key>, so the bytes travel from the CDN instead of
	// through this process.
	//
	// The bucket stays private: the signature is checked here, and the CDN is
	// expected to reach the origin with credentials of its own (Qiniu's
	// 回源鉴权, or an equivalent). Nothing is made public by this setting — it
	// only moves the transfer.
	//
	// Empty keeps the old behaviour: every byte streams through this server.
	S3PublicBase string
	// S3CacheDir spools objects locally so ranged reads do not re-transfer them
	// from a provider that ignores Range (CSTCloud does). Empty disables it.
	S3CacheDir string
	// S3CacheBytes bounds that spool; zero uses 2 GiB.
	S3CacheBytes int64
	// StorageUUIDNames stores each uploaded object under a random name instead of
	// the readable path the client sent, keeping the readable one in an alias row.
	//
	// Off by default: it is a privacy/layout choice, not a correctness fix, and
	// turning it on for an existing deployment leaves the files already uploaded
	// where they are (they have no alias, so reads fall through to the old name).
	StorageUUIDNames bool
	QuotaBytes       int64

	// AllowRegistration lets anyone create an account. Off by default: a
	// self-hosted server is normally shared with a handful of people, and an
	// open door turns it into a public file host.
	AllowRegistration bool

	// SupabaseAnonKey, when set, must be presented as the `apikey` header by
	// clients. Empty (the default) accepts and ignores the header, which is what
	// lets the client's optional "Supabase anon key" field stay blank.
	SupabaseAnonKey string

	// MetadataProvider selects the book-metadata source: auto | google |
	// openlibrary. Reachability differs by region (Open Library is unreachable
	// from some networks), so this cannot be hard-coded.
	MetadataProvider string
	// GoogleBooksAPIKey is optional; light use works without one.
	GoogleBooksAPIKey string

	// AuthSource selects the credential backend: "local" (default) or "typecho".
	//
	// It is a switch, not a migration: turning it off leaves every account and
	// library intact, the blog simply stops being accepted as a credential.
	AuthSource string
	// TypechoDSN is a MySQL DSN for the blog's database, e.g.
	// blog:<pass>@tcp(mariadb:3306)/blog?parseTime=true
	TypechoDSN string
	// TypechoTablePrefix defaults to "typecho_".
	TypechoTablePrefix string
	// BlogAvatarBase is the Gravatar-compatible host the blog uses for avatars.
	// Empty uses the Typecho default (cn.cravatar.com).
	BlogAvatarBase string
	// AvatarBase is the Gravatar-compatible host /api/auth/avatar relays from.
	// Empty uses the public Gravatar host. Set it when Gravatar is slow or
	// blocked from the deployment's network: mirrors accept the same
	// /avatar/<md5>?s=<size>&d=404 path, so only the host has to change.
	AvatarBase string
	// SendAddressDomain is the domain for "Send to Readest" addresses. Empty
	// (the default) means the deployment receives no mail, so the settings page
	// reports the feature as unavailable instead of showing a dead address.
	SendAddressDomain string

	// OPDSAllowPrivateHosts lists hosts the OPDS proxy may reach even though they
	// resolve to a private address (a catalogue on the LAN).
	OPDSAllowPrivateHosts []string

	// TTS / AI / translate providers. Each is optional; an unconfigured one
	// degrades to a clear error instead of a silent failure.
	TTSReadestEndpoint string
	TTSReadestAPIKey   string
	AIBaseURL          string
	AIAPIKey           string
	AIModel            string
	// AIEmbedModel overrides the embedding model for /api/ai/embed.
	AIEmbedModel string
	// TranslationFixedQuota is the daily translation-character allowance applied to
	// every account, overriding the per-plan table. 0 uses the plan default.
	//
	// The variable name matches upstream's; the value is enforced by THIS server,
	// because the client reads its own process's copy at build time and counts
	// usage in localStorage, neither of which a server can trust.
	TranslationFixedQuota int64
	AzureTranslateKey     string
	AzureTranslateArea    string

	// PublicBaseURL is this server's externally reachable base URL, used to
	// build the OAuth redirect URI. When empty it is derived per request from
	// the incoming request's scheme and Host.
	PublicBaseURL string

	// OAuth holds one entry per configured identity provider.
	OAuth map[string]OAuthProviderConfig
}

// OAuthProviderConfig is one provider's operator-supplied settings.
type OAuthProviderConfig struct {
	ClientID     string
	ClientSecret string
	RedirectURL  string
	IssuerURL    string
	AllowedUsers []string
}

// LoadConfig reads the environment.
func LoadConfig() Config {
	_ = godotenv.Load() // optional .env, ignored if missing
	get := func(key, def string) string {
		if v := os.Getenv(key); v != "" {
			return v
		}
		return def
	}
	cfg := Config{
		ListenAddr:      get("LISTEN_ADDR", ":8080"),
		JWTSecret:       get("JWT_SECRET", ""),
		MetadataBackend: get("METADATA_BACKEND", "sqlite"),
		MetadataDSN:     get("METADATA_DSN", "file:./data/readest.db"),
		StorageKind:     get("STORAGE_KIND", "local"),
		LocalRoot:       get("LOCAL_ROOT", "./data/files"),
		S3Endpoint:      get("S3_ENDPOINT", ""),
		S3Bucket:        get("S3_BUCKET", ""),
		S3AccessKey:     get("S3_ACCESS_KEY", ""),
		S3SecretKey:     get("S3_SECRET_KEY", ""),
		S3Region:        get("S3_REGION", "us-east-1"),
		S3UsePathStyle:  get("S3_USE_PATH_STYLE", "false") == "true",
		// Default true: hosted endpoints are https, and silently downgrading to
		// http produces a connection reset rather than a useful error.
		S3Secure:              get("S3_SECURE", "true") == "true",
		S3UserAgent:           get("S3_USER_AGENT", ""),
		S3Prefix:              get("S3_PREFIX", ""),
		S3PublicBase:          get("S3_PUBLIC_BASE", ""),
		S3CacheDir:            get("S3_CACHE_DIR", "/app/data/s3cache"),
		S3CacheBytes:          getInt64("S3_CACHE_BYTES", 2<<30),
		StorageUUIDNames:      get("STORAGE_UUID_NAMES", "false") == "true",
		QuotaBytes:            getInt64("QUOTA_BYTES", 1<<60),
		AllowRegistration:     get("ALLOW_REGISTRATION", "false") == "true",
		SupabaseAnonKey:       get("SUPABASE_ANON_KEY", ""),
		PublicBaseURL:         get("PUBLIC_BASE_URL", ""),
		MetadataProvider:      get("METADATA_PROVIDER", "auto"),
		GoogleBooksAPIKey:     get("GOOGLE_BOOKS_API_KEY", ""),
		AuthSource:            get("AUTH_SOURCE", "local"),
		TypechoDSN:            get("TYPECHO_DSN", ""),
		TypechoTablePrefix:    get("TYPECHO_TABLE_PREFIX", "typecho_"),
		BlogAvatarBase:        get("BLOG_AVATAR_BASE", ""),
		AvatarBase:            get("AVATAR_BASE", ""),
		SendAddressDomain:     get("SEND_ADDRESS_DOMAIN", ""),
		TTSReadestEndpoint:    get("TTS_READEST_ENDPOINT", ""),
		TTSReadestAPIKey:      get("TTS_READEST_API_KEY", ""),
		AIBaseURL:             get("AI_BASE_URL", ""),
		AIAPIKey:              get("AI_API_KEY", ""),
		AIModel:               get("AI_MODEL", ""),
		AIEmbedModel:          get("AI_EMBED_MODEL", ""),
		TranslationFixedQuota: getInt64("TRANSLATION_FIXED_QUOTA", 0),
		AzureTranslateKey:     get("AZURE_TRANSLATE_KEY", ""),
		AzureTranslateArea:    get("AZURE_TRANSLATE_REGION", ""),
	}
	cfg.OAuth = loadOAuthProviders()
	// A comma-separated allow-list for the OPDS proxy, mirroring how the
	// per-provider allow-lists are read.
	for _, part := range strings.Split(os.Getenv("OPDS_ALLOW_PRIVATE_HOSTS"), ",") {
		if h := strings.TrimSpace(part); h != "" {
			cfg.OPDSAllowPrivateHosts = append(cfg.OPDSAllowPrivateHosts, h)
		}
	}
	if cfg.JWTSecret == "" {
		cfg.JWTSecret = randomHex(32) // generated at startup; warning: tokens invalid after restart
	}
	return cfg
}

// loadOAuthProviders reads the per-provider environment variables.
//
// Naming: OAUTH_<PROVIDER>_CLIENT_ID / _CLIENT_SECRET / _REDIRECT_URL, plus
// OAUTH_OIDC_ISSUER_URL for the generic provider and OAUTH_<PROVIDER>_ALLOWED_USERS
// (comma separated) for an allow-list. A provider is enabled only when its
// client id, secret and redirect URL are all present.
func loadOAuthProviders() map[string]OAuthProviderConfig {
	out := make(map[string]OAuthProviderConfig)
	for _, name := range []string{"github", "google", "oidc"} {
		prefix := "OAUTH_" + strings.ToUpper(name) + "_"
		cfg := OAuthProviderConfig{
			ClientID:     os.Getenv(prefix + "CLIENT_ID"),
			ClientSecret: os.Getenv(prefix + "CLIENT_SECRET"),
			RedirectURL:  os.Getenv(prefix + "REDIRECT_URL"),
			IssuerURL:    os.Getenv(prefix + "ISSUER_URL"),
		}
		if raw := os.Getenv(prefix + "ALLOWED_USERS"); raw != "" {
			for _, part := range strings.Split(raw, ",") {
				if trimmed := strings.TrimSpace(part); trimmed != "" {
					cfg.AllowedUsers = append(cfg.AllowedUsers, trimmed)
				}
			}
		}
		if cfg.ClientID != "" || cfg.ClientSecret != "" || cfg.RedirectURL != "" {
			out[name] = cfg
		}
	}
	return out
}

func getInt64(key string, def int64) int64 {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	var n int64
	if _, err := fmt.Sscanf(v, "%d", &n); err != nil {
		return def
	}
	return n
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "insecure-fallback-secret-change-me"
	}
	return hex.EncodeToString(b)
}
