package storage

import (
	"context"
	"encoding/json"
	"log"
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
	// Signed, absolute URLs. Both properties are mandatory for the desktop app:
	// it uploads through a Rust reqwest client that rejects a relative URL, and
	// it sends NO Authorization header on that PUT.
	resp := map[string]string{
		"uploadUrl": h.blobURL(r, key, http.MethodPut),
	}
	if dl := h.fs.DownloadURL(key); dl != "" {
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
	// Refuse to sign a URL for a file that is not there.
	//
	// Without this the client gets a perfectly valid URL, then a 404 on the blob,
	// and retries 鈥?which is exactly what an account switch produces: the synced
	// book rows are visible but the bytes belong to the previous account's
	// namespace. A 404 here names the real problem instead of hiding it behind a
	// signed URL that cannot work.
	//
	// GetRange with length 0 reports existence without reading the file, so this
	// costs a stat rather than a download.
	if !h.blobExists(r, key) {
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
	if err := h.fs.Delete(r.Context(), key); err != nil {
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
		if err := h.fs.Delete(r.Context(), k); err != nil {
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
