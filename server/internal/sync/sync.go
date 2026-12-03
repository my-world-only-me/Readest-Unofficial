package sync

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"

	"readestsync/internal/middleware"
	"readestsync/internal/store"
)

// SyncHandler serves GET (pull) and POST (push) on /api/sync.
type SyncHandler struct {
	ms store.MetadataStore
}

func NewSyncHandler(ms store.MetadataStore) *SyncHandler {
	return &SyncHandler{ms: ms}
}

func (h *SyncHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		h.pull(w, r)
	case http.MethodPost:
		h.push(w, r)
	default:
		w.Header().Set("Allow", "GET, POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// pullParams is the parsed GET query string.
type pullParams struct {
	sinceMs  int64
	typ      string
	book     string
	metaHash string
	limit    int
}

// parsePullParams reads the same query surface as the official server:
// since (required), type, book, meta_hash and limit.
func parsePullParams(r *http.Request) (pullParams, bool, string) {
	q := r.URL.Query()
	raw := q.Get("since")
	if raw == "" {
		return pullParams{}, false, `"since" query parameter is required`
	}
	sinceMs, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || sinceMs < 0 {
		return pullParams{}, false, `invalid "since" timestamp`
	}
	p := pullParams{
		sinceMs:  sinceMs,
		typ:      q.Get("type"),
		book:     q.Get("book"),
		metaHash: q.Get("meta_hash"),
	}
	if rawLimit := q.Get("limit"); rawLimit != "" {
		n, err := strconv.Atoi(rawLimit)
		if err != nil || n < 1 {
			return pullParams{}, false, `invalid "limit" parameter`
		}
		p.limit = n
	}
	switch p.typ {
	case "", "books", "notes", "configs", "stats":
	default:
		return pullParams{}, false, `unknown type`
	}
	return p, true, ""
}

func (h *SyncHandler) pull(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserID(r)
	p, ok, msg := parsePullParams(r)
	if !ok {
		writeAPIError(w, http.StatusBadRequest, "VALIDATION", msg)
		return
	}
	ctx := r.Context()

	// One response object for every branch. Every section starts as an EMPTY
	// ARRAY rather than null, matching the official coshape: the client tells
	// "no changes" ([]) from "not requested" by which type it asked for, and a
	// null section has historically tripped stricter parsers (the Lua
	// koplugin's decoder in particular).
	out := &SyncResult{
		Books:     []json.RawMessage{},
		Notes:     []json.RawMessage{},
		Configs:   []json.RawMessage{},
		StatBooks: []store.StatBookRow{},
		StatPages: []store.StatPageRow{},
	}

	// No `type` means "everything", as on the official server. The previous
	// behaviour returned only books, so a client that asked for a full delta
	// silently never saw its configs or notes.
	if p.typ == "" {
		if err := h.fillBooks(ctx, uid, p, out); err != nil {
			writeError(w, err)
			return
		}
		if err := h.fillConfigs(ctx, uid, p, out); err != nil {
			writeError(w, err)
			return
		}
		if err := h.fillNotes(ctx, uid, p, out); err != nil {
			writeError(w, err)
			return
		}
		if err := h.fillStats(ctx, uid, p, out); err != nil {
			writeError(w, err)
			return
		}
	} else {
		var err error
		switch p.typ {
		case "books":
			err = h.fillBooks(ctx, uid, p, out)
		case "configs":
			err = h.fillConfigs(ctx, uid, p, out)
		case "notes":
			err = h.fillNotes(ctx, uid, p, out)
		case "stats":
			err = h.fillStats(ctx, uid, p, out)
		}
		if err != nil {
			writeError(w, err)
			return
		}
	}

	// ServerTimeMs is stamped as late as possible: the client measures its
	// clock gap from it, and a paged stats pull can take seconds, so a value
	// taken at query start would carry that lag into the sample.
	out.ServerTimeMs = nowMilli()
	writeJSON(w, out)
}

func (h *SyncHandler) fillBooks(ctx context.Context, uid string, p pullParams, out *SyncResult) error {
	// A client-driven paged pull passes `limit`; without one the response is a
	// single page of the default size, which is also what the official server
	// does for the non-paged path (it accumulates, but a self-hosted server has
	// no Worker response cap to work around).
	limit := p.limit
	if limit <= 0 {
		limit = defaultBooksPullLimit
	}
	rows, err := h.ms.PullBooks(ctx, uid, isoFromMs(p.sinceMs), limit, p.book, p.metaHash)
	if err != nil {
		return err
	}
	out.Books = make([]json.RawMessage, 0, len(rows))
	for _, b := range rows {
		out.Books = append(out.Books, json.RawMessage(b.Data))
	}
	return nil
}

func (h *SyncHandler) fillNotes(ctx context.Context, uid string, p pullParams, out *SyncResult) error {
	rows, err := h.ms.PullNotes(ctx, uid, p.sinceMs, p.book, p.metaHash)
	if err != nil {
		return err
	}
	out.Notes = make([]json.RawMessage, 0, len(rows))
	for _, n := range rows {
		out.Notes = append(out.Notes, json.RawMessage(n))
	}
	return nil
}

func (h *SyncHandler) fillConfigs(ctx context.Context, uid string, p pullParams, out *SyncResult) error {
	rows, err := h.ms.PullConfigs(ctx, uid, p.sinceMs, p.book, p.metaHash)
	if err != nil {
		return err
	}
	out.Configs = make([]json.RawMessage, 0, len(rows))
	for _, c := range rows {
		out.Configs = append(out.Configs, json.RawMessage(c))
	}
	return nil
}

func (h *SyncHandler) fillStats(ctx context.Context, uid string, p pullParams, out *SyncResult) error {
	sb, err := h.ms.PullStatBooks(ctx, uid, p.sinceMs)
	if err != nil {
		return err
	}
	sp, err := h.ms.PullStatPages(ctx, uid, p.sinceMs, p.book, p.limit)
	if err != nil {
		return err
	}
	out.StatBooks = sb
	out.StatPages = sp
	return nil
}

// defaultBooksPullLimit matches the official server's per-page size.
const defaultBooksPullLimit = 1000

func (h *SyncHandler) push(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserID(r)
	var payload struct {
		Books     []json.RawMessage `json:"books"`
		Notes     []json.RawMessage `json:"notes"`
		Configs   []json.RawMessage `json:"configs"`
		StatBooks []statBookWire    `json:"statBooks"`
		StatPages []statPageWire    `json:"statPages"`
	}
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		writeAPIError(w, http.StatusBadRequest, "VALIDATION", "invalid JSON body")
		return
	}
	ctx := r.Context()
	now := isoNowMs()

	// The response carries the server's authoritative rows, as the official
	// handler does: a pushing device learns which of its writes lost the merge
	// and can correct its local copy without waiting for the next pull.
	resp := &SyncResult{
		Books:   make([]json.RawMessage, 0, len(payload.Books)),
		Notes:   make([]json.RawMessage, 0),
		Configs: make([]json.RawMessage, 0),
	}

	bookRows := make([]store.BookRow, 0, len(payload.Books))
	for _, raw := range payload.Books {
		var pb pushedBook
		if err := json.Unmarshal(raw, &pb); err != nil || pb.Hash == "" {
			// A malformed row used to be dropped silently; report it so the
			// client is not left believing the push succeeded.
			writeAPIError(w, http.StatusUnprocessableEntity, "VALIDATION", "a pushed book row is malformed or missing its hash")
			return
		}
		bookRows = append(bookRows, store.BookRow{
			ID:        pb.Hash,
			UserID:    uid,
			BookHash:  pb.Hash,
			MetaHash:  pb.MetaHash,
			UpdatedAt: pb.UpdatedAt,
			DeletedAt: pb.DeletedAt,
			SyncedAt:  now,
			// Convert to DB shape (snake_case, metadata as a JSON string,
			// ISO-8601 timestamps) so the client's transformBookFromDB can
			// parse the record it pulls back.
			Data: mustJSON(bookToDB(&pb, uid, now)),
		})
	}
	if err := h.ms.UpsertBooks(ctx, uid, bookRows); err != nil {
		writeError(w, err)
		return
	}
	for _, b := range bookRows {
		stored, err := h.ms.GetBook(ctx, uid, b.BookHash)
		if err != nil {
			writeError(w, err)
			return
		}
		if stored != nil {
			resp.Books = append(resp.Books, json.RawMessage(stored.Data))
		}
	}

	for _, raw := range payload.Notes {
		var pn pushedNote
		if err := json.Unmarshal(raw, &pn); err != nil || pn.ID == "" {
			writeAPIError(w, http.StatusUnprocessableEntity, "VALIDATION", "a pushed note row is malformed or missing its id")
			return
		}
		if err := h.ms.UpsertNote(ctx, uid, mustJSON(noteToDB(&pn, uid))); err != nil {
			writeError(w, err)
			return
		}
	}
	for _, raw := range payload.Configs {
		var pc pushedConfig
		if err := json.Unmarshal(raw, &pc); err != nil || pc.BookHash == "" {
			writeAPIError(w, http.StatusUnprocessableEntity, "VALIDATION", "a pushed config row is malformed or missing its bookHash")
			return
		}
		if err := h.ms.UpsertConfig(ctx, uid, mustJSON(configToDB(&pc, uid))); err != nil {
			writeError(w, err)
			return
		}
		// Piggyback the latest reading progress onto the book row so other
		// devices see fresh library progress (mirrors the official server).
		// The official handler treats this as best-effort: a failure must not
		// fail the push, because useBooksSync reconciles the row later.
		if len(pc.Progress) > 0 && pc.UpdatedAt != nil {
			_ = h.piggybackBookProgress(ctx, uid, pc.BookHash, pc.Progress, *pc.UpdatedAt)
		}
		if stored, err := h.ms.GetConfig(ctx, uid, pc.BookHash); err == nil && stored != nil {
			resp.Configs = append(resp.Configs, json.RawMessage(stored))
		}
	}

	if len(payload.StatBooks) > 0 {
		rows := make([]store.StatBookRow, 0, len(payload.StatBooks))
		for _, w := range payload.StatBooks {
			if w.BookHash == "" {
				continue
			}
			updatedAtMs := w.UpdatedAtMs
			if updatedAtMs == nil || *updatedAtMs == 0 {
				t := nowMilli()
				updatedAtMs = &t
			}
			rows = append(rows, store.StatBookRow{
				UserID:      uid,
				BookHash:    w.BookHash,
				Title:       w.Title,
				Authors:     w.Authors,
				UpdatedAtMs: updatedAtMs,
				DeletedAt:   w.DeletedAt,
			})
		}
		if len(rows) > 0 {
			if err := h.ms.UpsertStatBooks(ctx, rows); err != nil {
				writeError(w, err)
				return
			}
		}
	}
	if len(payload.StatPages) > 0 {
		rows := make([]store.StatPageRow, 0, len(payload.StatPages))
		for _, w := range payload.StatPages {
			if w.BookHash == "" {
				continue
			}
			updatedAtMs := w.UpdatedAtMs
			if updatedAtMs == nil || *updatedAtMs == 0 {
				t := nowMilli()
				updatedAtMs = &t
			}
			rows = append(rows, store.StatPageRow{
				UserID:      uid,
				BookHash:    w.BookHash,
				Page:        w.Page,
				StartTime:   w.StartTime,
				Duration:    w.Duration,
				TotalPages:  w.TotalPages,
				Ext:         w.Ext,
				UpdatedAtMs: updatedAtMs,
				DeletedAt:   w.DeletedAt,
			})
		}
		if len(rows) > 0 {
			if err := h.ms.UpsertStatPages(ctx, rows); err != nil {
				writeError(w, err)
				return
			}
		}
	}
	writeJSON(w, resp)
}

// piggybackBookProgress mirrors the official server's config->books progress
// piggyback: after a config upsert, the book row's progress is refreshed when
// the config timestamp is newer, so other devices pull fresh library progress.
func (h *SyncHandler) piggybackBookProgress(ctx context.Context, uid, bookHash string, progress json.RawMessage, updatedAtMs int64) error {
	existing, err := h.ms.GetBook(ctx, uid, bookHash)
	if err != nil {
		return err
	}
	if existing == nil || existing.UpdatedAt != nil && *existing.UpdatedAt >= updatedAtMs {
		return nil
	}
	var book dbBook
	if err := json.Unmarshal(existing.Data, &book); err != nil {
		return nil
	}
	book.Progress = progress
	if iso := isoFromTimeMsPtr(&updatedAtMs); iso != nil {
		book.UpdatedAt = *iso
	}
	existing.UpdatedAt = &updatedAtMs
	existing.SyncedAt = isoNowMs()
	existing.Data = mustJSON(&book)
	return h.ms.UpsertBook(ctx, *existing)
}
