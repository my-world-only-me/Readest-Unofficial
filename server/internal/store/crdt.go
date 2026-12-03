package store

import (
	"encoding/json"
	"strconv"
	"strings"
)

// CRDT merge for replica rows.
//
// This is a faithful port of the official server's `crdt_merge_replica` SQL
// function (docker/volumes/db/migrations/005_replica_manifest_cursor_updated_at.sql)
// and of the client's `mergeReplica()` (apps/readest-app/src/libs/crdt.ts).
// Client and server must agree bit for bit: a row merged differently here
// would make two devices converge on different state for the same row.
//
// Properties carried over from the original:
//   - commutative, associative and idempotent on fields_jsonb
//   - remove-wins: a field write never revives a tombstone
//   - unknown fields from either side survive (forward compatibility across
//     schemaVersion bumps)
//   - deviceId breaks ties when two field envelopes share the same HLC

// hlcCompare orders two HLC strings. The packed format (13 hex physical ms,
// 8 hex counter, device id) makes lexicographic order match temporal order.
func hlcCompare(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}

// hlcMaxPtr returns the greater of two optional HLCs; nil loses.
func hlcMaxPtr(a, b *string) *string {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	if hlcCompare(*a, *b) >= 0 {
		return a
	}
	return b
}

// hlcMaxString returns the greater of two HLC strings, where "" means absent.
func hlcMaxString(a, b string) string {
	if a == "" {
		return b
	}
	if b == "" {
		return a
	}
	if hlcCompare(a, b) >= 0 {
		return a
	}
	return b
}

// hlcParsePhysicalMs extracts the physical component (epoch ms) of an HLC.
// It reports false for a malformed value rather than panicking: replicas
// arrive from clients, and a bad HLC must be rejected at the API edge, not
// crash the store.
func hlcParsePhysicalMs(h string) (int64, bool) {
	dash1 := strings.IndexByte(h, '-')
	if dash1 <= 0 {
		return 0, false
	}
	ms, err := strconv.ParseInt(h[:dash1], 16, 64)
	if err != nil {
		return 0, false
	}
	return ms, true
}

// fieldEnvelope is one entry of fields_jsonb: {v: <any>, t: <Hlc>, s: <deviceId>}.
type fieldEnvelope struct {
	V json.RawMessage `json:"v"`
	T string          `json:"t"`
	S string          `json:"s"`
}

// fieldsObject is fields_jsonb as a whole.
type fieldsObject map[string]fieldEnvelope

// pickFieldEnvelope returns the winning envelope: greater `t` wins, and on an
// equal `t` the greater `s` (deviceId) breaks the tie. This mirrors
// pickWinner() in src/libs/crdt.ts and crdt_merge_fields() in the SQL.
func pickFieldEnvelope(a, b fieldEnvelope) fieldEnvelope {
	if cmp := hlcCompare(a.T, b.T); cmp > 0 {
		return a
	} else if cmp < 0 {
		return b
	}
	if a.S >= b.S {
		return a
	}
	return b
}

// mergeFields is a per-key field-level LWW merge, preserving keys present on
// either side.
func mergeFields(local, remote fieldsObject) fieldsObject {
	out := make(fieldsObject, len(local)+len(remote))
	for k, v := range local {
		out[k] = v
	}
	for k, v := range remote {
		if existing, ok := out[k]; ok {
			out[k] = pickFieldEnvelope(existing, v)
		} else {
			out[k] = v
		}
	}
	return out
}

// computeUpdatedAt returns max(field HLCs, deletedAt) — the content clock.
func computeUpdatedAt(fields fieldsObject, deletedAt *string) string {
	var max string
	for _, env := range fields {
		max = hlcMaxString(max, env.T)
	}
	if deletedAt != nil {
		max = hlcMaxString(max, *deletedAt)
	}
	return max
}

// decodeFields parses fields_jsonb. An absent or empty value is an empty
// object; a malformed value keeps the raw bytes so no data is destroyed by a
// merge (the caller stores the merged encoding only when both sides parsed).
func decodeFields(raw []byte) (fieldsObject, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return fieldsObject{}, true
	}
	var out fieldsObject
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, false
	}
	if out == nil {
		out = fieldsObject{}
	}
	return out, true
}

func encodeFields(f fieldsObject) []byte {
	if f == nil {
		return []byte("{}")
	}
	b, err := json.Marshal(f)
	if err != nil {
		return []byte("{}")
	}
	return b
}

// mergeReplicaRow merges `incoming` into `existing` following mergeReplica()
// in src/libs/crdt.ts and crdt_merge_replica() in migration 005.
//
// The returned row carries the merged state; the caller persists it.
func mergeReplicaRow(existing, incoming ReplicaRow) ReplicaRow {
	merged := existing

	// fields_jsonb: per-key LWW. If either side fails to decode, keep the
	// side that does rather than flattening the row to {}.
	localFields, localOK := decodeFields(existing.FieldsJSONB)
	remoteFields, remoteOK := decodeFields(incoming.FieldsJSONB)
	switch {
	case localOK && remoteOK:
		merged.FieldsJSONB = encodeFields(mergeFields(localFields, remoteFields))
	case remoteOK:
		merged.FieldsJSONB = encodeFields(remoteFields)
	}

	// deleted_at_ts: remove-wins, monotonically increasing.
	merged.DeletedAtTS = hlcMaxPtr(existing.DeletedAtTS, incoming.DeletedAtTS)

	// schema_version: never downgrade.
	if incoming.SchemaVersion > merged.SchemaVersion {
		merged.SchemaVersion = incoming.SchemaVersion
	}

	// reincarnation: the newest non-null token wins, but only while it is
	// newer than the merged tombstone. A newer tombstone clears it.
	type candidate struct {
		token string
		ts    string
	}
	var candidates []candidate
	if existing.Reincarnation != nil && *existing.Reincarnation != "" {
		candidates = append(candidates, candidate{*existing.Reincarnation, existing.UpdatedAtTS})
	}
	if incoming.Reincarnation != nil && *incoming.Reincarnation != "" {
		candidates = append(candidates, candidate{*incoming.Reincarnation, incoming.UpdatedAtTS})
	}
	var winning *candidate
	for i := range candidates {
		if winning == nil || hlcCompare(candidates[i].ts, winning.ts) >= 0 {
			winning = &candidates[i]
		}
	}
	if winning != nil && (merged.DeletedAtTS == nil || hlcCompare(winning.ts, *merged.DeletedAtTS) > 0) {
		token := winning.token
		merged.Reincarnation = &token
	} else {
		merged.Reincarnation = nil
	}

	// manifest_jsonb: an incoming null means "no manifest update" and must
	// never clear a committed manifest. Otherwise the newer row timestamp wins.
	switch {
	case len(incoming.ManifestJSONB) == 0:
		// keep existing (including nil)
	case len(existing.ManifestJSONB) == 0:
		merged.ManifestJSONB = incoming.ManifestJSONB
	case hlcCompare(incoming.UpdatedAtTS, existing.UpdatedAtTS) > 0:
		merged.ManifestJSONB = incoming.ManifestJSONB
	}

	// updated_at_ts keeps the max row-operation HLC so manifest-only changes
	// still advance the pull cursor (migration 005's whole point).
	contentTs := computeUpdatedAt(func() fieldsObject {
		f, ok := decodeFields(merged.FieldsJSONB)
		if !ok {
			return fieldsObject{}
		}
		return f
	}(), merged.DeletedAtTS)
	merged.UpdatedAtTS = hlcMaxString(
		hlcMaxString(existing.UpdatedAtTS, incoming.UpdatedAtTS),
		contentTs,
	)
	return merged
}

// stripCipherEnvelopes removes every field whose `v` slot is a cipher envelope
// (an object carrying an `alg` key), preserving all plaintext fields.
//
// This mirrors replica_keys_forget() in
// docker/volumes/db/migrations/010_replica_keys_forget.sql: forgetting the sync
// passphrase must burn the ciphertext it protected, not just the salt.
func stripCipherEnvelopes(raw []byte) ([]byte, bool) {
	fields, ok := decodeFields(raw)
	if !ok {
		return raw, false
	}
	changed := false
	out := make(fieldsObject, len(fields))
	for k, env := range fields {
		if isCipherEnvelope(env.V) {
			changed = true
			continue
		}
		out[k] = env
	}
	if !changed {
		return raw, false
	}
	return encodeFields(out), true
}

// isCipherEnvelope reports whether a field's `v` slot holds a cipher envelope,
// identified by the presence of an `alg` key.
func isCipherEnvelope(v json.RawMessage) bool {
	if len(v) == 0 || v[0] != '{' {
		return false
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(v, &probe); err != nil {
		return false
	}
	_, ok := probe["alg"]
	return ok
}
