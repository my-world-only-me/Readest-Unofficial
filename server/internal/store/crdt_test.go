package store

import (
	"encoding/json"
	"testing"
)

func hlc(ms int64, counter int, device string) string {
	// 13 hex digits of physical ms, 8 of counter — the client's packing.
	const hexDigits = "0123456789abcdef"
	out := make([]byte, 13)
	v := uint64(ms)
	for i := 12; i >= 0; i-- {
		out[i] = hexDigits[v&0xf]
		v >>= 4
	}
	cnt := make([]byte, 8)
	c := uint64(counter)
	for i := 7; i >= 0; i-- {
		cnt[i] = hexDigits[c&0xf]
		c >>= 4
	}
	return string(out) + "-" + string(cnt) + "-" + device
}

func fields(t *testing.T, raw string) fieldsObject {
	t.Helper()
	f, ok := decodeFields([]byte(raw))
	if !ok {
		t.Fatalf("decodeFields failed on %s", raw)
	}
	return f
}

func TestHlcCompare(t *testing.T) {
	a := hlc(100, 0, "dev-a")
	b := hlc(100, 1, "dev-a")
	c := hlc(101, 0, "dev-a")
	if hlcCompare(a, b) >= 0 {
		t.Fatal("counter must break a physical-time tie")
	}
	if hlcCompare(b, c) >= 0 {
		t.Fatal("physical time dominates the counter")
	}
	if hlcCompare(a, a) != 0 {
		t.Fatal("compare must be reflexive")
	}
}

// TestMergeFieldsKeepsBothSides is the core property a whole-row overwrite
// broke: two devices editing DIFFERENT fields must both keep their edit.
func TestMergeFieldsKeepsBothSides(t *testing.T) {
	local := fields(t, `{"a":{"v":"local","t":"`+hlc(100, 0, "dev-a")+`","s":"dev-a"}}`)
	remote := fields(t, `{"b":{"v":"remote","t":"`+hlc(101, 0, "dev-b")+`","s":"dev-b"}}`)
	merged := mergeFields(local, remote)
	if _, ok := merged["a"]; !ok {
		t.Fatal("local-only field was dropped")
	}
	if _, ok := merged["b"]; !ok {
		t.Fatal("remote-only field was dropped")
	}
}

// TestMergeFieldsSameKeyNewerWins: the same field on both sides resolves on
// the HLC, not on which row arrived later.
func TestMergeFieldsSameKeyNewerWins(t *testing.T) {
	local := fields(t, `{"a":{"v":"old","t":"`+hlc(100, 0, "dev-a")+`","s":"dev-a"}}`)
	remote := fields(t, `{"a":{"v":"new","t":"`+hlc(101, 0, "dev-b")+`","s":"dev-b"}}`)
	merged := mergeFields(local, remote)
	var got string
	json.Unmarshal(merged["a"].V, &got)
	if got != "new" {
		t.Fatalf("newer value lost: got %q", got)
	}
	// Commutativity: merging in the other direction must agree.
	merged2 := mergeFields(remote, local)
	var got2 string
	json.Unmarshal(merged2["a"].V, &got2)
	if got2 != "new" {
		t.Fatalf("merge is not commutative: %q", got2)
	}
}

// TestMergeFieldsDeviceIdTiebreak: identical HLCs are broken by deviceId, the
// same rule the SQL and the client use, so all three converge.
func TestMergeFieldsDeviceIdTiebreak(t *testing.T) {
	same := hlc(100, 0, "same")
	local := fields(t, `{"a":{"v":"from-a","t":"`+same+`","s":"dev-a"}}`)
	remote := fields(t, `{"a":{"v":"from-b","t":"`+same+`","s":"dev-b"}}`)
	merged := mergeFields(local, remote)
	var got string
	json.Unmarshal(merged["a"].V, &got)
	if got != "from-b" {
		t.Fatalf("greater deviceId must win the tie: got %q", got)
	}
}

// TestMergeReplicaRowTombstoneWins: a field write never revives a removed row.
func TestMergeReplicaRowTombstoneWins(t *testing.T) {
	existing := ReplicaRow{
		FieldsJSONB: []byte(`{"a":{"v":"x","t":"` + hlc(100, 0, "dev-a") + `","s":"dev-a"}}`),
		DeletedAtTS: strPtr(hlc(200, 0, "dev-a")),
		UpdatedAtTS: hlc(200, 0, "dev-a"),
	}
	incoming := ReplicaRow{
		FieldsJSONB: []byte(`{"b":{"v":"y","t":"` + hlc(150, 0, "dev-b") + `","s":"dev-b"}}`),
		UpdatedAtTS: hlc(150, 0, "dev-b"),
	}
	merged := mergeReplicaRow(existing, incoming)
	if merged.DeletedAtTS == nil || *merged.DeletedAtTS != hlc(200, 0, "dev-a") {
		t.Fatalf("tombstone was cleared or lowered: %v", merged.DeletedAtTS)
	}
	// A newer tombstone from the incoming side must win.
	newer := ReplicaRow{DeletedAtTS: strPtr(hlc(300, 0, "dev-b")), UpdatedAtTS: hlc(300, 0, "dev-b")}
	merged2 := mergeReplicaRow(existing, newer)
	if merged2.DeletedAtTS == nil || *merged2.DeletedAtTS != hlc(300, 0, "dev-b") {
		t.Fatalf("newer tombstone lost: %v", merged2.DeletedAtTS)
	}
}

// TestMergeReplicaRowSchemaVersionNeverDowngrades: an older client must not
// roll the row's schema back.
func TestMergeReplicaRowSchemaVersionNeverDowngrades(t *testing.T) {
	existing := ReplicaRow{SchemaVersion: 3, UpdatedAtTS: hlc(100, 0, "dev-a"), FieldsJSONB: []byte("{}")}
	incoming := ReplicaRow{SchemaVersion: 1, UpdatedAtTS: hlc(200, 0, "dev-b"), FieldsJSONB: []byte("{}")}
	if got := mergeReplicaRow(existing, incoming).SchemaVersion; got != 3 {
		t.Fatalf("schema_version downgraded to %d", got)
	}
}

// TestMergeReplicaRowNullManifestKeepsCommitted: a metadata-only push carries
// no manifest and must not erase one that is already committed.
func TestMergeReplicaRowNullManifestKeepsCommitted(t *testing.T) {
	existing := ReplicaRow{
		ManifestJSONB: []byte(`{"files":[]}`),
		UpdatedAtTS:   hlc(100, 0, "dev-a"),
		FieldsJSONB:   []byte("{}"),
	}
	incoming := ReplicaRow{UpdatedAtTS: hlc(200, 0, "dev-b"), FieldsJSONB: []byte("{}")}
	merged := mergeReplicaRow(existing, incoming)
	if string(merged.ManifestJSONB) != `{"files":[]}` {
		t.Fatalf("committed manifest was cleared: %s", merged.ManifestJSONB)
	}
	// A newer manifest replaces it.
	newer := ReplicaRow{
		ManifestJSONB: []byte(`{"files":[1]}`),
		UpdatedAtTS:   hlc(300, 0, "dev-c"),
		FieldsJSONB:   []byte("{}"),
	}
	merged2 := mergeReplicaRow(existing, newer)
	if string(merged2.ManifestJSONB) != `{"files":[1]}` {
		t.Fatalf("newer manifest lost: %s", merged2.ManifestJSONB)
	}
}

// TestMergeReplicaRowReincarnation: a plain edit push (no token) must not erase
// a revival token; a newer tombstone must.
func TestMergeReplicaRowReincarnation(t *testing.T) {
	token := "reinc-1"
	existing := ReplicaRow{
		Reincarnation: &token,
		UpdatedAtTS:   hlc(100, 0, "dev-a"),
		FieldsJSONB:   []byte("{}"),
	}
	incoming := ReplicaRow{UpdatedAtTS: hlc(150, 0, "dev-b"), FieldsJSONB: []byte("{}")}
	merged := mergeReplicaRow(existing, incoming)
	if merged.Reincarnation == nil || *merged.Reincarnation != token {
		t.Fatalf("reincarnation token erased by a token-less push: %v", merged.Reincarnation)
	}
	// A newer tombstone clears it.
	tomb := hlc(400, 0, "dev-c")
	removal := ReplicaRow{DeletedAtTS: &tomb, UpdatedAtTS: tomb, FieldsJSONB: []byte("{}")}
	merged2 := mergeReplicaRow(existing, removal)
	if merged2.Reincarnation != nil {
		t.Fatalf("tombstone did not clear reincarnation: %v", *merged2.Reincarnation)
	}
}

// TestMergeReplicaRowUpdatedAtAdvancesForManifestOnly: a manifest-only change
// must move the pull cursor, or a device that already pulled the metadata row
// never learns the binaries are ready (migration 005's reason for existing).
func TestMergeReplicaRowUpdatedAtAdvancesForManifestOnly(t *testing.T) {
	existing := ReplicaRow{
		ManifestJSONB: []byte(`{"files":[]}`),
		UpdatedAtTS:   hlc(100, 0, "dev-a"),
		FieldsJSONB:   []byte(`{"a":{"v":1,"t":"` + hlc(100, 0, "dev-a") + `","s":"dev-a"}}`),
	}
	manifestTs := hlc(250, 0, "dev-b")
	incoming := ReplicaRow{
		ManifestJSONB: []byte(`{"files":[1]}`),
		UpdatedAtTS:   manifestTs,
		FieldsJSONB:   []byte("{}"),
	}
	merged := mergeReplicaRow(existing, incoming)
	if merged.UpdatedAtTS != manifestTs {
		t.Fatalf("cursor did not advance to the manifest HLC: got %s want %s", merged.UpdatedAtTS, manifestTs)
	}
}

// TestStripCipherEnvelopes: forgetting the passphrase keeps plaintext fields
// and drops only cipher envelopes.
func TestStripCipherEnvelopes(t *testing.T) {
	raw := []byte(`{
		"secret": {"v":{"c":"a","i":"b","s":"c","alg":"pbkdf2-600k-sha256","h":"d"},"t":"` + hlc(1, 0, "d") + `","s":"d"},
		"plain":  {"v":"hello","t":"` + hlc(1, 0, "d") + `","s":"d"}
	}`)
	out, changed := stripCipherEnvelopes(raw)
	if !changed {
		t.Fatal("expected a change")
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("result is not valid JSON: %s", out)
	}
	if _, still := got["secret"]; still {
		t.Fatal("cipher envelope survived")
	}
	if _, ok := got["plain"]; !ok {
		t.Fatal("plaintext field was dropped")
	}
	// A row with no ciphertext is left byte-identical.
	untouched := []byte(`{"plain":{"v":"x","t":"` + hlc(1, 0, "d") + `","s":"d"}}`)
	if _, changed := stripCipherEnvelopes(untouched); changed {
		t.Fatal("plaintext-only row reported as changed")
	}
}

func strPtr(s string) *string { return &s }
