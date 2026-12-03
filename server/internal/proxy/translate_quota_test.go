package proxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"readestsync/internal/auth"
)

// fakeUsage is an in-memory TranslationUsageStore.
type fakeUsage struct {
	mu   sync.Mutex
	used map[string]int64
	// fail makes AddTranslationChars return an error, to prove a bookkeeping
	// failure does not turn into "quota exceeded".
	fail bool
}

func newFakeUsage() *fakeUsage { return &fakeUsage{used: map[string]int64{}} }

func (f *fakeUsage) AddTranslationChars(_ context.Context, uid, day string, n int64) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return 0, context.DeadlineExceeded
	}
	k := uid + "|" + day
	f.used[k] += n
	return f.used[k], nil
}

func (f *fakeUsage) GetTranslationChars(_ context.Context, uid, day string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.used[uid+"|"+day], nil
}

func (f *fakeUsage) DeleteTranslationUsage(_ context.Context, uid string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for k := range f.used {
		if strings.HasPrefix(k, uid+"|") {
			delete(f.used, k)
		}
	}
	return nil
}

// reqWithPlan builds a request carrying verified claims.
//
// Subject must be set: chargeTranslation allows the request through when there is
// no account to charge (a deployment without the counter must keep working), so a
// claims value with an empty Subject would silently skip enforcement and make
// these tests pass for the wrong reason.
func reqWithPlan(plan string) *http.Request {
	r := httptest.NewRequest("POST", "/api/deepl/translate", nil)
	claims := &auth.Claims{Plan: plan}
	claims.Subject = "u_test"
	return r.WithContext(auth.WithClaims(r.Context(), claims))
}

// TestTranslationQuotaByPlan pins the table against the client's own constants
// (services/constants.ts:DEFAULT_DAILY_TRANSLATION_QUOTA).
func TestTranslationQuotaByPlan(t *testing.T) {
	withServices(t, ServiceConfig{})
	cases := map[string]int64{
		"free":     10 * 1024,
		"plus":     100 * 1024,
		"pro":      500 * 1024,
		"purchase": 0,
	}
	for plan, want := range cases {
		if got := translationQuotaFor(plan); got != want {
			t.Fatalf("plan %q quota = %d, want %d", plan, got, want)
		}
	}
	// An unknown plan gets the pro allowance, matching how this server issues
	// tokens by default.
	if got := translationQuotaFor("unknown"); got != TranslationQuotaPro {
		t.Fatalf("unknown plan quota = %d, want pro", got)
	}
}

// TestTranslationFixedQuotaOverrides: the operator's value wins over the plan
// table, which is what the variable means upstream.
func TestTranslationFixedQuotaOverrides(t *testing.T) {
	withServices(t, ServiceConfig{TranslationFixedQuota: 1234})
	for _, plan := range []string{"free", "plus", "pro"} {
		if got := translationQuotaFor(plan); got != 1234 {
			t.Fatalf("plan %q quota = %d, want the configured 1234", plan, got)
		}
	}
}

// TestTranslationQuotaIsEnforcedAcrossRequests is the point of the feature: the
// allowance must hold no matter what the client's local counter says.
func TestTranslationQuotaIsEnforcedAcrossRequests(t *testing.T) {
	withServices(t, ServiceConfig{TranslationFixedQuota: 100})
	usage := newFakeUsage()
	SetTranslationUsageStore(usage)
	t.Cleanup(func() { SetTranslationUsageStore(nil) })

	// 60 characters, twice: the second must be refused.
	if ok, used, limit := chargeTranslation(context.Background(), reqWithPlan("pro"), 60); !ok {
		t.Fatalf("first request refused (used=%d limit=%d)", used, limit)
	}
	ok, used, limit := chargeTranslation(context.Background(), reqWithPlan("pro"), 60)
	if ok {
		t.Fatalf("second request allowed past the limit (used=%d limit=%d)", used, limit)
	}
	if used != 120 {
		t.Fatalf("usage = %d, want 120", used)
	}
}

// TestTranslationQuotaPurchasePlanRefusesEverything: `purchase: 0` in the client
// table means no translation allowance at all.
func TestTranslationQuotaPurchasePlanRefusesEverything(t *testing.T) {
	withServices(t, ServiceConfig{})
	SetTranslationUsageStore(newFakeUsage())
	t.Cleanup(func() { SetTranslationUsageStore(nil) })

	if ok, _, limit := chargeTranslation(context.Background(), reqWithPlan("purchase"), 1); ok {
		t.Fatalf("the purchase plan was allowed to translate (limit=%d)", limit)
	}
}

// TestTranslationQuotaStoreFailureDoesNotBlock: a bookkeeping error must not be
// reported as "quota exceeded" — that would take translation down for everyone
// during a database hiccup.
func TestTranslationQuotaStoreFailureDoesNotBlock(t *testing.T) {
	withServices(t, ServiceConfig{TranslationFixedQuota: 100})
	usage := newFakeUsage()
	usage.fail = true
	SetTranslationUsageStore(usage)
	t.Cleanup(func() { SetTranslationUsageStore(nil) })

	if ok, _, _ := chargeTranslation(context.Background(), reqWithPlan("pro"), 10); !ok {
		t.Fatal("a store failure blocked the request")
	}
}

// TestTranslationQuotaDisabledWithoutStore: a deployment with no counter keeps
// working, so adding this must not break an existing install.
func TestTranslationQuotaDisabledWithoutStore(t *testing.T) {
	withServices(t, ServiceConfig{TranslationFixedQuota: 100})
	SetTranslationUsageStore(nil)

	if ok, _, _ := chargeTranslation(context.Background(), reqWithPlan("pro"), 999999); !ok {
		t.Fatal("with no store the request must be allowed")
	}
}

// TestDeepLReturnsQuotaExceeded: the endpoint answers 429 with the numbers, not a
// generic error, so the client can explain it.
func TestDeepLReturnsQuotaExceeded(t *testing.T) {
	withServices(t, ServiceConfig{TranslationFixedQuota: 5})
	SetTranslationUsageStore(newFakeUsage())
	t.Cleanup(func() { SetTranslationUsageStore(nil) })

	r := httptest.NewRequest("POST", "/api/deepl/translate",
		strings.NewReader(`{"text":["abcdefghij"],"target_lang":"ZH"}`))
	claims := &auth.Claims{Plan: "pro"}
	claims.Subject = "u_test"
	r = r.WithContext(auth.WithClaims(r.Context(), claims))
	rec := httptest.NewRecorder()
	DeepLTranslate(rec, r)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("got %d, want 429: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "QUOTA_EXCEEDED") {
		t.Fatalf("the code is missing: %s", rec.Body.String())
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Fatal("Retry-After is missing")
	}
}

// TestDeepLCountsCharactersNotBytes: a Chinese string must cost what the client
// counts, not 3x for UTF-8.
func TestDeepLCountsCharactersNotBytes(t *testing.T) {
	withServices(t, ServiceConfig{TranslationFixedQuota: 300})
	usage := newFakeUsage()
	SetTranslationUsageStore(usage)
	t.Cleanup(func() { SetTranslationUsageStore(nil) })

	// 10 Chinese characters = 30 bytes but 10 characters.
	r := httptest.NewRequest("POST", "/api/deepl/translate",
		strings.NewReader(`{"text":["一二三四五六七八九十"],"target_lang":"EN"}`))
	claims := &auth.Claims{Plan: "pro"}
	claims.Subject = "u_test"
	r = r.WithContext(auth.WithClaims(r.Context(), claims))
	rec := httptest.NewRecorder()
	DeepLTranslate(rec, r)
	if rec.Code == http.StatusTooManyRequests {
		t.Fatalf("a 10-character request was refused under a 300-character limit")
	}
	used, _ := usage.GetTranslationChars(context.Background(), "u_test", translationUsageDay())
	if used != 10 {
		t.Fatalf("charged %d characters, want 10", used)
	}
}
