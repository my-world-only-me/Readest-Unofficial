package sync

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"time"

	"readestsync/internal/middleware"
	"readestsync/internal/store"
)

// Replica sync limits and the kind allowlist, mirrored from the official
// server: apps/readest-app/src/libs/replicaSyncServer.ts and the
// KIND_ALLOWLIST in libs/replicaSchemas.ts. Keeping them in lockstep is what
// lets one client trust either server.
const (
	maxPushBatch     = 100
	maxPullBatch     = 50
	hlcSkewTolerance = 60 * time.Second
)

// replicaKinds is the server-side allowlist. A kind outside it means a client
// and server release mismatch, so it is rejected rather than stored: an
// unknown kind would be pulled forever by nobody and bloat the table.
var replicaKinds = map[string]bool{
	"bookshelf":          true,
	"dictionary":         true,
	"font":               true,
	"texture":            true,
	"opds_catalog":       true,
	"abs_server":         true,
	"custom_translator":  true,
	"translation_prompt": true,
	"custom_tts":         true,
	"settings":           true,
}

// supportedAlgs lists the accepted replica_keys algorithms. Only one exists;
// the client derives PBKDF2-SHA256 with 600k iterations from the salt.
var supportedAlgs = map[string]bool{"pbkdf2-600k-sha256": true}

type ReplicaHandler struct {
	ms store.MetadataStore
}

func NewReplicaHandler(ms store.MetadataStore) *ReplicaHandler {
	return &ReplicaHandler{ms: ms}
}

// GET /api/sync/replicas?kind=&since=
func (h *ReplicaHandler) Get(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserID(r)
	kind := r.URL.Query().Get("kind")
	if kind == "" {
		writeAPIError(w, http.StatusBadRequest, "VALIDATION", "kind query parameter required")
		return
	}
	if !replicaKinds[kind] {
		writeAPIError(w, http.StatusUnprocessableEntity, "UNKNOWN_KIND", "kind="+kind+" is not in the server allowlist")
		return
	}
	since := r.URL.Query().Get("since")
	var sincePtr *string
	if since != "" {
		s := since
		sincePtr = &s
	}
	rows, err := h.ms.PullReplicas(r.Context(), uid, kind, sincePtr, 0)
	if err != nil {
		writeError(w, err)
		return
	}
	out := make([]ReplicaRow, 0, len(rows))
	for _, rr := range rows {
		out = append(out, toReplicaRow(rr))
	}
	writeJSON(w, map[string]interface{}{"rows": out})
}

// POST /api/sync/replicas
// body may contain {"rows":[...]} (upsert + echo) or {"cursors":[{kind,since}]} (batch pull)
func (h *ReplicaHandler) Post(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserID(r)
	var body struct {
		Rows    []ReplicaRow          `json:"rows"`
		Cursors []store.ReplicaCursor `json:"cursors"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeAPIError(w, http.StatusBadRequest, "VALIDATION", "invalid JSON body")
		return
	}
	ctx := r.Context()

	// Batched pull: one request instead of N parallel GETs.
	if len(body.Cursors) > 0 {
		if len(body.Cursors) > maxPullBatch {
			writeAPIError(w, http.StatusRequestEntityTooLarge, "VALIDATION",
				"cursors.length exceeds MAX_PULL_BATCH")
			return
		}
		seen := make(map[string]bool, len(body.Cursors))
		for _, c := range body.Cursors {
			if !replicaKinds[c.Kind] {
				writeAPIError(w, http.StatusUnprocessableEntity, "UNKNOWN_KIND",
					"cursors kind="+c.Kind+" is not in the server allowlist")
				return
			}
			if seen[c.Kind] {
				writeAPIError(w, http.StatusBadRequest, "VALIDATION",
					"cursors kind="+c.Kind+" is duplicated in the batch")
				return
			}
			seen[c.Kind] = true
		}
		results, err := h.ms.PullReplicasBatch(ctx, uid, body.Cursors)
		if err != nil {
			writeError(w, err)
			return
		}
		type batchResult struct {
			Kind string       `json:"kind"`
			Rows []ReplicaRow `json:"rows"`
		}
		out := make([]batchResult, 0, len(results))
		// Emit in cursor order rather than map order so the response is
		// deterministic and matches the requested cursors.
		for _, c := range body.Cursors {
			br := batchResult{Kind: c.Kind, Rows: make([]ReplicaRow, 0, len(results[c.Kind]))}
			for _, rr := range results[c.Kind] {
				br.Rows = append(br.Rows, toReplicaRow(rr))
			}
			out = append(out, br)
		}
		writeJSON(w, map[string]interface{}{"results": out})
		return
	}

	if len(body.Rows) == 0 {
		writeJSON(w, map[string]interface{}{"rows": []ReplicaRow{}})
		return
	}
	if len(body.Rows) > maxPushBatch {
		writeAPIError(w, http.StatusRequestEntityTooLarge, "VALIDATION", "batch size exceeds MAX_PUSH_BATCH")
		return
	}

	nowMs := time.Now().UnixMilli()
	merged := make([]ReplicaRow, 0, len(body.Rows))
	for i, row := range body.Rows {
		if !replicaKinds[row.Kind] {
			writeAPIError(w, http.StatusUnprocessableEntity, "UNKNOWN_KIND",
				"rows["+itoa(i)+"].kind is not in the server allowlist")
			return
		}
		// A row whose HLC sits far from the server clock cannot be ordered
		// against other devices' writes. Rejecting it (409, as the official
		// server does) lets the client re-stamp instead of silently losing
		// the write to a peer that looks newer forever.
		if ms, ok := hlcPhysicalMs(row.UpdatedAtTS); !ok || absDuration(nowMs-ms) > hlcSkewTolerance.Milliseconds() {
			writeAPIError(w, http.StatusConflict, "CLOCK_SKEW",
				"rows["+itoa(i)+"].updated_at_ts physical time is outside the server's tolerance")
			return
		}
		if row.DeletedAtTS != nil {
			if ms, ok := hlcPhysicalMs(*row.DeletedAtTS); !ok || absDuration(nowMs-ms) > hlcSkewTolerance.Milliseconds() {
				writeAPIError(w, http.StatusConflict, "CLOCK_SKEW",
					"rows["+itoa(i)+"].deleted_at_ts physical time is outside the server's tolerance")
				return
			}
		}
		stored, err := h.ms.UpsertReplica(ctx, store.ReplicaRow{
			UserID:        uid,
			Kind:          row.Kind,
			ReplicaID:     row.ReplicaID,
			FieldsJSONB:   jsonRaw(row.FieldsJSONB),
			ManifestJSONB: jsonRawOrNil(row.ManifestJSONB),
			DeletedAtTS:   row.DeletedAtTS,
			Reincarnation: row.Reincarnation,
			UpdatedAtTS:   row.UpdatedAtTS,
			SchemaVersion: row.SchemaVersion,
		})
		if err != nil {
			writeError(w, err)
			return
		}
		merged = append(merged, toReplicaRow(stored))
	}
	// Echo the merged rows, so a pushing device learns what lost the merge.
	writeJSON(w, map[string]interface{}{"rows": merged})
}

// GET /api/sync/replica-keys
func (h *ReplicaHandler) KeysGet(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserID(r)
	rows, err := h.ms.ListReplicaKeys(r.Context(), uid)
	if err != nil {
		writeError(w, err)
		return
	}
	out := make([]ReplicaKeyRow, 0, len(rows))
	for _, k := range rows {
		out = append(out, ReplicaKeyRow{SaltID: k.SaltID, Alg: k.Alg, Salt: k.Salt, CreatedAt: k.CreatedAt})
	}
	writeJSON(w, map[string]interface{}{"rows": out})
}

// POST /api/sync/replica-keys  body {"alg": "..."}
func (h *ReplicaHandler) KeysPost(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserID(r)
	var body struct {
		Alg string `json:"alg"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeAPIError(w, http.StatusBadRequest, "VALIDATION", "invalid JSON body")
		return
	}
	if !supportedAlgs[body.Alg] {
		// Storing an unsupported alg would mint a salt the client cannot use,
		// and the client filters such rows out, surfacing as SALT_NOT_FOUND.
		writeAPIError(w, http.StatusUnprocessableEntity, "UNSUPPORTED_ALG", "Unsupported alg: "+body.Alg)
		return
	}
	saltID := randomHex(8)
	// The client base64-decodes the salt (src/libs/crypto/session.ts). Emitting
	// hex made the derived key material the wrong length, so the envelope a
	// device wrote could not be opened by another.
	rawSalt := make([]byte, 32)
	if _, err := cryptoRead(rawSalt); err != nil {
		writeAPIError(w, http.StatusInternalServerError, "SERVER", "salt generation failed")
		return
	}
	salt := base64.StdEncoding.EncodeToString(rawSalt)
	if err := h.ms.UpsertReplicaKey(r.Context(), uid, body.Alg, saltID, salt); err != nil {
		writeError(w, err)
		return
	}
	rows, err := h.ms.ListReplicaKeys(r.Context(), uid)
	if err != nil {
		writeError(w, err)
		return
	}
	var created store.ReplicaKeyRow
	for _, k := range rows {
		if k.SaltID == saltID {
			created = k
			break
		}
	}
	writeJSONStatus(w, http.StatusCreated, map[string]interface{}{
		"row": ReplicaKeyRow{SaltID: created.SaltID, Alg: created.Alg, Salt: created.Salt, CreatedAt: created.CreatedAt},
	})
}

// DELETE /api/sync/replica-keys
func (h *ReplicaHandler) KeysDelete(w http.ResponseWriter, r *http.Request) {
	uid := middleware.UserID(r)
	if err := h.ms.DeleteReplicaKeys(r.Context(), uid); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, map[string]interface{}{"ok": true})
}

func toReplicaRow(rr store.ReplicaRow) ReplicaRow {
	return ReplicaRow{
		UserID:        rr.UserID,
		Kind:          rr.Kind,
		ReplicaID:     rr.ReplicaID,
		FieldsJSONB:   json.RawMessage(rr.FieldsJSONB),
		ManifestJSONB: json.RawMessage(rr.ManifestJSONB),
		DeletedAtTS:   rr.DeletedAtTS,
		Reincarnation: rr.Reincarnation,
		UpdatedAtTS:   rr.UpdatedAtTS,
		SchemaVersion: rr.SchemaVersion,
	}
}

func jsonRaw(r json.RawMessage) []byte {
	if len(r) == 0 {
		return []byte("{}")
	}
	return []byte(r)
}

// jsonRawOrNil keeps "no manifest" as nil: a NULL manifest means "binaries
// pending" to the client, an empty object would mean "committed and empty".
func jsonRawOrNil(r json.RawMessage) []byte {
	if len(r) == 0 || string(r) == "null" {
		return nil
	}
	return []byte(r)
}
