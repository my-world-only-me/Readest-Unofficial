package sync

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"readestsync/internal/auth"
	"readestsync/internal/store"
)

// hlcFor builds a well-formed HLC whose physical time is `offset` from now, so
// the skew check accepts it. Keeping it inside the tolerance is what a real
// client does; the tests below exercise the merge, not the clock guard.
func hlcFor(offset time.Duration, counter int, device string) string {
	ms := time.Now().Add(offset).UnixMilli()
	return fmt.Sprintf("%013x-%08x-%s", ms, counter, device)
}

func TestReplicaPushPull(t *testing.T) {
	ms, _ := store.NewSqliteStore(":memory:")
	h := NewReplicaHandler(ms)
	svc := auth.NewService("s")
	tok, _ := svc.IssueToken("owner", "")

	// POST rows
	body, _ := json.Marshal(map[string]interface{}{
		"rows": []map[string]interface{}{
			{
				"kind":          "dictionary",
				"replica_id":    "r1",
				"fields_jsonb":  map[string]interface{}{"x": map[string]interface{}{"v": 1, "t": hlcFor(0, 1, "dev-a"), "s": "dev-a"}},
				"updated_at_ts": hlcFor(0, 1, "dev-a"),
			},
		},
	})
	rec := httptest.NewRecorder()
	wrap(svc, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.Post(w, r) })).ServeHTTP(rec, newAuthedReq("POST", "/api/sync/replicas", body, tok))
	if rec.Code != 200 {
		t.Fatalf("push got %d: %s", rec.Code, rec.Body.String())
	}
	// The push echoes the merged rows, so a pushing device learns the outcome.
	var pushed struct {
		Rows []ReplicaRow `json:"rows"`
	}
	json.Unmarshal(rec.Body.Bytes(), &pushed)
	if len(pushed.Rows) != 1 || pushed.Rows[0].ReplicaID != "r1" {
		t.Fatalf("push echo wrong: %s", rec.Body.String())
	}

	// GET since null
	rec2 := httptest.NewRecorder()
	wrap(svc, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.Get(w, r) })).ServeHTTP(rec2, newAuthedReq("GET", "/api/sync/replicas?kind=dictionary", nil, tok))
	if rec2.Code != 200 {
		t.Fatalf("get got %d body=%s", rec2.Code, rec2.Body.String())
	}
	var g struct {
		Rows []ReplicaRow `json:"rows"`
	}
	json.Unmarshal(rec2.Body.Bytes(), &g)
	if len(g.Rows) != 1 {
		t.Fatalf("want 1 row got %d", len(g.Rows))
	}

	// batch cursors
	body2, _ := json.Marshal(map[string]interface{}{
		"cursors": []map[string]interface{}{{"kind": "dictionary"}},
	})
	rec3 := httptest.NewRecorder()
	wrap(svc, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.Post(w, r) })).ServeHTTP(rec3, newAuthedReq("POST", "/api/sync/replicas", body2, tok))
	if rec3.Code != 200 {
		t.Fatalf("batch got %d", rec3.Code)
	}
	var b struct {
		Results []struct {
			Kind string       `json:"kind"`
			Rows []ReplicaRow `json:"rows"`
		} `json:"results"`
	}
	json.Unmarshal(rec3.Body.Bytes(), &b)
	if len(b.Results) != 1 || len(b.Results[0].Rows) != 1 {
		t.Fatalf("batch result wrong: %+v", b)
	}
}

// TestReplicaKindAllowlist pins the server allowlist: a kind outside it is a
// client/server release mismatch and must be rejected, not stored.
func TestReplicaKindAllowlist(t *testing.T) {
	ms, _ := store.NewSqliteStore(":memory:")
	h := NewReplicaHandler(ms)
	svc := auth.NewService("s")
	tok, _ := svc.IssueToken("owner", "")

	body := []byte(`{"rows":[{"kind":"book","replica_id":"r1","updated_at_ts":"` + hlcFor(0, 1, "dev-a") + `"}]}`)
	rec := httptest.NewRecorder()
	wrap(svc, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.Post(w, r) })).ServeHTTP(rec, newAuthedReq("POST", "/api/sync/replicas", body, tok))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("unknown kind push got %d, want 422", rec.Code)
	}

	rec2 := httptest.NewRecorder()
	wrap(svc, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.Get(w, r) })).ServeHTTP(rec2, newAuthedReq("GET", "/api/sync/replicas?kind=nope", nil, tok))
	if rec2.Code != http.StatusUnprocessableEntity {
		t.Fatalf("unknown kind pull got %d, want 422", rec2.Code)
	}

	rec3 := httptest.NewRecorder()
	wrap(svc, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.Get(w, r) })).ServeHTTP(rec3, newAuthedReq("GET", "/api/sync/replicas", nil, tok))
	if rec3.Code != http.StatusBadRequest {
		t.Fatalf("missing kind got %d, want 400", rec3.Code)
	}
}

// TestReplicaClockSkew: an HLC far from the server clock cannot be ordered
// against other devices' writes, so it is rejected with 409 CLOCK_SKEW and the
// client can re-stamp.
func TestReplicaClockSkew(t *testing.T) {
	ms, _ := store.NewSqliteStore(":memory:")
	h := NewReplicaHandler(ms)
	svc := auth.NewService("s")
	tok, _ := svc.IssueToken("owner", "")

	body := []byte(`{"rows":[{"kind":"dictionary","replica_id":"r1","updated_at_ts":"` +
		hlcFor(-10*time.Minute, 0, "dev-a") + `"}]}`)
	rec := httptest.NewRecorder()
	wrap(svc, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.Post(w, r) })).ServeHTTP(rec, newAuthedReq("POST", "/api/sync/replicas", body, tok))
	if rec.Code != http.StatusConflict {
		t.Fatalf("skewed push got %d, want 409: %s", rec.Code, rec.Body.String())
	}
	var e struct {
		Code string `json:"code"`
	}
	json.Unmarshal(rec.Body.Bytes(), &e)
	if e.Code != "CLOCK_SKEW" {
		t.Fatalf("want CLOCK_SKEW code, got %q", e.Code)
	}
}

func TestReplicaKeys(t *testing.T) {
	ms, _ := store.NewSqliteStore(":memory:")
	h := NewReplicaHandler(ms)
	svc := auth.NewService("s")
	tok, _ := svc.IssueToken("owner", "")

	// POST key
	rec := httptest.NewRecorder()
	wrap(svc, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.KeysPost(w, r) })).ServeHTTP(rec, newAuthedReq("POST", "/api/sync/replica-keys", []byte(`{"alg":"pbkdf2-600k-sha256"}`), tok))
	if rec.Code != http.StatusCreated {
		t.Fatalf("key post got %d: %s", rec.Code, rec.Body.String())
	}
	var kp struct {
		Row ReplicaKeyRow `json:"row"`
	}
	json.Unmarshal(rec.Body.Bytes(), &kp)
	if kp.Row.SaltID == "" || kp.Row.Alg != "pbkdf2-600k-sha256" {
		t.Fatalf("key row wrong: %+v", kp.Row)
	}
	// The salt must base64-decode to exactly 32 bytes, matching the official
	// gen_random_bytes(32) → encode(salt,'base64') round trip.
	raw, err := base64.StdEncoding.DecodeString(kp.Row.Salt)
	if err != nil || len(raw) != 32 {
		t.Fatalf("salt is not 32 base64-decoded bytes: len=%d err=%v salt=%q", len(raw), err, kp.Row.Salt)
	}

	// GET keys
	rec2 := httptest.NewRecorder()
	wrap(svc, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.KeysGet(w, r) })).ServeHTTP(rec2, newAuthedReq("GET", "/api/sync/replica-keys", nil, tok))
	if rec2.Code != 200 {
		t.Fatalf("key get got %d", rec2.Code)
	}

	// DELETE keys
	rec3 := httptest.NewRecorder()
	wrap(svc, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.KeysDelete(w, r) })).ServeHTTP(rec3, newAuthedReq("DELETE", "/api/sync/replica-keys", nil, tok))
	if rec3.Code != http.StatusOK {
		t.Fatalf("key delete got %d", rec3.Code)
	}
}

// TestReplicaKeysUnsupportedAlg: an unknown alg would mint a salt the client
// filters out, surfacing as SALT_NOT_FOUND, so it is rejected up front.
func TestReplicaKeysUnsupportedAlg(t *testing.T) {
	ms, _ := store.NewSqliteStore(":memory:")
	h := NewReplicaHandler(ms)
	svc := auth.NewService("s")
	tok, _ := svc.IssueToken("owner", "")

	rec := httptest.NewRecorder()
	wrap(svc, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.KeysPost(w, r) })).ServeHTTP(rec, newAuthedReq("POST", "/api/sync/replica-keys", []byte(`{"alg":"sha256"}`), tok))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("unsupported alg got %d, want 422", rec.Code)
	}
}

// TestReplicaKeysNewestFirst pins the ordering contract: the client treats
// rows[0] as the ACTIVE salt, so a rotated passphrase must see the new salt
// first instead of continuing to encrypt under the old one.
func TestReplicaKeysNewestFirst(t *testing.T) {
	ms, _ := store.NewSqliteStore(":memory:")
	h := NewReplicaHandler(ms)
	svc := auth.NewService("s")
	tok, _ := svc.IssueToken("owner", "")

	post := func() ReplicaKeyRow {
		rec := httptest.NewRecorder()
		wrap(svc, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.KeysPost(w, r) })).ServeHTTP(rec, newAuthedReq("POST", "/api/sync/replica-keys", []byte(`{"alg":"pbkdf2-600k-sha256"}`), tok))
		if rec.Code != http.StatusCreated {
			t.Fatalf("key post got %d", rec.Code)
		}
		var kp struct {
			Row ReplicaKeyRow `json:"row"`
		}
		json.Unmarshal(rec.Body.Bytes(), &kp)
		return kp.Row
	}
	first := post()
	time.Sleep(1100 * time.Millisecond) // created_at has second resolution
	second := post()

	rec := httptest.NewRecorder()
	wrap(svc, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.KeysGet(w, r) })).ServeHTTP(rec, newAuthedReq("GET", "/api/sync/replica-keys", nil, tok))
	var got struct {
		Rows []ReplicaKeyRow `json:"rows"`
	}
	json.Unmarshal(rec.Body.Bytes(), &got)
	if len(got.Rows) != 2 {
		t.Fatalf("want 2 keys got %d", len(got.Rows))
	}
	if got.Rows[0].SaltID != second.SaltID || got.Rows[1].SaltID != first.SaltID {
		t.Fatalf("keys not newest-first: got %q,%q want %q,%q",
			got.Rows[0].SaltID, got.Rows[1].SaltID, second.SaltID, first.SaltID)
	}
}

// TestReplicaKeysForgetBurnsCiphertext: deleting the salts must also strip the
// cipher envelopes from replica rows — leaving the ciphertext on disk means the
// payload the user asked to forget is still there.
func TestReplicaKeysForgetBurnsCiphertext(t *testing.T) {
	ms, _ := store.NewSqliteStore(":memory:")
	h := NewReplicaHandler(ms)
	svc := auth.NewService("s")
	tok, _ := svc.IssueToken("owner", "")

	cipherEnvelope := map[string]interface{}{
		"c":   "AAAA",
		"i":   "BBBB",
		"s":   "CCCC",
		"alg": "pbkdf2-600k-sha256",
		"h":   "DDDD",
	}
	body, _ := json.Marshal(map[string]interface{}{
		"rows": []map[string]interface{}{
			{
				"kind":       "custom_translator",
				"replica_id": "r1",
				"fields_jsonb": map[string]interface{}{
					"secret": map[string]interface{}{"v": cipherEnvelope, "t": hlcFor(0, 1, "dev-a"), "s": "dev-a"},
					"plain":  map[string]interface{}{"v": "keep me", "t": hlcFor(0, 1, "dev-a"), "s": "dev-a"},
				},
				"updated_at_ts": hlcFor(0, 1, "dev-a"),
			},
		},
	})
	rec := httptest.NewRecorder()
	wrap(svc, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.Post(w, r) })).ServeHTTP(rec, newAuthedReq("POST", "/api/sync/replicas", body, tok))
	if rec.Code != 200 {
		t.Fatalf("push got %d: %s", rec.Code, rec.Body.String())
	}

	rec2 := httptest.NewRecorder()
	wrap(svc, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.KeysDelete(w, r) })).ServeHTTP(rec2, newAuthedReq("DELETE", "/api/sync/replica-keys", nil, tok))
	if rec2.Code != http.StatusOK {
		t.Fatalf("keys delete got %d", rec2.Code)
	}

	rec3 := httptest.NewRecorder()
	wrap(svc, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.Get(w, r) })).ServeHTTP(rec3, newAuthedReq("GET", "/api/sync/replicas?kind=custom_translator", nil, tok))
	var got struct {
		Rows []ReplicaRow `json:"rows"`
	}
	json.Unmarshal(rec3.Body.Bytes(), &got)
	if len(got.Rows) != 1 {
		t.Fatalf("want 1 row got %d", len(got.Rows))
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(got.Rows[0].FieldsJSONB, &fields); err != nil {
		t.Fatalf("fields not an object: %s", got.Rows[0].FieldsJSONB)
	}
	if _, still := fields["secret"]; still {
		t.Fatalf("cipher envelope survived forget: %s", got.Rows[0].FieldsJSONB)
	}
	if _, ok := fields["plain"]; !ok {
		t.Fatalf("plaintext field was dropped: %s", got.Rows[0].FieldsJSONB)
	}
}
