package storage

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"log"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"readestsync/internal/auth"
	"readestsync/internal/middleware"
	"readestsync/internal/store"
)

type StorageHandler struct {
	ms         store.MetadataStore
	fs         store.FileStore
	quotaBytes int64
	// publicBaseURL, when set, is used verbatim as the origin of storage URLs.
	publicBaseURL string
	// signingKey authorises blob GET/PUT without a bearer token 鈥?see signing.go.
	signingKey []byte
	// fingerprints records each uploaded book's content digest so the same bytes
	// are not stored twice under different book hashes. Nil disables the check.
	fingerprints store.BookFingerprintStore
	// cdnOrigin, when set, makes blob GETs redirect there instead of streaming
	// through this process. cdnPrefix is the S3 object prefix the CDN path needs.
	cdnOrigin string
	cdnPrefix string
	// aliases records the mapping between the readable key a client uses and the
	// opaque name an object is actually stored under. Nil, or opaqueNames false,
	// keeps the original behaviour: the object name is the client's own path.
	aliases     store.StorageAliasStore
	opaqueNames bool

	usageMu    sync.Mutex
	usageCache map[string]usageEntry
}

// usageEntry is a cached quota measurement together with the time it was
// taken.
type usageEntry struct {
	used int64
	at   time.Time
}

// usageCacheTTL bounds how stale a cached quota measurement may be. The
// quota check runs on every upload, and measuring the usage means listing
// the whole user tree 鈥?O(files) per upload, which made a batch upload walk
// the tree once per book. A short-lived cache turns that into an O(1)
// lookup; the cost is that a user may exceed the soft quota by at most what
// they upload within the TTL.
const usageCacheTTL = 5 * time.Second

func NewStorageHandler(ms store.MetadataStore, fs store.FileStore, quotaBytes int64, publicBaseURL, jwtSecret string) *StorageHandler {
	if quotaBytes <= 0 {
		quotaBytes = 1 << 60
	}
	return &StorageHandler{
		ms:            ms,
		fs:            fs,
		quotaBytes:    quotaBytes,
		publicBaseURL: strings.TrimRight(publicBaseURL, "/"),
		signingKey:    newSigningKey(jwtSecret),
		usageCache:    make(map[string]usageEntry),
	}
}

// AttachFingerprintStore enables content-based duplicate detection for uploads.
func (h *StorageHandler) AttachFingerprintStore(s store.BookFingerprintStore) {
	h.fingerprints = s
}

// AttachStorageAliases turns on opaque object names.
//
// With this on, an uploaded object is written under a random name inside its
// book directory and the readable path the client sent is kept in the alias
// table. The client keeps working with the readable path — it never sees the
// random one — so nothing on that side changes.
//
// What it buys: the object store no longer carries book titles in its keys or in
// the URLs the CDN serves, and no filename has to survive URL escaping. What it
// costs: one extra lookup per read, and an alias row per object.
//
// A nil store leaves the feature off regardless of the flag, so a deployment
// whose backend has no alias table keeps the old behaviour instead of failing.
func (h *StorageHandler) AttachStorageAliases(s store.StorageAliasStore, enabled bool) {
	h.aliases = s
	h.opaqueNames = enabled && s != nil
}

// opaqueKeyFor derives the object name for a logical key: same directory, random
// filename with the original extension kept.
//
// The extension is kept on purpose. It is not a secret — the client already knows
// it — and losing it would make the object store's own listings and any debugging
// tool unable to tell an epub from a cover.
func (h *StorageHandler) opaqueKeyFor(logicalKey string) string {
	dir, name := logicalKey, ""
	if i := strings.LastIndex(logicalKey, "/"); i >= 0 {
		dir, name = logicalKey[:i], logicalKey[i+1:]
	}
	ext := ""
	if i := strings.LastIndex(name, "."); i > 0 {
		ext = name[i:]
	}
	return dir + "/" + uuidName() + ext
}

// uuidName returns a random 32-hex identifier. Random, not derived from the
// original name: a hash of the title would still confirm a guessed title.
func uuidName() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand does not fail in practice; fall back to time so an upload
		// still gets a unique-enough name rather than an empty one.
		now := time.Now().UnixNano()
		binary.BigEndian.PutUint64(b[:8], uint64(now))
		binary.BigEndian.PutUint64(b[8:], uint64(now)^0x9e3779b97f4a7c15)
	}
	return hex.EncodeToString(b[:])
}

// physicalKey resolves a logical key to where the object actually lives.
//
// An account with no alias for this key gets the key back unchanged: files
// uploaded before the feature was switched on, and books synced from a deployment
// that never enabled it, both live under their own names.
func (h *StorageHandler) physicalKey(ctx context.Context, uid, logicalKey string) string {
	if !h.opaqueNames || h.aliases == nil {
		return logicalKey
	}
	physical, err := h.aliases.ResolveStorageAlias(ctx, uid, logicalKey)
	if err != nil || physical == "" {
		return logicalKey
	}
	return physical
}

// AttachCDNOrigin makes blob GETs redirect to a CDN that serves the same objects.
//
// `origin` is the CDN base (e.g. https://kodo.example.com) and `prefix` is the
// S3 object prefix, which the CDN path must include to address the same object.
// The signature check still happens here — this only moves the byte transfer
// off this process. An empty origin keeps the old stream-through behaviour.
func (h *StorageHandler) AttachCDNOrigin(origin, prefix string) {
	h.cdnOrigin = strings.TrimRight(strings.TrimSpace(origin), "/")
	h.cdnPrefix = strings.TrimPrefix(strings.TrimSpace(prefix), "/")
	if h.cdnPrefix != "" && !strings.HasSuffix(h.cdnPrefix, "/") {
		h.cdnPrefix += "/"
	}
}

// cdnURL returns the CDN address for a key, or "" when no CDN is configured.
func (h *StorageHandler) cdnURL(key string) string {
	if h.cdnOrigin == "" {
		return ""
	}
	// Path segments must be escaped per segment: a book key contains a title with
	// spaces and CJK characters, and escaping the whole thing would also escape
	// the slashes that make up the object path.
	segs := strings.Split(h.cdnPrefix+key, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return h.cdnOrigin + "/" + strings.Join(segs, "/")
}

// logf is a thin wrapper so fingerprint.go does not import log directly.
func logf(format string, args ...interface{}) { log.Printf(format, args...) }

// POST /api/storage/upload  body {"fileName","fileSize","bookHash?","replicaKind?","replicaId?","temp?","media?"}
func (h *StorageHandler) Upload(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserID(r)
	var body struct {
		FileName    string `json:"fileName"`
		FileSize    int64  `json:"fileSize"`
		BookHash    string `json:"bookHash"`
		ReplicaKind string `json:"replicaKind"`
		ReplicaID   string `json:"replicaId"`
		Temp        bool   `json:"temp"`
		Media       string `json:"media"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, `{"error":"bad request","code":"VALIDATION"}`, http.StatusBadRequest)
		return
	}
	key := buildKey(uid, body)

	// With opaque names on, the object is written under a random name and the
	// readable key is remembered. The signed URLs below therefore point at the
	// physical key; every later read arrives with the logical one and is resolved
	// in BlobGet.
	writeKey := key
	if h.opaqueNames && h.aliases != nil {
		// Re-upload of a file that is already stored must reuse its existing
		// object, not mint a fresh name.
		//
		// The client re-uploads whenever its local `uploadedAt` marker is stale —
		// after an account switch, or on any retry. BlobPut's idempotency check
		// keys off the PUT target, so a new UUID each time means that check never
		// fires: every retry writes another copy, the old ones are never removed,
		// and the account's quota fills with duplicates until writes start failing
		// with QUOTA_EXCEEDED. That is exactly the "starts uploading, then fails"
		// symptom.
		//
		// Reusing the same target also keeps BlobPut's short-circuit working: same
		// key and same size answers 200 without touching storage.
		if existing, err := h.aliases.ResolveStorageAlias(r.Context(), uid, key); err == nil && existing != "" {
			if body.FileSize <= 0 || h.blobHasSize(r, existing, body.FileSize) {
				writeKey = existing
			}
		}
		if writeKey == key {
			writeKey = h.opaqueKeyFor(key)
			// Record before answering: a PUT that starts immediately must already
			// be resolvable, otherwise the follow-up GET races the alias row.
			if err := h.aliases.SaveStorageAlias(r.Context(), uid, key, writeKey); err != nil {
				slog.Error("storage: record alias", "user_id", uid, "key", key, "error", err)
				writeError(w, err)
				return
			}
		}
	}

	// Signed, absolute URLs. Both properties are mandatory for the desktop app:
	// it uploads through a Rust reqwest client that rejects a relative URL, and
	// it sends NO Authorization header on that PUT.
	resp := map[string]string{
		"uploadUrl": h.blobURL(r, writeKey, http.MethodPut),
	}
	if dl := h.fs.DownloadURL(writeKey); dl != "" {
		// The download URL is the one the client keeps. It must address the
		// logical key, because that is what the client asks for later.
		resp["downloadUrl"] = h.blobURL(r, key, http.MethodGet)
	}
	writeJSON(w, resp)
}

// absoluteURL turns a path-only storage URL into an absolute one.
//
// The origin is taken from the incoming request when the operator has not
// pinned PUBLIC_BASE_URL, and from that setting otherwise: a reverse proxy
// terminates TLS, so the forwarded proto/host is what the client will actually
// use.
func (h *StorageHandler) absoluteURL(r *http.Request, raw string) string {
	if raw == "" || strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
		return raw
	}
	base := h.publicBaseURL
	if base == "" {
		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		}
		if proto := r.Header.Get("X-Forwarded-Proto"); proto != "" {
			scheme = strings.Split(proto, ",")[0]
		}
		host := r.Host
		if fwd := r.Header.Get("X-Forwarded-Host"); fwd != "" {
			host = strings.Split(fwd, ",")[0]
		}
		base = scheme + "://" + host
	}
	base = strings.TrimRight(base, "/")
	if strings.HasPrefix(raw, "/") {
		return base + raw
	}
	return base + "/" + raw
}

// buildKey maps an upload request to its storage key.
//
// The Readest client always sends a fully-formed cloud file path in FileName,
// identical to the "cfp" it later uses to build download keys (uid + "/" + cfp):
//
//	book/cover uploads: fileName = Readest/Books/<hash>/<file>
//	replica uploads:    fileName = Readest/Replicas/<kind>/<id>/<file>
//
// So the stored key MUST be uid + "/" + FileName verbatim. Any prefix rewriting
// here (e.g. the old uid/books/<hash>/<fileName> layout) silently breaks every
// download: the client looks up uid/Readest/Books/<hash>/<file> and gets a 404.
func buildKey(uid string, body struct {
	FileName    string `json:"fileName"`
	FileSize    int64  `json:"fileSize"`
	BookHash    string `json:"bookHash"`
	ReplicaKind string `json:"replicaKind"`
	ReplicaID   string `json:"replicaId"`
	Temp        bool   `json:"temp"`
	Media       string `json:"media"`
}) string {
	if body.ReplicaKind != "" && body.ReplicaID != "" {
		return uid + "/" + body.FileName
	}
	if body.BookHash != "" {
		return uid + "/" + body.FileName
	}
	if body.Temp {
		return uid + "/temp/" + body.FileName
	}
	return uid + "/files/" + body.FileName
}

// GET /api/storage/download?fileKey=
func (h *StorageHandler) Download(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("fileKey")
	if key == "" {
		http.Error(w, `{"error":"missing fileKey","code":"VALIDATION"}`, http.StatusBadRequest)
		return
	}
	// Existence is checked on the stored name, but the signed URL is built from
	// the logical one: that is what the client will keep and re-request, and
	// BlobGet resolves it again. Signing the physical name would work too, but it
	// would leak the opaque name into client state and break the moment the alias
	// is recreated.
	stored := h.physicalKey(r.Context(), middleware.UserID(r), key)
	// Refuse to sign a URL for a file that is not there.
	//
	// Without this the client gets a perfectly valid URL, then a 404 on the blob,
	// and retries — which is exactly what an account switch produces: the synced
	// book rows are visible but the bytes belong to the previous account's
	// namespace. A 404 here names the real problem instead of hiding it behind a
	// signed URL that cannot work.
	//
	// GetRange with length 0 reports existence without reading the file, so this
	// costs a stat rather than a download.
	if !h.blobExists(r, stored) {
		http.Error(w, `{"error":"file not found","code":"NOT_FOUND"}`, http.StatusNotFound)
		return
	}
	writeJSON(w, map[string]string{"downloadUrl": h.blobURL(r, key, http.MethodGet)})
}

// blobExists reports whether a stored object exists.
//
// A ranged read of zero bytes is used deliberately: it is the one operation every
// backend already implements that answers "present?" without transferring the
// body, and it keeps the FileStore interface free of a method only this check
// would use.
func (h *StorageHandler) blobExists(r *http.Request, key string) bool {
	rc, _, err := h.fs.GetRange(r.Context(), key, 0, 0)
	if err != nil {
		return false
	}
	_ = rc.Close()
	return true
}

// ObjectExists reports whether a stored object exists.
//
// Public counterpart of blobExists for callers that hold no *http.Request — the
// share store resolves a book's filename by probing candidates, and it must ask
// the storage layer rather than assume.
func (h *StorageHandler) ObjectExists(ctx context.Context, key string) bool {
	rc, _, err := h.fs.GetRange(ctx, key, 0, 0)
	if err != nil {
		return false
	}
	_ = rc.Close()
	return true
}

// blobHasSize reports whether a stored object exists with exactly this size.
//
// Size, not just presence: a same-key upload of a different length is a different
// file (a re-export, another edition) and must be written rather than discarded.
func (h *StorageHandler) blobHasSize(r *http.Request, key string, size int64) bool {
	rc, total, err := h.fs.GetRange(r.Context(), key, 0, 0)
	if err != nil {
		return false
	}
	_ = rc.Close()
	return total == size
}

// POST /api/storage/download  body {"fileKeys":[...]}
func (h *StorageHandler) DownloadBatch(w http.ResponseWriter, r *http.Request) {
	var body struct {
		FileKeys []string `json:"fileKeys"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, `{"error":"bad request","code":"VALIDATION"}`, http.StatusBadRequest)
		return
	}
	out := make(map[string]string, len(body.FileKeys))
	for _, k := range body.FileKeys {
		if !validUserKey(middleware.UserID(r), k) {
			continue
		}
		// Same rule as the single download: a key with no object behind it is
		// omitted rather than signed. The caller sees a shorter map and can tell
		// "not on this account" from "signed but broken".
		if !h.blobExists(r, k) {
			continue
		}
		out[k] = h.blobURL(r, k, http.MethodGet)
	}
	writeJSON(w, map[string]interface{}{"downloadUrls": out})
}

// GET /api/storage/list
func (h *StorageHandler) List(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserID(r)
	q := r.URL.Query()
	page, _ := strconv.Atoi(q.Get("page"))
	if page < 1 {
		page = 1
	}
	pageSize, _ := strconv.Atoi(q.Get("pageSize"))
	if pageSize < 1 {
		pageSize = 50
	}
	sortBy := q.Get("sortBy")
	if sortBy == "" {
		sortBy = "key"
	}
	sortOrder := q.Get("sortOrder")
	if sortOrder == "" {
		sortOrder = "asc"
	}
	bookHash := q.Get("bookHash")
	search := q.Get("search")

	all, err := h.fs.List(uid + "/")
	if err != nil {
		writeError(w, err)
		return
	}
	// Map the names on disk back to the names the client knows, BEFORE filtering
	// and sorting: `search` looks for a book title, and an opaque object name
	// carries none. Objects stored before the feature was switched on have no
	// alias and keep their own name.
	if h.opaqueNames && h.aliases != nil {
		for i := range all {
			if logical, err := h.aliases.ReverseStorageAlias(r.Context(), uid, all[i].Key); err == nil && logical != "" {
				all[i].Key = logical
			}
		}
	}
	// filter
	filtered := make([]store.FileMeta, 0, len(all))
	for _, f := range all {
		if bookHash != "" {
			matched := strings.Contains(f.Key, "/Readest/Books/"+bookHash+"/") ||
				strings.Contains(f.Key, "/books/"+bookHash+"/")
			if !matched {
				continue
			}
		}
		if search != "" && !strings.Contains(f.Key, search) {
			continue
		}
		filtered = append(filtered, f)
	}
	// sort
	sortFiles(filtered, sortBy, sortOrder)
	total := len(filtered)
	totalPages := (total + pageSize - 1) / pageSize
	if totalPages < 1 {
		totalPages = 1
	}
	start := (page - 1) * pageSize
	if start > total {
		start = total
	}
	end := start + pageSize
	if end > total {
		end = total
	}
	pageItems := filtered[start:end]

	files := make([]map[string]interface{}, 0, len(pageItems))
	for _, f := range pageItems {
		bh := bookHashFromKey(f.Key)
		rk, rid := replicaInfoFromKey(f.Key)
		files = append(files, map[string]interface{}{
			"file_key":     f.Key,
			"file_size":    f.Size,
			"book_hash":    bh,
			"replica_kind": rk,
			"replica_id":   rid,
			"created_at":   f.UpdatedAt,
			"updated_at":   f.UpdatedAt,
		})
	}
	writeJSON(w, map[string]interface{}{
		"files":      files,
		"total":      total,
		"page":       page,
		"pageSize":   pageSize,
		"totalPages": totalPages,
	})
}

// computeUsage sums the stored bytes of a user. Shared by Stats and the quota
// enforcement in BlobPut.
//
// The measurement itself lists the whole user tree, so the result is cached
// for a few seconds: BlobPut asks for it on every single upload, and without
// the cache a batch upload walked the entire tree once per book.
// quotaFor returns the allowance for the caller.
//
// The plan comes from the VERIFIED token's claim, which the server itself issued,
// so a user cannot raise their own limit by editing a header. When no plan is
// present (an old token) the configured default applies.
func (h *StorageHandler) quotaFor(r *http.Request) int64 {
	plan := ""
	if claims := auth.ClaimsFrom(r); claims != nil {
		plan = claims.Plan
	}
	q := auth.PlanQuota(plan)
	if q <= 0 {
		// A plan with no allowance (purchase without a grant) falls back to the
		// deployment default rather than rejecting every upload.
		return h.quotaBytes
	}
	return q
}

// Usage reports the bytes an account stores. It is the public entry point for
// callers outside this package (the login path stamps it into the token, because
// the client reads the quota bar from the token rather than from an endpoint).
func (h *StorageHandler) Usage(ctx context.Context, uid string) (int64, error) {
	return h.computeUsage(ctx, uid)
}

func (h *StorageHandler) computeUsage(ctx context.Context, uid string) (int64, error) {
	h.usageMu.Lock()
	if entry, ok := h.usageCache[uid]; ok && time.Since(entry.at) < usageCacheTTL {
		h.usageMu.Unlock()
		return entry.used, nil
	}
	h.usageMu.Unlock()

	all, err := h.fs.List(uid + "/")
	if err != nil {
		return 0, err
	}
	usage := sumSizes(all)

	h.usageMu.Lock()
	h.usageCache[uid] = usageEntry{used: usage, at: time.Now()}
	h.usageMu.Unlock()
	return usage, nil
}

// sumSizes adds up the size of every listed file.
func sumSizes(all []store.FileMeta) int64 {
	var usage int64
	for _, f := range all {
		usage += f.Size
	}
	return usage
}

// invalidateUsage drops the cached quota measurement of a user, so a delete
// is reflected in the next quota check instead of after the cache expires.
func (h *StorageHandler) invalidateUsage(uid string) {
	h.usageMu.Lock()
	delete(h.usageCache, uid)
	h.usageMu.Unlock()
}

// addCachedUsage folds newly stored bytes into the cached quota measurement,
// so consecutive uploads inside the cache window are checked against the
// real usage. A cache miss is left alone: the next measurement reads the
// tree anyway.
func (h *StorageHandler) addCachedUsage(uid string, size int64) {
	if size <= 0 {
		return
	}
	h.usageMu.Lock()
	if entry, ok := h.usageCache[uid]; ok {
		h.usageCache[uid] = usageEntry{used: entry.used + size, at: time.Now()}
	}
	h.usageMu.Unlock()
}

// GET /api/storage/stats
func (h *StorageHandler) Stats(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserID(r)
	all, err := h.fs.List(uid + "/")
	if err != nil {
		writeError(w, err)
		return
	}
	// The stats page reports the exact usage, so it measures the tree
	// directly instead of using the cached value the quota check reads.
	usage := sumSizes(all)
	byBook := map[string]struct {
		FileCount int64
		TotalSize int64
	}{}
	for _, f := range all {
		bh := bookHashFromKey(f.Key)
		key := ""
		if bh != nil {
			key = *bh
		}
		e := byBook[key]
		e.FileCount++
		e.TotalSize += f.Size
		byBook[key] = e
	}
	// The quota the client displays comes from the token, so the figure reported
	// here must be the same one uploads are enforced against 鈥?otherwise the bar
	// and the rejection disagree.
	quota := h.quotaFor(r)
	// Rounded to two decimals, but never down to a flat 0 while something is
	// stored: the client prints this verbatim ("0.07450820412486792%"), and a
	// truthful 0 next to a non-zero file count reads as a bug.
	pct := math.Round(float64(usage)/float64(quota)*10000) / 100
	if usage > 0 && pct == 0 {
		pct = 0.01
	}
	byBookArr := make([]map[string]interface{}, 0, len(byBook))
	for bh, v := range byBook {
		byBookArr = append(byBookArr, map[string]interface{}{
			"bookHash":  bh,
			"fileCount": v.FileCount,
			"totalSize": v.TotalSize,
		})
	}
	writeJSON(w, map[string]interface{}{
		"totalFiles":      len(all),
		"totalSize":       usage,
		"usage":           usage,
		"quota":           quota,
		"usagePercentage": pct,
		"byBookHash":      byBookArr,
	})
}

// DELETE /api/storage/delete?fileKey=
// deleteObject removes an object and its alias.
//
// The alias row is dropped even when the object was already gone: a leftover row
// would make a later upload of the same logical key resolve to a name nothing
// ever writes, and reads of it would 404 with a key that looks present.
func (h *StorageHandler) deleteObject(ctx context.Context, uid, key string) error {
	stored := h.physicalKey(ctx, uid, key)
	if err := h.fs.Delete(ctx, stored); err != nil {
		return err
	}
	if h.opaqueNames && h.aliases != nil && stored != key {
		if err := h.aliases.DeleteStorageAlias(ctx, uid, key); err != nil {
			slog.Warn("storage: drop alias", "user_id", uid, "key", key, "error", err)
		}
	}
	// The fingerprint row must go with the object it describes (it is recorded
	// under the physical key). A stale row would otherwise refuse re-uploading
	// the same bytes as a duplicate once the alias is recreated.
	if h.fingerprints != nil {
		if err := h.fingerprints.DeleteBookFingerprint(ctx, uid, stored); err != nil {
			slog.Warn("storage: drop fingerprint", "user_id", uid, "key", stored, "error", err)
		}
	}
	return nil
}

// DELETE /api/storage/delete?fileKey=
func (h *StorageHandler) Delete(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("fileKey")
	uid := middleware.UserID(r)
	if key == "" {
		http.Error(w, `{"error":"missing fileKey","code":"VALIDATION"}`, http.StatusBadRequest)
		return
	}
	// Scope deletes to the caller's own key space, mirroring BlobPut/BlobGet.
	if !validUserKey(uid, key) {
		http.Error(w, `{"error":"forbidden","code":"AUTH"}`, http.StatusForbidden)
		return
	}
	if err := h.deleteObject(r.Context(), uid, key); err != nil {
		writeError(w, err)
		return
	}
	h.invalidateUsage(uid)
	w.WriteHeader(http.StatusOK)
}

// DELETE /api/storage/purge  body {"fileKeys":[...]}
func (h *StorageHandler) Purge(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserID(r)
	var body struct {
		FileKeys []string `json:"fileKeys"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, `{"error":"bad request","code":"VALIDATION"}`, http.StatusBadRequest)
		return
	}
	success := make([]string, 0, len(body.FileKeys))
	failed := make([]map[string]string, 0)
	for _, k := range body.FileKeys {
		// Scope deletes to the caller's own key space, mirroring BlobPut/BlobGet.
		if !validUserKey(uid, k) {
			failed = append(failed, map[string]string{"fileKey": k, "error": "forbidden"})
			continue
		}
		if err := h.deleteObject(r.Context(), uid, k); err != nil {
			failed = append(failed, map[string]string{"fileKey": k, "error": err.Error()})
		} else {
			success = append(success, k)
		}
	}
	if len(success) > 0 {
		h.invalidateUsage(uid)
	}
	writeJSON(w, map[string]interface{}{
		"success":      success,
		"failed":       failed,
		"deletedCount": len(success),
		"failedCount":  len(failed),
	})
}
