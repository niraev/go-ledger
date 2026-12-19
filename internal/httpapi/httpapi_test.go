package httpapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/niraev/go-ledger/internal/ledger"
)

// fakeStore returns a fixed answer from Post. The embedded nil interface
// means any method a test did not expect will panic.
type fakeStore struct {
	Store
	created bool
	err     error
}

func (f fakeStore) Post(_ context.Context, t ledger.Transaction, _ string) (ledger.Transaction, bool, error) {
	return t, f.created, f.err
}

func TestPostStatusCodes(t *testing.T) {
	const body = `{"description":"x","entries":[]}`
	tests := []struct {
		name, key, body string
		store           fakeStore
		want            int
	}{
		{"created", "k", body, fakeStore{created: true}, http.StatusCreated},
		{"retry", "k", body, fakeStore{created: false}, http.StatusOK},
		{"no key", "", body, fakeStore{}, http.StatusBadRequest},
		{"bad json", "k", `{`, fakeStore{}, http.StatusBadRequest},
		{"unknown field", "k", `{"amount":1}`, fakeStore{}, http.StatusBadRequest},
		{"unbalanced", "k", body, fakeStore{err: ledger.ErrUnbalanced}, http.StatusUnprocessableEntity},
		{"key reused", "k", body, fakeStore{err: ledger.ErrKeyReused}, http.StatusUnprocessableEntity},
		{"wrapped error", "k", body, fakeStore{err: fmt.Errorf("account x: %w", ledger.ErrNotFound)}, http.StatusNotFound},
		{"database down", "k", body, fakeStore{err: errors.New("dial tcp 10.0.0.5")}, http.StatusInternalServerError},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("POST", "/transactions", strings.NewReader(tc.body))
			req.Header.Set("Idempotency-Key", tc.key)
			rec := httptest.NewRecorder()
			New(tc.store, slog.New(slog.NewTextHandler(io.Discard, nil))).ServeHTTP(rec, req)

			if rec.Code != tc.want {
				t.Fatalf("status %d, want %d (%s)", rec.Code, tc.want, rec.Body)
			}
			if strings.Contains(rec.Body.String(), "10.0.0.5") {
				t.Fatal("internal error details leaked to the caller")
			}
		})
	}
}
