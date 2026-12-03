package oauth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"sync"
	"time"
)

// stateTTL bounds how long a started flow may take. A user who abandons the
// provider's consent screen and comes back an hour later must start over
// rather than replay a stale state.
const stateTTL = 10 * time.Minute

// replayWindow is how long a completed flow stays answerable.
//
// A browser that reaches the callback and is then handed a custom-scheme redirect
// it cannot load (readest://…) may re-request the callback URL. Android browsers
// do exactly that: the same code and state arrive twice within the same second,
// the first 302 spends the flow, and the second — the one whose page the user
// actually looks at — would otherwise read "This sign-in link has expired" even
// though the token pair was already minted and delivered.
//
// Within this window a replay gets the SAME answer, so whichever request the
// browser ends up showing succeeds. It is deliberately short: it exists to absorb
// that retry, not to make state reusable.
const replayWindow = 2 * time.Minute

// maxPendingFlows bounds memory: a flow is one small struct, and 4096
// simultaneous half-finished logins is already far beyond a self-hosted
// deployment's needs.
const maxPendingFlows = 4096

// ErrStateNotFound is returned when a callback presents an unknown, expired or
// already-used state.
var ErrStateNotFound = errors.New("unknown or expired oauth state")

// pendingFlow is one in-progress authorization. It holds everything the
// callback needs that must not round-trip through the browser: the PKCE
// verifier, where to send the user afterwards, and which device started it.
type pendingFlow struct {
	Provider     string
	RedirectTo   string
	CodeVerifier string
	DeviceID     string
	CreatedAt    time.Time
}

// StateStore keeps pending flows in memory.
//
// In-memory is deliberate for a single-binary self-hosted server: a flow only
// has to survive the round trip to the provider, which takes seconds. A flow
// does NOT survive a restart, and in that case the user simply logs in again —
// no data is at risk. A multi-replica deployment would need a shared store;
// that is called out in the README rather than guessed at here.
type StateStore struct {
	mu    sync.Mutex
	flows map[string]pendingFlow
	// results remembers what a finished flow answered, so a browser retrying the
	// callback gets the same redirect instead of an expiry page. See replayWindow.
	results map[string]flowResult
}

// flowResult is the answer a completed flow already gave.
type flowResult struct {
	Token      string
	Refresh    string
	Email      string
	RedirectTo string
	At         time.Time
}

// NewStateStore builds an empty store.
func NewStateStore() *StateStore {
	return &StateStore{
		flows:   make(map[string]pendingFlow),
		results: make(map[string]flowResult),
	}
}

// Create registers a new flow and returns its opaque state token plus the PKCE
// code challenge to send to the provider.
func (s *StateStore) Create(provider, redirectTo, deviceID string) (state, challenge string, err error) {
	verifier, err := randomToken(32)
	if err != nil {
		return "", "", err
	}
	state, err = randomToken(24)
	if err != nil {
		return "", "", err
	}
	sum := sha256.Sum256([]byte(verifier))
	challenge = base64.RawURLEncoding.EncodeToString(sum[:])

	s.mu.Lock()
	defer s.mu.Unlock()
	s.evictLocked()
	if len(s.flows) >= maxPendingFlows {
		return "", "", errors.New("too many pending oauth flows")
	}
	s.flows[state] = pendingFlow{
		Provider:     provider,
		RedirectTo:   redirectTo,
		CodeVerifier: verifier,
		DeviceID:     deviceID,
		CreatedAt:    time.Now(),
	}
	return state, challenge, nil
}

// Consume validates and removes a flow. It is single-use by construction: a
// replayed callback finds nothing and is rejected.
func (s *StateStore) Consume(state string) (pendingFlow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	flow, ok := s.flows[state]
	if !ok {
		return pendingFlow{}, ErrStateNotFound
	}
	delete(s.flows, state)
	if time.Since(flow.CreatedAt) > stateTTL {
		return pendingFlow{}, ErrStateNotFound
	}
	return flow, nil
}

// evictLocked drops expired flows. Called with the lock held.
func (s *StateStore) evictLocked() {
	cutoff := time.Now().Add(-replayWindow)
	for k, r := range s.results {
		if r.At.Before(cutoff) {
			delete(s.results, k)
		}
	}
	if len(s.flows) < maxPendingFlows {
		return
	}
	flowCutoff := time.Now().Add(-stateTTL)
	for k, f := range s.flows {
		if f.CreatedAt.Before(flowCutoff) {
			delete(s.flows, k)
		}
	}
}

// Remember records what a completed flow answered, so the same callback URL can
// be answered again within replayWindow.
func (s *StateStore) Remember(state, token, refresh, email, redirectTo string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.evictLocked()
	s.results[state] = flowResult{Token: token, Refresh: refresh, Email: email, RedirectTo: redirectTo, At: time.Now()}
}

// Recall returns the answer a completed flow already gave, if it is still inside
// replayWindow.
//
// This is what makes an Android browser's retry work: the browser re-requests the
// callback after being handed a readest:// redirect it cannot load, and by then
// the state is spent. Answering with the same token pair turns that retry from an
// error page into the sign-in the user was waiting for.
func (s *StateStore) Recall(state string) (flowResult, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.results[state]
	if !ok {
		return flowResult{}, false
	}
	if time.Since(r.At) > replayWindow {
		delete(s.results, state)
		return flowResult{}, false
	}
	return r, true
}

// randomToken returns n bytes of CSPRNG output, URL-safe and unpadded.
func randomToken(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
