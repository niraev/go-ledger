// Package httpapi exposes the ledger over HTTP.
package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"regexp"

	"github.com/niraev/go-ledger/internal/ledger"
	"github.com/niraev/go-ledger/internal/postgres"
)

// Store is what the handlers need. *postgres.Store implements it.
type Store interface {
	CreateAccount(ctx context.Context, a ledger.Account) error
	Account(ctx context.Context, id string) (ledger.Account, error)
	Post(ctx context.Context, t ledger.Transaction, key string) (ledger.Transaction, bool, error)
	Reverse(ctx context.Context, id, key string) (ledger.Transaction, bool, error)
	Transaction(ctx context.Context, id string) (ledger.Transaction, error)
	TrialBalance(ctx context.Context) (postgres.TrialBalance, error)
}

var (
	currencyRe = regexp.MustCompile(`^[A-Z]{3}$`)
	accountRe  = regexp.MustCompile(`^[a-z0-9_:.-]{1,64}$`)
)

type server struct {
	store Store
	log   *slog.Logger
}

func New(s Store, log *slog.Logger) http.Handler {
	srv := &server{s, log}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("POST /accounts", srv.createAccount)
	mux.HandleFunc("GET /accounts/{id}", srv.getAccount)
	mux.HandleFunc("POST /transactions", srv.post)
	mux.HandleFunc("GET /transactions/{id}", srv.getTransaction)
	mux.HandleFunc("POST /transactions/{id}/reverse", srv.reverse)
	mux.HandleFunc("GET /trial-balance", srv.trialBalance)
	return mux
}

func (s *server) createAccount(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID            string             `json:"id"`
		Type          ledger.AccountType `json:"type"`
		Currency      string             `json:"currency"`
		AllowNegative bool               `json:"allow_negative"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if !accountRe.MatchString(req.ID) || !ledger.ValidType(req.Type) || !currencyRe.MatchString(req.Currency) {
		writeError(w, http.StatusUnprocessableEntity, "id, type or currency is invalid")
		return
	}
	a := ledger.Account{ID: req.ID, Type: req.Type, Currency: req.Currency, AllowNegative: req.AllowNegative}
	s.reply(w, http.StatusCreated, a, s.store.CreateAccount(r.Context(), a))
}

func (s *server) getAccount(w http.ResponseWriter, r *http.Request) {
	a, err := s.store.Account(r.Context(), r.PathValue("id"))
	s.reply(w, http.StatusOK, a, err)
}

func (s *server) post(w http.ResponseWriter, r *http.Request) {
	key, ok := idempotencyKey(w, r)
	if !ok {
		return
	}
	var req struct {
		Description string         `json:"description"`
		Entries     []ledger.Entry `json:"entries"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	t, created, err := s.store.Post(r.Context(),
		ledger.Transaction{Description: req.Description, Entries: req.Entries}, key)
	s.reply(w, createdOrOK(created), t, err)
}

func (s *server) getTransaction(w http.ResponseWriter, r *http.Request) {
	t, err := s.store.Transaction(r.Context(), r.PathValue("id"))
	s.reply(w, http.StatusOK, t, err)
}

func (s *server) reverse(w http.ResponseWriter, r *http.Request) {
	key, ok := idempotencyKey(w, r)
	if !ok {
		return
	}
	t, created, err := s.store.Reverse(r.Context(), r.PathValue("id"), key)
	s.reply(w, createdOrOK(created), t, err)
}

func (s *server) trialBalance(w http.ResponseWriter, r *http.Request) {
	b, err := s.store.TrialBalance(r.Context())
	s.reply(w, http.StatusOK, b, err)
}

// reply writes v, or turns err into the matching status code.
func (s *server) reply(w http.ResponseWriter, status int, v any, err error) {
	switch {
	case err == nil:
		writeJSON(w, status, v)
	case errors.Is(err, ledger.ErrNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, ledger.ErrAccountExists), errors.Is(err, ledger.ErrAlreadyReversed):
		writeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, ledger.ErrInvalid), errors.Is(err, ledger.ErrUnbalanced),
		errors.Is(err, ledger.ErrCurrencyMismatch), errors.Is(err, ledger.ErrInsufficientFunds),
		errors.Is(err, ledger.ErrKeyReused):
		writeError(w, http.StatusUnprocessableEntity, err.Error())
	default: // unexpected: log the details, don't show them to the caller
		s.log.Error("internal error", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
	}
}

// idempotencyKey is required: a ledger must never guess whether a request is
// a retry or a second, separate payment.
func idempotencyKey(w http.ResponseWriter, r *http.Request) (string, bool) {
	key := r.Header.Get("Idempotency-Key")
	if key == "" || len(key) > 255 {
		writeError(w, http.StatusBadRequest, "Idempotency-Key header is required (max 255 characters)")
		return "", false
	}
	return key, true
}

func createdOrOK(created bool) int {
	if created {
		return http.StatusCreated
	}
	return http.StatusOK // a retry: nothing new was written
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
