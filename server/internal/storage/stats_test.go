package storage

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http/httptest"
	"strings"
	"testing"

	"readestsync/internal/auth"
)

// nopReader yields `n` zero bytes without allocating them.
func nopReader(n int64) io.Reader { return io.LimitReader(zeroReader{}, n) }

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 0
	}
	return len(p), nil
}

// statsFor calls the stats handler as an account with the given plan.
func statsFor(t *testing.T, h *StorageHandler, uid, plan string) *httptest.ResponseRecorder {
	t.Helper()
	svc := auth.NewService("test-secret")
	tok, err := svc.IssueTokenWithQuota(uid, "a@example.com", plan, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := svc.VerifyToken(tok)
	if err != nil {
		t.Fatal(err)
	}
	req := authed("GET", "/api/storage/stats", nil, tok)
	req = req.WithContext(auth.WithClaims(req.Context(), claims))
	rec := httptest.NewRecorder()
	h.Stats(rec, req)
	return rec
}

var _ = strings.Contains

// TestStatsPercentageIsRounded: the client prints stats.usagePercentage verbatim
// (StorageManager.tsx), so an unrounded float renders as
// "0.07450820412486792%" in the UI.
func TestStatsPercentageIsRounded(t *testing.T) {
	h, _, _ := newURLHandler(t, "")
	// 15.3 MB against a 20 GB pro allowance is the case that exposed this.
	const used = 15_300_000
	if err := h.fs.Put(context.Background(),
		"owner/Readest/Books/h1/book.epub", nopReader(used), used); err != nil {
		t.Fatal(err)
	}

	rec := statsFor(t, h, "owner", "pro")
	if len(rec.Body.Bytes()) == 0 {
		t.Fatal("no body")
	}
	var body struct {
		UsagePercentage float64 `json:"usagePercentage"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	// Two decimals at most. Compared with a tolerance: 0.07*100 is 7.000000000001
	// in float64, so an exact integer test would reject a correct value.
	scaled := body.UsagePercentage * 100
	if diff := scaled - math.Round(scaled); math.Abs(diff) > 1e-6 {
		t.Fatalf("percentage has more than two decimals: %v", body.UsagePercentage)
	}
	if body.UsagePercentage <= 0 {
		t.Fatalf("a non-empty account reported %v%%", body.UsagePercentage)
	}
}

// TestStatsPercentageNeverZeroWhenUsed: "0%" beside a non-zero file count reads
// as a bug, so a tiny usage still shows a positive figure.
func TestStatsPercentageNeverZeroWhenUsed(t *testing.T) {
	h, _, _ := newURLHandler(t, "")
	// One byte against 20GB rounds to 0.00 at two decimals.
	if err := h.fs.Put(context.Background(),
		"owner/Readest/Books/h1/tiny.epub", nopReader(1), 1); err != nil {
		t.Fatal(err)
	}
	rec := statsFor(t, h, "owner", "pro")
	var body struct {
		UsagePercentage float64 `json:"usagePercentage"`
	}
	json.Unmarshal(rec.Body.Bytes(), &body)
	if body.UsagePercentage == 0 {
		t.Fatal("reported 0% while a file is stored")
	}
}

// TestStatsQuotaFollowsPlan: the bar and the upload rejection must use the same
// number, so the quota reported here has to come from the plan.
func TestStatsQuotaFollowsPlan(t *testing.T) {
	h, _, _ := newURLHandler(t, "")
	for plan, want := range map[string]float64{
		"free": 500 * 1024 * 1024,
		"plus": 5 * 1024 * 1024 * 1024,
		"pro":  20 * 1024 * 1024 * 1024,
	} {
		rec := statsFor(t, h, "owner", plan)
		var body struct {
			Quota float64 `json:"quota"`
		}
		json.Unmarshal(rec.Body.Bytes(), &body)
		if body.Quota != want {
			t.Fatalf("plan %q reported quota %v, want %v", plan, body.Quota, want)
		}
	}
}
