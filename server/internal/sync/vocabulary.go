package sync

import (
	"encoding/json"
	"net/http"
	"sort"
	"strconv"
	"time"

	"readestsync/internal/middleware"
	"readestsync/internal/store"
)

// Vocabulary builder sync (/api/sync/vocabulary, upstream issue #789).
//
// One row per word. The client validates every row before sending and expects
// the server to apply the SAME merge it applies locally, so two devices that
// looked up the same word converge instead of clobbering each other.
//
// Contract details that matter:
//   - the pull cursor is (updated_at, id): a page cut inside a run of rows that
//     share one timestamp must still be able to continue, so the cursor is a
//     keyset, not a single timestamp;
//   - `updated_at` is SERVER stamped on every write, including deletes;
//   - a malformed row is rejected individually (reported back) rather than
//     failing the whole batch: one bad word must not block a device forever.

const (
	maxVocabularyPushRows = 100
	maxVocabularyPullRows = 1000
	maxVocabularyRowBytes = 64 * 1024
	maxOccurrences        = 20
)

// vocabularyRow is the wire shape, shared by pull and push.
type vocabularyRow struct {
	UserID      string          `json:"user_id,omitempty"`
	ID          string          `json:"id"`
	Lang        string          `json:"lang"`
	WordKey     string          `json:"word_key"`
	Word        string          `json:"word"`
	State       string          `json:"state"`
	Hint        *string         `json:"hint"`
	Occurrences json.RawMessage `json:"occurrences"`
	CreatedAt   int64           `json:"created_at"`
	ModifiedAt  int64           `json:"modified_at"`
	DeletedAt   *int64          `json:"deleted_at"`
	UpdatedAt   string          `json:"updated_at,omitempty"`
}

// VocabularyHandler serves GET/POST /api/sync/vocabulary.
type VocabularyHandler struct {
	ms store.MetadataStore
}

func NewVocabularyHandler(ms store.MetadataStore) *VocabularyHandler {
	return &VocabularyHandler{ms: ms}
}

func (h *VocabularyHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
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

// pull returns one keyset page ordered by (updated_at, id).
func (h *VocabularyHandler) pull(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserID(r)
	q := r.URL.Query()

	sinceTs := q.Get("since_ts")
	if sinceTs != "" {
		if _, err := time.Parse(time.RFC3339Nano, sinceTs); err != nil {
			// The client sends the ISO stamp it got back; anything else is a bug.
			if _, err2 := time.Parse(time.RFC3339, sinceTs); err2 != nil {
				writeAPIError(w, http.StatusBadRequest, "VALIDATION", "invalid since_ts")
				return
			}
		}
	}
	sinceID := q.Get("since_id")
	limit := maxVocabularyPullRows
	if raw := q.Get("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
			if limit > maxVocabularyPullRows {
				limit = maxVocabularyPullRows
			}
		}
	}

	rows, err := h.ms.PullVocabulary(r.Context(), uid, sinceTs, sinceID, limit)
	if err != nil {
		writeError(w, err)
		return
	}
	out := make([]vocabularyRow, 0, len(rows))
	for _, row := range rows {
		out = append(out, rowToWire(row))
	}
	writeJSON(w, map[string]interface{}{"rows": out})
}

// push merges each incoming row with the stored one and echoes the result.
func (h *VocabularyHandler) push(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserID(r)
	var body struct {
		Rows []json.RawMessage `json:"rows"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&body); err != nil {
		writeAPIError(w, http.StatusBadRequest, "VALIDATION", "invalid JSON body")
		return
	}
	if body.Rows == nil {
		writeAPIError(w, http.StatusBadRequest, "VALIDATION", `"rows" must be an array`)
		return
	}
	if len(body.Rows) > maxVocabularyPushRows {
		writeAPIError(w, http.StatusRequestEntityTooLarge, "VALIDATION",
			"at most "+strconv.Itoa(maxVocabularyPushRows)+" rows")
		return
	}

	now := isoNowMs()
	incoming := make([]vocabularyRow, 0, len(body.Rows))
	rejected := make([]string, 0)
	for _, raw := range body.Rows {
		row, why := validateVocabularyRow(raw)
		if why != "" {
			// Report the id so the client can clear its dirty flag for that row
			// instead of retrying it forever.
			var probe struct {
				ID string `json:"id"`
			}
			_ = json.Unmarshal(raw, &probe)
			rejected = append(rejected, probe.ID)
			continue
		}
		incoming = append(incoming, row)
	}
	if len(incoming) == 0 {
		writeJSON(w, map[string]interface{}{"rows": []vocabularyRow{}, "rejected": rejected})
		return
	}

	// Existing rows for this batch, so the merge has both sides.
	stored, err := h.ms.GetVocabularyRows(r.Context(), uid, idsOf(incoming))
	if err != nil {
		writeError(w, err)
		return
	}
	existing := make(map[string]store.VocabularyRow, len(stored))
	for _, row := range stored {
		existing[row.ID] = row
	}

	// Duplicate ids inside one batch collapse to their merge too.
	merged := make(map[string]store.VocabularyRow, len(incoming))
	order := make([]string, 0, len(incoming))
	for _, row := range incoming {
		priorRow, hadStored := existing[row.ID]
		var prior store.VocabularyRow
		if prev, seen := merged[row.ID]; seen {
			prior, hadStored = prev, true
		} else if hadStored {
			prior = priorRow
		}
		final := row
		if hadStored {
			final = mergeVocabulary(prior, row)
		}
		encoded, err := json.Marshal(final)
		if err != nil {
			writeError(w, err)
			return
		}
		if _, seen := merged[row.ID]; !seen {
			order = append(order, row.ID)
		}
		merged[row.ID] = store.VocabularyRow{
			UserID:      uid,
			ID:          final.ID,
			Lang:        final.Lang,
			WordKey:     final.WordKey,
			Word:        final.Word,
			State:       final.State,
			Hint:        final.Hint,
			Occurrences: final.Occurrences,
			CreatedAt:   final.CreatedAt,
			ModifiedAt:  final.ModifiedAt,
			DeletedAt:   final.DeletedAt,
			UpdatedAt:   now,
			Data:        encoded,
		}
	}

	rows := make([]store.VocabularyRow, 0, len(order))
	for _, id := range order {
		rows = append(rows, merged[id])
	}
	if err := h.ms.UpsertVocabulary(r.Context(), rows); err != nil {
		writeError(w, err)
		return
	}
	out := make([]vocabularyRow, 0, len(rows))
	for _, row := range rows {
		out = append(out, rowToWire(row))
	}
	writeJSON(w, map[string]interface{}{"rows": out, "rejected": rejected})
}

// validateVocabularyRow mirrors the client's validateRow in wire.ts and returns
// a reason when the row cannot be stored.
func validateVocabularyRow(raw json.RawMessage) (vocabularyRow, string) {
	if len(raw) > maxVocabularyRowBytes {
		return vocabularyRow{}, "row too large"
	}
	var row vocabularyRow
	if err := json.Unmarshal(raw, &row); err != nil {
		return vocabularyRow{}, "not an object"
	}
	if row.Lang == "" || row.WordKey == "" || row.Word == "" {
		return vocabularyRow{}, "lang, word_key and word must be strings"
	}
	// The id is derived client-side as "<lang>:<key>"; a mismatch means the row
	// would land under a key the client never looks up again.
	if row.ID != row.Lang+":"+row.WordKey {
		return vocabularyRow{}, "id mismatch"
	}
	switch row.State {
	case "none", "learning", "mastered":
	default:
		return vocabularyRow{}, "bad state"
	}
	if row.CreatedAt == 0 || row.ModifiedAt == 0 {
		return vocabularyRow{}, "bad timestamps"
	}
	var occ []struct {
		Sentence string `json:"sentence"`
		At       int64  `json:"at"`
	}
	if len(row.Occurrences) > 0 {
		if err := json.Unmarshal(row.Occurrences, &occ); err != nil {
			return vocabularyRow{}, "bad occurrences"
		}
	}
	if len(occ) > maxOccurrences {
		return vocabularyRow{}, "bad occurrences"
	}
	return row, ""
}

// mergeVocabulary reproduces mergeEntries() from the client: the side edited
// last wins state/hint/tombstone, sentences are unioned, and a delete drops
// every sentence from before it — a word looked up again after a delete comes
// back unmarked, with only the newer sentences.
func mergeVocabulary(stored store.VocabularyRow, incoming vocabularyRow) vocabularyRow {
	a := wireToEntry(rowToWire(stored))
	b := wireToEntry(incoming)
	winner, loser := a, b
	if !entryWins(a, b) {
		winner, loser = b, a
	}

	if winner.DeletedAt != nil {
		// The winner is a delete. A device that missed it may still hold
		// sentences recorded AFTER it — those are genuine look-ups, so the word
		// comes back unmarked with only them. A delete that no later look-up
		// contradicts must remain a tombstone; `len(after)` alone cannot tell
		// "no occurrences" from "an empty JSON array", so the decode decides.
		after := occurrencesAfter(loser.Occurrences, *winner.DeletedAt)
		if len(decodeOccurrences(after)) == 0 {
			winner.Occurrences = json.RawMessage("[]")
			return winner
		}
		winner.State = "none"
		winner.DeletedAt = nil
		winner.Hint = nil
		winner.Occurrences = after
		return winner
	}

	deletedAt := int64(0)
	if loser.DeletedAt != nil {
		deletedAt = *loser.DeletedAt
	}
	winner.CreatedAt = minInt64(a.CreatedAt, b.CreatedAt)
	winner.Occurrences = mergeOccurrences(winner.Occurrences, loser.Occurrences, deletedAt)
	return winner
}

// entryWins reports whether a is the newer edit.
//
// A tie must resolve identically on every device and on the server, so it falls
// back to a total order over the row's content: a delete first, then the larger
// state, hint and display word. This mirrors aWins()/tieKey() upstream.
func entryWins(a, b vocabularyRow) bool {
	if a.ModifiedAt != b.ModifiedAt {
		return a.ModifiedAt > b.ModifiedAt
	}
	return tieKey(a) >= tieKey(b)
}

func tieKey(e vocabularyRow) string {
	del := "0"
	if e.DeletedAt != nil {
		del = "1"
	}
	hint := ""
	if e.Hint != nil {
		hint = *e.Hint
	}
	return del + "|" + e.State + "|" + hint + "|" + e.Word
}

// occurrence is one stored sentence.
type occurrence struct {
	Sentence string `json:"sentence"`
	At       int64  `json:"at"`
}

func decodeOccurrences(raw json.RawMessage) []occurrence {
	if len(raw) == 0 {
		return nil
	}
	var out []occurrence
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil
	}
	return out
}

func encodeOccurrences(occ []occurrence) json.RawMessage {
	if occ == nil {
		occ = []occurrence{}
	}
	b, err := json.Marshal(occ)
	if err != nil {
		return json.RawMessage("[]")
	}
	return b
}

func occurrencesAfter(raw json.RawMessage, after int64) json.RawMessage {
	occ := decodeOccurrences(raw)
	kept := make([]occurrence, 0, len(occ))
	for _, o := range occ {
		if o.At > after {
			kept = append(kept, o)
		}
	}
	return encodeOccurrences(normalizeOccurrences(kept))
}

// mergeOccurrences unions two lists, drops anything at or before the tombstone,
// de-duplicates and caps the result — the same normalisation the client applies.
func mergeOccurrences(a, b json.RawMessage, deletedAt int64) json.RawMessage {
	all := append(decodeOccurrences(a), decodeOccurrences(b)...)
	kept := make([]occurrence, 0, len(all))
	for _, o := range all {
		if deletedAt > 0 && o.At <= deletedAt {
			continue
		}
		kept = append(kept, o)
	}
	return encodeOccurrences(normalizeOccurrences(kept))
}

// normalizeOccurrences de-duplicates by sentence, keeps the newest first and
// caps the list.
func normalizeOccurrences(occ []occurrence) []occurrence {
	sort.SliceStable(occ, func(i, j int) bool { return occ[i].At > occ[j].At })
	seen := make(map[string]bool, len(occ))
	out := make([]occurrence, 0, len(occ))
	for _, o := range occ {
		if seen[o.Sentence] {
			continue
		}
		seen[o.Sentence] = true
		out = append(out, o)
		if len(out) >= maxOccurrences {
			break
		}
	}
	return out
}

// wireToEntry is a no-op passthrough kept for readability at the merge site.
func wireToEntry(r vocabularyRow) vocabularyRow { return r }

func idsOf(rows []vocabularyRow) []string {
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.ID)
	}
	return out
}

func rowToWire(r store.VocabularyRow) vocabularyRow {
	var row vocabularyRow
	if len(r.Data) > 0 {
		_ = json.Unmarshal(r.Data, &row)
	}
	// The server owns these three: identity, and the cursor.
	row.ID = r.ID
	row.UpdatedAt = r.UpdatedAt
	if len(row.Occurrences) == 0 {
		row.Occurrences = json.RawMessage("[]")
	}
	return row
}

func minInt64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}
