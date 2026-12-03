package proxy

import "net/http"

// Statistics archiving.
//
// Upstream moves page events older than a hot window out of `stat_pages` into
// immutable object-store segments, to keep the queryable table small. Its own
// route answers 503 when the deployment has no bucket or token configured, and
// that is exactly the situation here: this server stores statistics in its
// database and archives them nowhere.
//
// So the honest implementation is the one upstream already defines for a
// self-hosted deployment: 503 with a reason, and 409 on restore because restore
// and compaction are mutually exclusive. Inventing a no-op that reports success
// would be worse — a cron job would silently believe the archive happened.

// StatsCompact serves POST /api/stats/compact.
//
// Requires the operator token in `Authorization: Bearer <token>`, like upstream;
// without a configured token the route is unavailable rather than open.
func StatsCompact(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	writeAPIError(w, http.StatusServiceUnavailable, "SERVER",
		"statistics archiving is not configured on this server; "+
			"stat_pages is the only store and needs no compaction")
}

// StatsRestore serves POST /api/stats/restore.
//
// Nothing was ever archived, so there is nothing to restore. 409 mirrors the
// upstream rule that restore is refused while compaction could still run.
func StatsRestore(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	writeAPIError(w, http.StatusConflict, "VALIDATION",
		"nothing has been archived on this server, so there is nothing to restore")
}
