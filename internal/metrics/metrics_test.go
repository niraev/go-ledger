package metrics

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/niraev/go-ledger/internal/postgres"
)

func scrape(m *Metrics) string {
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	return rec.Body.String()
}

func TestRequestsUseTheRouteNotThePath(t *testing.T) {
	m := New()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /accounts/{id}", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(404) })
	h := m.Requests(mux)
	for _, path := range []string{"/accounts/a", "/accounts/b", "/nope"} {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", path, nil))
	}
	got := scrape(m)
	for _, want := range []string{
		`http_request_duration_seconds_count{method="GET",route="GET /accounts/{id}",status="404"} 2`,
		`route="unmatched"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s", want)
		}
	}
}

func TestWatchBooks(t *testing.T) {
	m := New()
	results := []func() (postgres.TrialBalance, error){
		func() (postgres.TrialBalance, error) {
			return postgres.TrialBalance{DebitCents: 700, CreditCents: 500, DriftedAccounts: 3}, nil
		},
		// A failed check must not look like healthy books.
		func() (postgres.TrialBalance, error) { return postgres.TrialBalance{}, errors.New("database is down") },
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.WatchBooks(ctx, time.Millisecond, slog.New(slog.DiscardHandler),
		func(context.Context) (postgres.TrialBalance, error) {
			next := results[0]
			results = results[1:]
			if len(results) == 0 {
				cancel()
			}
			return next()
		})

	got := scrape(m)
	for _, want := range []string{
		`ledger_problems{kind="drifted_accounts"} 3`,
		`ledger_problems{kind="unbalanced_cents"} 200`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s", want)
		}
	}
}
