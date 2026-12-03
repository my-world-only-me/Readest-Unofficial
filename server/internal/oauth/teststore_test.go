package oauth

import (
	"testing"

	"readestsync/internal/store"
)

// newTestUserStore builds an in-memory account store for the handler tests.
func newTestUserStore(t *testing.T) (store.UserStore, error) {
	t.Helper()
	ms, err := store.NewSqliteStore(":memory:")
	if err != nil {
		return nil, err
	}
	return ms, nil
}
