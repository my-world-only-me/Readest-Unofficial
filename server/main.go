package main

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	_ "github.com/go-sql-driver/mysql"

	"github.com/go-chi/chi/v5"
	"readestsync/internal/auth"
	"readestsync/internal/middleware"
	"readestsync/internal/oauth"
	"readestsync/internal/proxy"
	"readestsync/internal/ratelimit"
	"readestsync/internal/storage"
	"sort"

	"readestsync/internal/store"
	syncsvc "readestsync/internal/sync"
	"readestsync/internal/typecho"
)

// allowedRequestHeaders is the union of what this server's own API and the
// Supabase client can send.
//
// supabase-js stamps every request with `apikey`, `x-client-info` and
// `x-supabase-api-version` (plus `authorization` once signed in). A browser or
// WebView preflights those, and if any one of them is missing from
// Access-Control-Allow-Headers the browser refuses to send the real request 闂?// the server never sees it, and the app reports only "Failed to fetch". That is
// exactly how a Tauri build fails to log in against a server that answers
// correctly to curl.
const allowedRequestHeaders = "Authorization, Content-Type, Accept, Origin, " +
	"X-Device-Id, X-Client-Info, X-Client-Info-Api, X-Supabase-Api-Version, " +
	"apikey, Prefer, Range, If-Range, X-Requested-With"

func corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin == "" {
			// Non-browser clients (curl, a native HTTP client) send no Origin.
			origin = "*"
		}
		// Echo the caller's origin rather than "*": a self-hosted server may be
		// reached from a Tauri WebView, a packaged app or a browser, and
		// credentials travel in the Authorization header, not a cookie.
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Vary", "Origin")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", allowedRequestHeaders)
		w.Header().Set("Access-Control-Expose-Headers", "Retry-After, Content-Length, Content-Range, Accept-Ranges")
		// Without this a preflighted response is not cached and every request
		// pays for an extra round trip.
		w.Header().Set("Access-Control-Max-Age", "600")

		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// withAuthClaims runs a handler with the bearer token's claims in the request
// context, without requiring one.
//
// The GoTrue compatibility handlers decide for themselves whether a token is
// mandatory (supabase-js sends one to /auth/v1/user), so a missing or bad token
// here is not itself an error 闂?the handler answers in GoTrue's own error shape.
func withAuthClaims(svc *auth.Service, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		raw := r.Header.Get("Authorization")
		if strings.HasPrefix(raw, "Bearer ") {
			if claims, err := svc.VerifyToken(strings.TrimPrefix(raw, "Bearer ")); err == nil {
				r = r.WithContext(auth.WithClaims(r.Context(), claims))
			}
		}
		next(w, r)
	}
}

// activityTouchInterval throttles last-seen writes.
//
// The sync protocol polls several times a minute, so writing on every request
// would turn a bookkeeping column into a write hotspot. The device list shows a
// timestamp to the minute, so five-minute granularity is plenty.
const activityTouchInterval = 5 * time.Minute

// newActivityRecorder returns a throttled recorder for session activity.
func newActivityRecorder(ss store.SessionStore) middleware.ActivitySink {
	var mu sync.Mutex
	last := make(map[string]time.Time)
	return func(ctx context.Context, sessionID string) {
		mu.Lock()
		if t, ok := last[sessionID]; ok && time.Since(t) < activityTouchInterval {
			mu.Unlock()
			return
		}
		last[sessionID] = time.Now()
		// Bound the map: a long-lived process with many sessions would otherwise
		// grow it without limit.
		if len(last) > 4096 {
			for k, t := range last {
				if time.Since(t) > time.Hour {
					delete(last, k)
				}
			}
		}
		mu.Unlock()

		// Detached: the client disconnecting must not skip the write, and the
		// bookkeeping must never delay or fail the request.
		go func() {
			touchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			if err := ss.TouchSession(touchCtx, sessionID,
				time.Now().UTC().Format(time.RFC3339)); err != nil {
				slog.Warn("touch session", "session_id", sessionID, "error", err)
			}
		}()
	}
}

// shareOrigin is the origin share links are built on.
//
// PUBLIC_BASE_URL is the only reliable source: a share link is followed by
// someone with no request of their own, so the origin cannot be inferred from a
// Host header at creation time.
func shareOrigin(cfg Config) string {
	if strings.TrimSpace(cfg.PublicBaseURL) != "" {
		return strings.TrimRight(cfg.PublicBaseURL, "/")
	}
	return ""
}

// openTypechoSource connects to the blog database read-only.
//
// The DSN is expected to already carry the credentials; `parseTime` is forced on
// because the driver otherwise hands back []byte for datetime columns.
func openTypechoSource(cfg Config) (*auth.TypechoSource, error) {
	dsn := cfg.TypechoDSN
	if dsn == "" {
		return nil, errors.New("TYPECHO_DSN is not set")
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		return nil, err
	}
	// A handful of connections is plenty for a login path, and it keeps the
	// blog's connection budget intact.
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(2)
	db.SetConnMaxLifetime(30 * time.Minute)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, err
	}
	return auth.NewTypechoSource(typecho.NewStore(db, cfg.TypechoTablePrefix), cfg.TypechoTablePrefix), nil
}

func main() {
	cfg := LoadConfig()

	authSvc := auth.NewService(cfg.JWTSecret)

	// Brute-force protection for password login: lock a device (or IP) for 15
	// minutes after 3 consecutive failures.
	loginLimiter := ratelimit.NewLoginLimiter(3, 15*time.Minute, time.Hour)
	backends := store.Backends{
		MetadataBackend: cfg.MetadataBackend,
		MetadataDSN:     cfg.MetadataDSN,
		StorageKind:     cfg.StorageKind,
		LocalRoot:       cfg.LocalRoot,
		S3Endpoint:      cfg.S3Endpoint,
		S3Bucket:        cfg.S3Bucket,
		S3AccessKey:     cfg.S3AccessKey,
		S3SecretKey:     cfg.S3SecretKey,
		S3Region:        cfg.S3Region,
		S3UsePathStyle:  cfg.S3UsePathStyle,
		S3Secure:        cfg.S3Secure,
		S3UserAgent:     cfg.S3UserAgent,
		S3Prefix:        cfg.S3Prefix,
		S3CacheDir:      cfg.S3CacheDir,
		S3CacheBytes:    cfg.S3CacheBytes,
	}
	ms, err := store.NewMetadataStore(backends)
	if err != nil {
		panic(err)
	}
	fs, err := store.NewFileStore(backends)
	if err != nil {
		panic(err)
	}

	// Accounts live in the same backend as the sync data, so a user row and the
	// rows it owns can be deleted in one transaction.
	users, ok := ms.(store.UserStore)
	if !ok {
		panic("metadata backend does not implement UserStore")
	}

	authH := auth.NewHandler(authSvc, users, loginLimiter, cfg.AllowRegistration)
	// Device list. The store satisfies it on both backends; wiring it here keeps
	// the auth package free of a direct dependency on either.
	if ss, ok := ms.(store.SessionStore); ok {
		authH.AttachSessionStore(ss)
		middleware.SetActivitySink(newActivityRecorder(ss))
	}
	// Device sign-in (RFC 8628) needs somewhere to keep pending codes, and the
	// public origin for the verification link.
	if ds, ok := ms.(store.DeviceCodeStore); ok {
		authH.AttachDeviceCodeStore(ds)
	}
	authH.SetPublicBaseURL(cfg.PublicBaseURL)

	// Blog credential source (Typecho), gated by AUTH_SOURCE.
	//
	// The connection is READ-ONLY and only typecho_users is ever queried. A
	// failure to open it is logged, not fatal: the rest of the server works
	// without it, and AUTH_SOURCE=local must never depend on the blog being up.
	if strings.EqualFold(cfg.AuthSource, "typecho") {
		if src, err := openTypechoSource(cfg); err != nil {
			log.Printf("AUTH_SOURCE=typecho but the blog database is unusable: %v", err)
		} else {
			authH.AttachBlogSource(src)
			authH.SetBlogAvatarBase(cfg.BlogAvatarBase)
			// The profile avatar is relayed through this server; AVATAR_BASE swaps the
			// upstream host when Gravatar is slow or blocked from here.
			authH.SetAvatarBase(cfg.AvatarBase)
			log.Printf("blog logins enabled (AUTH_SOURCE=typecho, prefix=%s)", cfg.TypechoTablePrefix)
		}
	}
	// Metadata source: reachability differs by region, so it is configurable.
	proxy.SetMetadataService(proxy.MetadataConfig{
		Provider:     cfg.MetadataProvider,
		GoogleAPIKey: cfg.GoogleBooksAPIKey,
	})
	opdsProxy := proxy.NewOPDSProxy(cfg.OPDSAllowPrivateHosts)
	// The send endpoints need the caller's account id, which lives in middleware.
	// Wiring the accessor here keeps the proxy package importable by middleware.
	proxy.SetCurrentUserID(middleware.UserID)
	proxy.SetSendAddressBase(cfg.SendAddressDomain)
	// Share links are shown verbatim in the client, so they need the public
	// origin; a path-only link cannot be pasted anywhere useful.
	proxy.SetSharePublicBase(shareOrigin(cfg))
	// Optional external services. Each is inert until its address is configured;
	// an unconfigured one answers 503 with a reason rather than failing silently.
	proxy.ConfigureServices(proxy.ServiceConfig{
		AIBaseURL:             cfg.AIBaseURL,
		AIAPIKey:              cfg.AIAPIKey,
		AIModel:               cfg.AIModel,
		AIEmbedModel:          cfg.AIEmbedModel,
		TranslationFixedQuota: cfg.TranslationFixedQuota,
		AzureKey:              cfg.AzureTranslateKey,
		AzureRegion:           cfg.AzureTranslateArea,
	})

	syncH := syncsvc.NewSyncHandler(ms)
	replicaH := syncsvc.NewReplicaHandler(ms)
	vocabularyH := syncsvc.NewVocabularyHandler(ms)
	storageH := storage.NewStorageHandler(ms, fs, cfg.QuotaBytes, cfg.PublicBaseURL, cfg.JWTSecret)
	// The client reads the quota bar from the token, not from /storage/stats, so
	// the login path needs the real figure. Wired here because the storage
	// handler is built after the auth handler.
	authH.AttachUsageReporter(storageH.Usage)

	// Shares sign through the storage layer, which owns the HMAC key. The origin
	// comes from PUBLIC_BASE_URL: a share link is followed by someone with no
	// request of their own, so it cannot be inferred from a Host header later.
	shareStore := proxy.NewShareStore(func(userID, key, method string) (string, bool) {
		return storageH.SignBlobURL(shareOrigin(cfg), key, method)
	})
	// The share store resolves a book's real filename by probing storage: the
	// client sends no filename and the naming rule depends on the backend.
	shareStore.SetExistenceCheck(storageH.ObjectExists)
	// Shares are persisted, so a restart does not break a link already handed to a
	// recipient 闂?such a link cannot be reissued.
	if ss, ok := ms.(store.ShareStore); ok {
		shareStore.SetPersistence(ss)
	}
	// Server-side translation accounting. Both backends implement it, so the
	// assertion always succeeds in practice; the type switch keeps main from
	// depending on a concrete store.
	if ts, ok := ms.(store.TranslationUsageStore); ok {
		proxy.SetTranslationUsageStore(ts)
	}
	// Content-based duplicate detection for book uploads. Without a store the
	// check is skipped and uploads behave as before.
	if fs2, ok := ms.(store.BookFingerprintStore); ok {
		storageH.AttachFingerprintStore(fs2)
	}

	// Opaque object names: the client's readable path stays the key it uses, the
	// bytes live under a random name. Off unless STORAGE_UUID_NAMES=true, and a
	// backend without the alias table leaves it off rather than failing reads.
	if aliases, ok := ms.(store.StorageAliasStore); ok {
		storageH.AttachStorageAliases(aliases, cfg.StorageUUIDNames)
		if cfg.StorageUUIDNames {
			slog.Info("storage: objects are stored under opaque names")
		}
	} else if cfg.StorageUUIDNames {
		slog.Warn("storage: STORAGE_UUID_NAMES ignored; backend has no alias table")
	}

	// A CDN in front of the bucket takes the byte transfer off this process:
	// signature checks stay here, the body comes from the CDN. Configured only
	// when S3 storage is actually in use — with local disk there is nothing to
	// point a CDN at.
	if cfg.S3PublicBase != "" && cfg.StorageKind == "s3" {
		storageH.AttachCDNOrigin(cfg.S3PublicBase, cfg.S3Prefix)
		slog.Info("storage: blob downloads redirect to a CDN",
			"cdn", cfg.S3PublicBase, "prefix", cfg.S3Prefix)
	}

	// OAuth2 client. Built from the per-provider env; a deployment that
	// configures none keeps the password flow only.
	oauthConfigs := make(map[string]oauth.Config, len(cfg.OAuth))
	for name, pc := range cfg.OAuth {
		redirect := pc.RedirectURL
		if redirect == "" && cfg.PublicBaseURL != "" {
			redirect = cfg.PublicBaseURL + "/api/auth/oauth/" + name + "/callback"
		}
		oauthConfigs[name] = oauth.Config{
			ClientID:     pc.ClientID,
			ClientSecret: pc.ClientSecret,
			RedirectURL:  redirect,
			IssuerURL:    pc.IssuerURL,
			AllowedUsers: pc.AllowedUsers,
		}
	}
	oauthHandler := oauth.NewHandler(oauthConfigs, authSvc, users, cfg.PublicBaseURL)
	// Report the configured providers so /api/auth/config can list the sign-in
	// channels this deployment actually offers.
	{
		names := make([]string, 0, len(oauthConfigs))
		for name := range oauthConfigs {
			names = append(names, name)
		}
		sort.Strings(names)
		authH.AttachOAuthProviders(names)
	}

	r := chi.NewRouter()

	// Optional API-key gate, in front of everything.
	//
	// supabase-js stamps `apikey` on every request. When the operator sets
	// SUPABASE_ANON_KEY the header must match; when it is unset (the default) the
	// header is accepted and ignored, so leaving the client's optional key field
	// blank keeps working.
	apiKeyGate := auth.NewAPIKeyGate(cfg.SupabaseAnonKey)
	if apiKeyGate.Enabled() {
		r.Use(func(next http.Handler) http.Handler { return apiKeyGate.Middleware(next) })
	}

	// CORS: self-hosted servers may be accessed from any origin (desktop app,
	// mobile WebView, browser). Handle preflight OPTIONS and expose the headers
	// needed by the client (Authorization, Content-Type, X-Device-Id).
	r.Use(corsMiddleware)

	// Public: a liveness answer at the root.
	//
	// Clients and uptime checks probe the base URL before doing anything else;
	// answering here keeps "is this host alive" separate from "is this route
	// implemented", instead of a 404 that reads like a missing deployment.
	r.Get("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"service":"readest-sync-server","status":"ok"}`))
	})

	// Public: credential endpoints (login is brute-force limited).
	r.Post("/api/auth", authH.Login)
	r.Post("/api/auth/login", authH.Login)
	r.Post("/api/auth/register", authH.Register)
	// Claiming is self-closing: it only succeeds while the deployment has no
	// account, so leaving it public is not a standing registration door.
	r.Post("/api/auth/claim", authH.Claim)
	r.Get("/api/auth/config", authH.Config)

	// Supabase GoTrue compatibility.
	//
	// The stock Readest client runs supabase-js, which speaks the GoTrue wire
	// protocol rather than this server's own endpoints. Because the client's
	// runtime config routes the whole auth backend at the self-hosted origin,
	// these paths have to answer or the login screen fails with a network error
	// before any sync request is ever made.
	r.Get("/auth/v1/authorize", oauthHandler.SupabaseAuthorize)
	r.Post("/auth/v1/token", authH.GoTrueToken)
	r.Post("/auth/v1/signup", authH.GoTrueSignup)
	r.Post("/auth/v1/logout", authH.GoTrueLogout)
	r.Get("/auth/v1/settings", authH.GoTrueSettings)
	r.Get("/auth/v1/health", authH.GoTrueHealth)
	// /auth/v1/user authenticates itself from the bearer header (supabase-js
	// sends the access token there), so it is registered outside the group.
	r.Get("/auth/v1/user", func(w http.ResponseWriter, r *http.Request) {
		withAuthClaims(authSvc, authH.GoTrueUser)(w, r)
	})
	r.Put("/auth/v1/user", func(w http.ResponseWriter, r *http.Request) {
		withAuthClaims(authSvc, authH.GoTrueUser)(w, r)
	})

	// Public: OAuth2 sign-in. The server is the OAuth2 CLIENT here 闂?it talks
	// to GitHub / Google / a generic OIDC issuer and mints the same JWT the
	// password flow does, so no downstream endpoint changes.
	if oauthHandler != nil && oauthHandler.Enabled() {
		r.Get("/api/auth/oauth/providers", oauthHandler.Providers)
		r.Get("/api/auth/oauth/{provider}/start", oauthHandler.Start)
		r.Get("/api/auth/oauth/{provider}/callback", oauthHandler.Callback)
	}

	// Blob transfer authenticates ITSELF, so it sits outside the bearer group.
	//
	// The native client's uploader (tauriUpload -> Rust upload_file) sends no
	// headers at all, so a bearer requirement here rejects every real desktop
	// upload with 401 before the handler can look at the signed URL. The handler
	// accepts either a valid signature or a bearer token, and derives the account
	// from the key 闂?see internal/storage/signing.go and ownership.go.
	r.Put("/api/storage/blob/*", storageH.BlobPut)
	r.Get("/api/storage/blob/*", storageH.BlobGet)

	// Share landing page. This is the URL a recipient actually opens, so it must
	// be a real page: the API route alone leaves the link 404ing.
	r.Get("/s/*", shareStore.ShareLanding)

	// Device sign-in, part 1: the device has no token yet, so these two are
	// anonymous by necessity. `approve` stays inside the bearer group below.
	//
	// /link is the approval page itself: a person opens it on a phone (from the
	// QR code the client shows), enters the account password, and approves the
	// waiting device.
	r.Get("/link", authH.LinkPage)
	r.Post("/api/auth/device/code", authH.DeviceCode)
	r.Post("/api/auth/device/token", authH.DeviceToken)

	// The plan list is public information: it describes what this deployment
	// offers, not what the caller owns. The account page fetches it before a
	// session exists, so keeping it behind RequireAuth turned every load into a
	// 401 in the console — which reads like a broken server rather than "there
	// is a plan list and you are not signed in yet".
	r.Get("/api/stripe/plans", proxy.StripePlans)

	// Avatar relay. Anonymous by design: the client renders the avatar with a
	// bare fetch(url) and no bearer token, so behind RequireAuth this answered
	// 401 and the profile picture never appeared. The URL carries the Gravatar
	// md5, which is public by nature — see auth.Handler.Avatar.
	r.Get("/api/auth/avatar", authH.Avatar)

	// Protected routes (require Bearer JWT)
	r.Group(func(r chi.Router) {
		r.Use(func(next http.Handler) http.Handler {
			return middleware.RequireAuth(authSvc, next)
		})

		// Account self-service.
		r.Get("/api/auth/me", authH.Me)
		r.Post("/api/auth/password", authH.ChangePassword)
		r.Delete("/api/auth/account", authH.DeleteAccount)

		// Billing surface. There is no storefront here, but the client's
		// account page calls these on every load; a 404 there shows up as
		// "failed to load the subscription plan", which reads like a fault
		// rather than "nothing is for sale".
		//
		// /api/stripe/plans is registered above, outside this group: reading
		// the plan list must not require a session.
		r.Post("/api/stripe/portal", proxy.StripePortal)
		r.Get("/api/gift/prices", proxy.GiftPrices)
		r.Get("/api/gift/cards", proxy.GiftCards)
		r.Post("/api/gift/claim", proxy.GiftClaim)
		// Reserved billing endpoints: wired but gated off (503 disabled) until a
		// token is configured, matching the upstream routes' gate shape.
		r.Post("/api/stripe/check", proxy.StripeCheck)
		r.Post("/api/gift/reconcile", proxy.GiftReconcile)
		r.Post("/api/send/inbox/claim", proxy.SendInboxClaim)
		// Send to Readest: the settings page loads address, senders and inbox in
		// parallel, so all three must answer even when delivery is unavailable.
		r.Get("/api/send/address", proxy.SendAddress)
		r.Post("/api/send/address", proxy.SendAddress)
		r.HandleFunc("/api/send/senders", proxy.SendSenders)
		r.Get("/api/send/inbox", proxy.SendInbox)
		// Article fetching for Send to Readest; shares the SSRF guard with the
		// OPDS proxy since both fetch a caller-supplied URL.
		r.Handle("/api/send/fetch-url", proxy.NewFetchURL(cfg.OPDSAllowPrivateHosts))
		// Statistics archiving: unavailable by design, and says so.
		r.Post("/api/stats/compact", proxy.StatsCompact)
		r.Post("/api/stats/restore", proxy.StatsRestore)
		// Sharing. The share store signs blob URLs through the storage layer, so
		// a shared download uses the same authorisation as a normal one.
		r.Handle("/api/share/*", shareStore)
		// The profile page's own destructive actions and profile editing.
		r.Delete("/api/user/delete", func(w http.ResponseWriter, r *http.Request) {
			authH.DeleteAccountFor(w, r, middleware.UserID(r))
		})
		r.Delete("/api/user/library", func(w http.ResponseWriter, r *http.Request) {
			authH.DeleteLibraryFor(w, r, middleware.UserID(r))
		})
		r.Post("/api/auth/profile", authH.UpdateProfile)
		// Signed-in devices: the profile page lists them and can sign another
		// one out. The handler reads the session id from the token's claim.
		r.Get("/api/auth/sessions", authH.Sessions)
		r.Delete("/api/auth/sessions", authH.Sessions)
		// Device authorization grant (RFC 8628): code, then approve, then poll.
		// Device sign-in: only `approve` needs a session. `code` and `token` are
		// called BY the device that has no token yet, so they must stay anonymous 闂?		// putting them behind the bearer group made the whole flow 401.
		r.Post("/api/auth/device/approve", authH.DeviceApprove)

		r.Get("/api/sync", syncH.ServeHTTP)
		r.Post("/api/sync", syncH.ServeHTTP)
		r.Get("/api/sync/replicas", replicaH.Get)
		r.Post("/api/sync/replicas", replicaH.Post)
		r.Get("/api/sync/replica-keys", replicaH.KeysGet)
		r.Post("/api/sync/replica-keys", replicaH.KeysPost)
		r.Delete("/api/sync/replica-keys", replicaH.KeysDelete)
		// Vocabulary builder: its own keyset-paged endpoint, not a replica kind.
		r.Get("/api/sync/vocabulary", vocabularyH.ServeHTTP)
		r.Post("/api/sync/vocabulary", vocabularyH.ServeHTTP)
		r.Post("/api/storage/upload", storageH.Upload)
		r.Get("/api/storage/download", storageH.Download)
		r.Post("/api/storage/download", storageH.DownloadBatch)
		r.Get("/api/storage/list", storageH.List)
		r.Delete("/api/storage/delete", storageH.Delete)
		r.Get("/api/storage/stats", storageH.Stats)
		r.Delete("/api/storage/purge", storageH.Purge)
		r.Post("/api/deepl/translate", proxy.DeepLTranslate)
		r.Post("/api/yandex-translate", proxy.YandexTranslate)
		// Optional external services: AI assistance, Azure translation, Readest
		// Voice. Registered unconditionally so an unconfigured server explains
		// itself instead of 404ing.
		r.Post("/api/ai/chat", proxy.AIChat)
		r.Post("/api/ai/embed", proxy.AIEmbed)
		r.Post("/api/azure-translate", proxy.AzureTranslate)
		r.HandleFunc("/api/tts/readest", proxy.TTSNotConfigured)
		r.HandleFunc("/api/tts/readest/*", proxy.TTSNotConfigured)
		r.Get("/api/yandex-translate", proxy.YandexTranslate)
		r.HandleFunc("/api/tts/edge", proxy.EdgeTTS)
		// The client posts a JSON SearchRequest and reads a
		// {success,data,timestamp} envelope; GET with ?q= is kept for simple
		// link/plugin callers. Registering only GET made every client lookup
		// fail with 405.
		r.Post("/api/metadata/search", proxy.MetadataSearch)
		r.Get("/api/metadata/search", proxy.MetadataSearch)
		// OPDS catalogue browsing and the KOSync relay. Both fetch a URL the
		// caller names, so the SSRF guard in proxy/outbound.go is load-bearing.
		r.HandleFunc("/api/opds/proxy", opdsProxy.ServeHTTP)
		r.Post("/api/kosync", opdsProxy.KoSyncProxy)
	})

	// An explicit server instead of http.ListenAndServe so the timeouts are
	// deliberate. There is deliberately NO WriteTimeout: a book download
	// streams for as long as the file is large, and a write deadline would
	// cut the transfer off mid-file.
	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           r,
		ReadHeaderTimeout: 30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("server error: %v", err)
	}
}
