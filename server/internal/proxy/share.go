package proxy

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"readestsync/internal/store"
)

// Book sharing.
//
// A share hands a book to someone without an account: the owner creates a token,
// a landing page reads the metadata, and the recipient downloads the file. The
// upstream implementation copies bytes into a shared object and returns presigned
// URLs from R2.
//
// There is no second object store here, so the share links point at this server's
// own blob endpoint, authorised by the same HMAC signature the storage layer
// already issues. That keeps one authorisation mechanism in the codebase instead
// of inventing a parallel one.
//
// Storage: in memory, deliberately. A share is a short-lived, low-value record
// (1-7 days, revocable), and putting it in the metadata schema would mean a
// migration for something whose whole point is to expire. The trade-off is
// explicit: shares do not survive a restart. That is documented here rather than
// discovered later.

// shareExpiryDays are the only durations the client offers.
var shareExpiryDays = map[int]bool{1: true, 3: true, 7: true}

// shareRecord is one share.
type shareRecord struct {
	Token     string
	UserID    string
	BookHash  string
	Title     string
	Author    string
	Format    string
	Size      int64
	CFI       string
	ExpiresAt time.Time
	CreatedAt time.Time
	RevokedAt *time.Time
	Downloads int
	// The file and cover keys are NOT stored: the client sends no filename, and the
	// naming rule depends on the storage backend that wrote the object, so the key
	// is resolved by probing candidates at download time (bookFileKeys). Storing a
	// guess is what made earlier share links 404.
}

// ShareStore holds the created shares.
type ShareStore struct {
	mu     sync.RWMutex
	byTok  map[string]*shareRecord
	signer func(userID, key, method string) (string, bool)
	// exists reports whether a key is present. It is what lets a share resolve the
	// book's real filename instead of guessing one.
	exists func(ctx context.Context, key string) bool
	// db persists shares. Nil keeps them in memory only, which is what the tests
	// use; production wires a real store so a restart does not break links.
	db store.ShareStore
}

// SetPersistence installs the durable backend.
//
// Without it a restart forgets every share, and a link already handed to someone
// cannot be reissued. The in-memory map stays as a read cache: the landing page is
// public and may be hit repeatedly.
func (s *ShareStore) SetPersistence(db store.ShareStore) { s.db = db }

// NewShareStore builds the store. signer is the storage layer's URL signer: it
// returns an absolute signed URL for (owner, key, method).
func NewShareStore(signer func(userID, key, method string) (string, bool)) *ShareStore {
	return &ShareStore{byTok: map[string]*shareRecord{}, signer: signer}
}

// SetExistenceCheck installs the key probe.
//
// Without it the store falls back to the first candidate key, which is right for
// the common case but cannot recover from a client that named the file
// differently.
func (s *ShareStore) SetExistenceCheck(fn func(ctx context.Context, key string) bool) {
	s.exists = fn
}

// resolveKey returns the first candidate that exists, or the first candidate when
// no probe is configured (so signing still yields a URL rather than nothing).
func (s *ShareStore) resolveKey(ctx context.Context, candidates []string) (string, bool) {
	if len(candidates) == 0 {
		return "", false
	}
	if s.exists == nil {
		return candidates[0], true
	}
	for _, key := range candidates {
		if s.exists(ctx, key) {
			return key, true
		}
	}
	return "", false
}

// newShareToken returns an unguessable share token.
//
// 16 random bytes: a share URL is the only credential a recipient has, so it must
// not be enumerable. It is also the reason revoke exists 鈥?the link cannot be
// "logged out of".
func newShareToken() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// ShareCreate serves POST /api/share/create.
func (s *ShareStore) ShareCreate(w http.ResponseWriter, r *http.Request) {
	uid := currentUserID(r)
	if uid == "" {
		writeAPIError(w, http.StatusForbidden, "AUTH", "not authenticated")
		return
	}
	var body struct {
		BookHash       string `json:"bookHash"`
		ExpirationDays int    `json:"expirationDays"`
		Title          string `json:"title"`
		Author         string `json:"author"`
		Format         string `json:"format"`
		CFI            string `json:"cfi"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&body); err != nil {
		writeAPIError(w, http.StatusBadRequest, "VALIDATION", "invalid JSON body")
		return
	}
	if strings.TrimSpace(body.BookHash) == "" {
		writeAPIError(w, http.StatusBadRequest, "VALIDATION", "bookHash is required")
		return
	}
	// The client only offers 1/3/7 days; anything else would create a share whose
	// lifetime the UI cannot express.
	if !shareExpiryDays[body.ExpirationDays] {
		writeAPIError(w, http.StatusBadRequest, "VALIDATION", "expirationDays must be 1, 3 or 7")
		return
	}
	token, err := newShareToken()
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "SERVER", "could not create a share")
		return
	}
	now := time.Now().UTC()
	rec := &shareRecord{
		Token:     token,
		UserID:    uid,
		BookHash:  body.BookHash,
		Title:     body.Title,
		Author:    body.Author,
		Format:    body.Format,
		CFI:       body.CFI,
		CreatedAt: now,
		ExpiresAt: now.Add(time.Duration(body.ExpirationDays) * 24 * time.Hour),
		// The key is resolved lazily from the book hash, title and format: the
		// client does not send a filename, and guessing one produces a signed URL
		// that always 404s.
	}
	// Persist first: a share that answers the client but is not durable would be
	// lost on the next restart, and the link is already in the recipient's hands.
	if s.db != nil {
		if err := s.db.CreateShare(r.Context(), store.ShareRow{
			Token:     token,
			UserID:    uid,
			BookHash:  body.BookHash,
			Title:     body.Title,
			Author:    body.Author,
			Format:    body.Format,
			CFI:       body.CFI,
			CreatedAt: now.Format(time.RFC3339),
			ExpiresAt: rec.ExpiresAt.Format(time.RFC3339),
		}); err != nil {
			writeAPIError(w, http.StatusInternalServerError, "SERVER", "could not save the share")
			return
		}
	}
	s.mu.Lock()
	s.byTok[token] = rec
	s.mu.Unlock()

	writeJSON(w, map[string]interface{}{
		"token": token,
		// An absolute URL: the client displays this string verbatim as the share
		// link, so a path-only value ("/s/abc") is useless to the recipient 鈥?they
		// would paste a path with no host. Falls back to the relative form only
		// when no origin is configured, where nothing better is possible.
		"url":       sharePublicURL(token),
		"expiresAt": rec.ExpiresAt.Format(time.RFC3339),
	})
}

// sharePublicURL builds the share link a recipient can open.
var sharePublicURL = func(token string) string { return "/s/" + token }

// SetSharePublicBase configures the origin share links are built on.
func SetSharePublicBase(base string) {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" {
		return
	}
	sharePublicURL = func(token string) string { return base + "/s/" + token }
}

// hasCover reports whether the book's cover image is present.
//
// Probed rather than assumed: a share created for a book without a cover must not
// advertise one, or the landing page renders a broken image.
func (s *ShareStore) hasCover(r *http.Request, rec *shareRecord) bool {
	_, found := s.resolveKey(r.Context(), bookCoverKeys(rec.UserID, rec.BookHash))
	return found
}

// Share revoke/create/list dispatch. The client uses several fixed sub-paths, so
// a router handles them rather than one handler branching on a prefix.
func (s *ShareStore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/share")
	path = strings.Trim(path, "/")
	switch {
	case path == "create" && r.Method == http.MethodPost:
		s.ShareCreate(w, r)
	case path == "list" && r.Method == http.MethodGet:
		s.shareList(w, r)
	case strings.HasSuffix(path, "/revoke") && r.Method == http.MethodPost:
		s.shareRevoke(w, r, strings.TrimSuffix(path, "/revoke"))
	case strings.HasSuffix(path, "/download") && r.Method == http.MethodGet:
		s.shareDownload(w, r, strings.TrimSuffix(path, "/download"))
	case strings.HasSuffix(path, "/download/confirm") && r.Method == http.MethodPost:
		s.shareConfirmDownload(w, r, strings.TrimSuffix(path, "/download/confirm"))
	case strings.HasSuffix(path, "/cover") && r.Method == http.MethodGet:
		s.shareCover(w, r, strings.TrimSuffix(path, "/cover"))
	case strings.HasSuffix(path, "/import") && r.Method == http.MethodPost:
		// Import copies bytes server-side upstream; here the recipient's client
		// downloads from the share URL instead, so the copy is unnecessary.
		writeAPIError(w, http.StatusNotImplemented, "VALIDATION",
			"importing a shared book needs a second object store; download the file instead")
	case path != "" && r.Method == http.MethodGet:
		s.shareMetadata(w, r, path)
	default:
		w.Header().Set("Allow", "GET, POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// shareMetadata serves GET /api/share/<token>.
func (s *ShareStore) shareMetadata(w http.ResponseWriter, r *http.Request, token string) {
	rec, ok := s.lookup(token)
	if !ok {
		writeAPIError(w, http.StatusNotFound, "VALIDATION", "share not found")
		return
	}
	// Owner-only fields are added only for the owner, mirroring upstream: a
	// recipient must not learn the book hash or the owner's account id. An
	// anonymous reader has no account id at all, so the comparison below is the
	// whole gate 鈥?an empty id can never match a real owner.
	viewerID := currentUserID(r)
	isOwner := viewerID != "" && viewerID == rec.UserID
	out := map[string]interface{}{
		"title":         rec.Title,
		"author":        nullIfEmpty(rec.Author),
		"format":        rec.Format,
		"size":          rec.Size,
		"expiresAt":     rec.ExpiresAt.Format(time.RFC3339),
		"hasCover":      s.hasCover(r, rec),
		"hasCfi":        rec.CFI != "",
		"downloadCount": rec.Downloads,
	}
	if isOwner {
		out["token"] = rec.Token
		out["bookHash"] = rec.BookHash
		out["createdAt"] = rec.CreatedAt.Format(time.RFC3339)
		if rec.RevokedAt != nil {
			out["revokedAt"] = rec.RevokedAt.Format(time.RFC3339)
		} else {
			out["revokedAt"] = nil
		}
	}
	writeJSON(w, out)
}

// shareRevoke serves POST /api/share/<token>/revoke.
func (s *ShareStore) shareRevoke(w http.ResponseWriter, r *http.Request, token string) {
	rec, ok := s.lookup(token)
	if !ok {
		writeAPIError(w, http.StatusNotFound, "VALIDATION", "share not found")
		return
	}
	if currentUserID(r) != rec.UserID {
		// 404 rather than 403: confirming that someone else's token exists would
		// make tokens enumerable. An empty id (anonymous) lands here too.
		writeAPIError(w, http.StatusNotFound, "VALIDATION", "share not found")
		return
	}
	now := time.Now().UTC()
	if s.db != nil {
		if err := s.db.RevokeShare(r.Context(), rec.UserID, token, now.Format(time.RFC3339)); err != nil {
			writeAPIError(w, http.StatusInternalServerError, "SERVER", "could not revoke the share")
			return
		}
	}
	s.mu.Lock()
	if rec.RevokedAt == nil {
		rec.RevokedAt = &now
	}
	s.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

// shareList serves GET /api/share/list.
func (s *ShareStore) shareList(w http.ResponseWriter, r *http.Request) {
	uid := currentUserID(r)
	if uid == "" {
		writeAPIError(w, http.StatusForbidden, "AUTH", "not authenticated")
		return
	}
	// Read from the database when available: the in-memory map only holds shares
	// this process has seen, so a restart would otherwise show an empty list even
	// though the links still work.
	var records []*shareRecord
	if s.db != nil {
		rows, err := s.db.ListShares(r.Context(), uid)
		if err != nil {
			writeAPIError(w, http.StatusInternalServerError, "SERVER", "could not list shares")
			return
		}
		for i := range rows {
			records = append(records, recordFromRow(&rows[i]))
		}
	} else {
		s.mu.RLock()
		for _, rec := range s.byTok {
			if rec.UserID == uid {
				records = append(records, rec)
			}
		}
		s.mu.RUnlock()
	}

	shares := make([]interface{}, 0, len(records))
	for _, rec := range records {
		item := map[string]interface{}{
			"token":         rec.Token,
			"bookHash":      rec.BookHash,
			"title":         rec.Title,
			"author":        nullIfEmpty(rec.Author),
			"format":        rec.Format,
			"size":          rec.Size,
			"expiresAt":     rec.ExpiresAt.Format(time.RFC3339),
			"createdAt":     rec.CreatedAt.Format(time.RFC3339),
			"hasCover":      s.hasCover(r, rec),
			"hasCfi":        rec.CFI != "",
			"downloadCount": rec.Downloads,
			"revokedAt":     nil,
		}
		if rec.RevokedAt != nil {
			item["revokedAt"] = rec.RevokedAt.Format(time.RFC3339)
		}
		shares = append(shares, item)
	}
	// The client pages with `nextCursor`; this store is small enough to return in
	// one page, and null means "no more".
	writeJSON(w, map[string]interface{}{"shares": shares, "nextCursor": nil})
}

// shareDownload serves GET /api/share/<token>/download.
func (s *ShareStore) shareDownload(w http.ResponseWriter, r *http.Request, token string) {
	rec, ok := s.lookup(token)
	if !ok {
		writeAPIError(w, http.StatusNotFound, "VALIDATION", "share not found")
		return
	}
	if s.signer == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "SERVER", "file storage is not configured")
		return
	}
	// Resolve the real key: the client sends no filename, and the naming rule
	// depends on the storage backend that wrote the object.
	key, found := s.resolveKey(r.Context(), bookFileKeys(rec.UserID, rec.BookHash, rec.Title, rec.Format))
	if !found {
		writeAPIError(w, http.StatusNotFound, "VALIDATION",
			"the book file for this share is missing from storage")
		return
	}
	url, ok := s.signer(rec.UserID, key, http.MethodGet)
	if !ok {
		writeAPIError(w, http.StatusInternalServerError, "SERVER", "could not sign the download")
		return
	}
	s.mu.Lock()
	rec.Downloads++
	s.mu.Unlock()
	// Persist the count too, so the owner's list survives a restart.
	if s.db != nil {
		_ = s.db.IncrementShareDownloads(r.Context(), rec.Token)
	}
	writeJSON(w, map[string]interface{}{"downloadUrl": url})
}

// shareCover serves GET /api/share/<token>/cover.
func (s *ShareStore) shareCover(w http.ResponseWriter, r *http.Request, token string) {
	rec, ok := s.lookup(token)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if s.signer == nil {
		http.NotFound(w, r)
		return
	}
	key, found := s.resolveKey(r.Context(), bookCoverKeys(rec.UserID, rec.BookHash))
	if !found {
		http.NotFound(w, r)
		return
	}
	url, ok := s.signer(rec.UserID, key, http.MethodGet)
	if !ok {
		http.NotFound(w, r)
		return
	}
	// The client renders this as an image source, so a redirect is enough and
	// avoids streaming through this handler.
	http.Redirect(w, r, url, http.StatusTemporaryRedirect)
}

// shareConfirmDownload serves POST /api/share/<token>/download/confirm.
//
// Analytics only: the client fires it best-effort and ignores failures.
func (s *ShareStore) shareConfirmDownload(w http.ResponseWriter, r *http.Request, token string) {
	if _, ok := s.lookup(token); !ok {
		writeAPIError(w, http.StatusNotFound, "VALIDATION", "share not found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// lookup returns a live share, treating expired and revoked shares as absent.
//
// The in-memory map is a cache in front of the database, so a process restart
// repopulates on first access instead of losing the link.
func (s *ShareStore) lookup(token string) (*shareRecord, bool) {
	if token == "" {
		return nil, false
	}
	s.mu.RLock()
	rec, ok := s.byTok[token]
	s.mu.RUnlock()

	if !ok && s.db != nil {
		row, err := s.db.GetShare(context.Background(), token)
		if err != nil || row == nil {
			return nil, false
		}
		rec = recordFromRow(row)
		s.mu.Lock()
		s.byTok[token] = rec
		s.mu.Unlock()
		ok = true
	}
	if !ok || rec.RevokedAt != nil || time.Now().UTC().After(rec.ExpiresAt) {
		return nil, false
	}
	return rec, true
}

// recordFromRow converts a stored share into the in-memory shape.
func recordFromRow(row *store.ShareRow) *shareRecord {
	rec := &shareRecord{
		Token:     row.Token,
		UserID:    row.UserID,
		BookHash:  row.BookHash,
		Title:     row.Title,
		Author:    row.Author,
		Format:    row.Format,
		CFI:       row.CFI,
		Downloads: int(row.Downloads),
	}
	if t, err := time.Parse(time.RFC3339, row.CreatedAt); err == nil {
		rec.CreatedAt = t
	}
	if t, err := time.Parse(time.RFC3339, row.ExpiresAt); err == nil {
		rec.ExpiresAt = t
	}
	if row.RevokedAt != "" {
		if t, err := time.Parse(time.RFC3339, row.RevokedAt); err == nil {
			rec.RevokedAt = &t
		}
	}
	return rec
}

func nullIfEmpty(s string) interface{} {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return s
}
