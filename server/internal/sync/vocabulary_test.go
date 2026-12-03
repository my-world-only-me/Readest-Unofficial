package sync

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"readestsync/internal/auth"
	"readestsync/internal/store"
)

// vocabRow builds a well-formed wire row.
func vocabRow(lang, key, word, state string, modifiedAt int64) map[string]interface{} {
	return map[string]interface{}{
		"id":            lang + ":" + key,
		"lang":          lang,
		"word_key":      key,
		"word":          word,
		"state":         state,
		"hint":          nil,
		"occurrences":   []map[string]interface{}{{"sentence": "a " + word + " here.", "at": modifiedAt}},
		"created_at":    modifiedAt,
		"modified_at":   modifiedAt,
		"deleted_at":    nil,
		"updated_at":    "",
		"unknown_extra": true,
	}
}

func newVocabHandler(t *testing.T) (*VocabularyHandler, *auth.Service, string) {
	t.Helper()
	ms, err := store.NewSqliteStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	svc := auth.NewService("s")
	tok, _ := svc.IssueToken("owner", "")
	return NewVocabularyHandler(ms), svc, tok
}

func vocabRequest(h *VocabularyHandler, svc *auth.Service, tok, method, path string, body []byte) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	wrap(svc, http.HandlerFunc(h.ServeHTTP)).ServeHTTP(rec, newAuthedReq(method, path, body, tok))
	return rec
}

// TestVocabularyPushPull is the round trip the client performs.
func TestVocabularyPushPull(t *testing.T) {
	h, svc, tok := newVocabHandler(t)

	body, _ := json.Marshal(map[string]interface{}{
		"rows": []interface{}{vocabRow("en", "dune", "Dune", "learning", 1000)},
	})
	rec := vocabRequest(h, svc, tok, "POST", "/api/sync/vocabulary", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("push got %d: %s", rec.Code, rec.Body.String())
	}
	var pushed struct {
		Rows     []vocabularyRow `json:"rows"`
		Rejected []string        `json:"rejected"`
	}
	json.Unmarshal(rec.Body.Bytes(), &pushed)
	if len(pushed.Rows) != 1 {
		t.Fatalf("push echo wrong: %s", rec.Body.String())
	}
	if pushed.Rows[0].UpdatedAt == "" {
		t.Fatal("server must stamp updated_at; it is the pull cursor")
	}
	if len(pushed.Rejected) != 0 {
		t.Fatalf("valid row was rejected: %v", pushed.Rejected)
	}

	pull := vocabRequest(h, svc, tok, "GET", "/api/sync/vocabulary", nil)
	if pull.Code != http.StatusOK {
		t.Fatalf("pull got %d", pull.Code)
	}
	var pulled struct {
		Rows []vocabularyRow `json:"rows"`
	}
	json.Unmarshal(pull.Body.Bytes(), &pulled)
	if len(pulled.Rows) != 1 || pulled.Rows[0].Word != "Dune" {
		t.Fatalf("pull wrong: %s", pull.Body.String())
	}
}

// TestVocabularyKeysetCursor: rows sharing one updated_at must not be skipped
// when the page boundary falls inside them. This is the whole reason the cursor
// is a pair.
func TestVocabularyKeysetCursor(t *testing.T) {
	h, svc, tok := newVocabHandler(t)

	rows := []interface{}{
		vocabRow("en", "alpha", "alpha", "none", 1000),
		vocabRow("en", "beta", "beta", "none", 1001),
		vocabRow("en", "gamma", "gamma", "none", 1002),
	}
	body, _ := json.Marshal(map[string]interface{}{"rows": rows})
	if rec := vocabRequest(h, svc, tok, "POST", "/api/sync/vocabulary", body); rec.Code != http.StatusOK {
		t.Fatalf("push %d: %s", rec.Code, rec.Body.String())
	}

	// One row at a time, walking with the (updated_at, id) pair.
	seen := map[string]bool{}
	sinceTs, sinceID := "", ""
	for i := 0; i < 10; i++ {
		path := "/api/sync/vocabulary?limit=1"
		if sinceTs != "" {
			path += "&since_ts=" + sinceTs + "&since_id=" + sinceID
		}
		rec := vocabRequest(h, svc, tok, "GET", path, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("page %d got %d", i, rec.Code)
		}
		var page struct {
			Rows []vocabularyRow `json:"rows"`
		}
		json.Unmarshal(rec.Body.Bytes(), &page)
		if len(page.Rows) == 0 {
			break
		}
		row := page.Rows[len(page.Rows)-1]
		if seen[row.ID] {
			t.Fatalf("row %q returned twice", row.ID)
		}
		seen[row.ID] = true
		sinceTs, sinceID = row.UpdatedAt, row.ID
	}
	if len(seen) != 3 {
		t.Fatalf("keyset walk saw %d rows, want 3: %v", len(seen), seen)
	}
}

// TestVocabularyMergeAcrossDevices is the point of the endpoint: two devices
// editing the same word must converge, not clobber.
func TestVocabularyMergeAcrossDevices(t *testing.T) {
	h, svc, tok := newVocabHandler(t)

	// Device A stores the word with one sentence.
	a := vocabRow("en", "dune", "Dune", "none", 1000)
	bodyA, _ := json.Marshal(map[string]interface{}{"rows": []interface{}{a}})
	vocabRequest(h, svc, tok, "POST", "/api/sync/vocabulary", bodyA)

	// Device B has the same word with a different sentence and marks it.
	b := vocabRow("en", "dune", "Dune", "learning", 2000)
	b["occurrences"] = []map[string]interface{}{{"sentence": "another dune line.", "at": 2000}}
	bodyB, _ := json.Marshal(map[string]interface{}{"rows": []interface{}{b}})
	rec := vocabRequest(h, svc, tok, "POST", "/api/sync/vocabulary", bodyB)
	if rec.Code != http.StatusOK {
		t.Fatalf("second push %d: %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Rows []vocabularyRow `json:"rows"`
	}
	json.Unmarshal(rec.Body.Bytes(), &out)
	if len(out.Rows) != 1 {
		t.Fatalf("merge echo wrong: %s", rec.Body.String())
	}
	// The newer edit wins the state.
	if out.Rows[0].State != "learning" {
		t.Fatalf("newer state lost: %q", out.Rows[0].State)
	}
	// Sentences are unioned, so neither device's lookup is dropped.
	var occ []struct {
		Sentence string `json:"sentence"`
		At       int64  `json:"at"`
	}
	json.Unmarshal(out.Rows[0].Occurrences, &occ)
	if len(occ) != 2 {
		t.Fatalf("occurrences were not unioned: %s", out.Rows[0].Occurrences)
	}
	// Newest first.
	if occ[0].At < occ[1].At {
		t.Fatalf("occurrences not newest-first: %+v", occ)
	}
}

// TestVocabularyDeleteThenRelookup: a delete drops earlier sentences; a later
// look-up brings the word back unmarked, with only the new sentence.
func TestVocabularyDeleteThenRelookup(t *testing.T) {
	h, svc, tok := newVocabHandler(t)

	base := vocabRow("en", "dune", "Dune", "mastered", 1000)
	body, _ := json.Marshal(map[string]interface{}{"rows": []interface{}{base}})
	vocabRequest(h, svc, tok, "POST", "/api/sync/vocabulary", body)

	del := vocabRow("en", "dune", "Dune", "mastered", 2000)
	del["deleted_at"] = 2000
	del["occurrences"] = []map[string]interface{}{}
	bodyDel, _ := json.Marshal(map[string]interface{}{"rows": []interface{}{del}})
	rec := vocabRequest(h, svc, tok, "POST", "/api/sync/vocabulary", bodyDel)
	var afterDelete struct {
		Rows []vocabularyRow `json:"rows"`
	}
	json.Unmarshal(rec.Body.Bytes(), &afterDelete)
	if afterDelete.Rows[0].DeletedAt == nil {
		t.Fatalf("delete was not recorded: %s", rec.Body.String())
	}

	// A look-up after the delete carries a newer `at`.
	again := vocabRow("en", "dune", "Dune", "none", 3000)
	again["occurrences"] = []map[string]interface{}{{"sentence": "found again.", "at": 3000}}
	bodyAgain, _ := json.Marshal(map[string]interface{}{"rows": []interface{}{again}})
	rec2 := vocabRequest(h, svc, tok, "POST", "/api/sync/vocabulary", bodyAgain)
	var revived struct {
		Rows []vocabularyRow `json:"rows"`
	}
	json.Unmarshal(rec2.Body.Bytes(), &revived)
	row := revived.Rows[0]
	if row.DeletedAt != nil {
		t.Fatalf("a later look-up must clear the tombstone: %s", rec2.Body.String())
	}
	if row.State != "none" {
		t.Fatalf("a revived word comes back unmarked, got %q", row.State)
	}
	var occ []struct {
		Sentence string `json:"sentence"`
		At       int64  `json:"at"`
	}
	json.Unmarshal(row.Occurrences, &occ)
	if len(occ) != 1 || occ[0].At != 3000 {
		t.Fatalf("only the post-delete sentence should remain: %s", row.Occurrences)
	}
}

// TestVocabularyRejectsMalformedRows: one bad row must be reported, not fail
// the batch 鈥?otherwise a single bad word blocks that device forever.
func TestVocabularyRejectsMalformedRows(t *testing.T) {
	h, svc, tok := newVocabHandler(t)

	good := vocabRow("en", "ok", "ok", "none", 1000)
	bad := vocabRow("en", "bad", "bad", "none", 1000)
	bad["id"] = "en:wrong" // id must be "<lang>:<key>"
	noState := vocabRow("en", "state", "state", "bogus", 1000)

	body, _ := json.Marshal(map[string]interface{}{"rows": []interface{}{good, bad, noState}})
	rec := vocabRequest(h, svc, tok, "POST", "/api/sync/vocabulary", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("push got %d: %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Rows     []vocabularyRow `json:"rows"`
		Rejected []string        `json:"rejected"`
	}
	json.Unmarshal(rec.Body.Bytes(), &out)
	if len(out.Rows) != 1 {
		t.Fatalf("only the valid row should be stored, got %d", len(out.Rows))
	}
	if len(out.Rejected) != 2 {
		t.Fatalf("want 2 rejected ids, got %v", out.Rejected)
	}
}

// TestVocabularyPushCap: the client caps at 100; the server must too.
func TestVocabularyPushCap(t *testing.T) {
	h, svc, tok := newVocabHandler(t)
	rows := make([]interface{}, maxVocabularyPushRows+1)
	for i := range rows {
		rows[i] = vocabRow("en", fmt.Sprintf("w%d", i), "w", "none", int64(1000+i))
	}
	body, _ := json.Marshal(map[string]interface{}{"rows": rows})
	rec := vocabRequest(h, svc, tok, "POST", "/api/sync/vocabulary", body)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("got %d, want 413", rec.Code)
	}
}

// TestVocabularyBadCursor: an unparseable since_ts is a client bug and must be
// reported, not silently treated as "from the beginning".
func TestVocabularyBadCursor(t *testing.T) {
	h, svc, tok := newVocabHandler(t)
	rec := vocabRequest(h, svc, tok, "GET", "/api/sync/vocabulary?since_ts=not-a-date", nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("got %d, want 400", rec.Code)
	}
}
