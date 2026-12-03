package oauth

import "encoding/json"

// mustMarshal encodes v, falling back to a fixed error object. Only used for
// small, known-good payloads.
func mustMarshal(v interface{}) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		return []byte(`{"error":"encoding failed","code":"SERVER"}`)
	}
	return b
}
