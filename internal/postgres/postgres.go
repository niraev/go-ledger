// Package postgres stores the ledger in PostgreSQL.
package postgres

import (
	"context"
	"crypto/rand"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"time"

	"github.com/lib/pq"

	"github.com/niraev/go-ledger/internal/ledger"
)

//go:embed schema.sql
var schema string

type Store struct{ db *sql.DB }

func New(db *sql.DB) *Store { return &Store{db: db} }

// Migrate creates the tables the first time it runs. The advisory lock makes
// it safe for several instances to start at the same moment.
func (s *Store) Migrate(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(727002)`); err != nil {
		return err
	}
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT to_regclass('accounts') IS NOT NULL`).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return nil
	}
	if _, err := tx.ExecContext(ctx, schema); err != nil {
		return fmt.Errorf("apply schema: %w", err)
	}
	return tx.Commit()
}

func (s *Store) CreateAccount(ctx context.Context, a ledger.Account) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO accounts (id, type, currency, allow_negative) VALUES ($1, $2, $3, $4)`,
		a.ID, a.Type, a.Currency, a.AllowNegative)
	if isUniqueViolation(err) {
		return ledger.ErrAccountExists
	}
	return err
}

func (s *Store) Account(ctx context.Context, id string) (ledger.Account, error) {
	var a ledger.Account
	err := s.db.QueryRowContext(ctx,
		`SELECT id, type, currency, allow_negative, balance_cents FROM accounts WHERE id = $1`, id).
		Scan(&a.ID, &a.Type, &a.Currency, &a.AllowNegative, &a.BalanceCents)
	if errors.Is(err, sql.ErrNoRows) {
		return a, ledger.ErrNotFound
	}
	return a, err
}

// Post saves a transaction and updates the account balances atomically.
// created is false when the idempotency key was already used for the same
// request: the original transaction is returned and nothing is written.
func (s *Store) Post(ctx context.Context, t ledger.Transaction, key string) (saved ledger.Transaction, created bool, err error) {
	if err := t.Validate(); err != nil {
		return t, false, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return t, false, err
	}
	defer tx.Rollback() // does nothing after a successful Commit

	t.ID = "txn_" + rand.Text()
	t.CreatedAt = time.Now().UTC().Truncate(time.Microsecond) // Postgres precision

	// Claim the key first. If another request holds the same key, this waits
	// for it to commit or roll back, so two retries can't both continue.
	res, err := tx.ExecContext(ctx, `
		INSERT INTO transactions (id, description, idempotency_key, request_hash, reverses, created_at)
		VALUES ($1, $2, $3, $4, NULLIF($5, ''), $6)
		ON CONFLICT (idempotency_key) DO NOTHING`,
		t.ID, t.Description, key, t.Hash(), t.Reverses, t.CreatedAt)
	if isUniqueViolation(err) { // the other UNIQUE column: reverses
		return t, false, ledger.ErrAlreadyReversed
	}
	if err != nil {
		return t, false, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return t, false, err
	} else if n == 0 {
		saved, err := s.replay(ctx, key, t.Hash())
		return saved, false, err
	}

	accounts, err := lockAccounts(ctx, tx, t.Entries)
	if err != nil {
		return t, false, err
	}
	for _, e := range t.Entries {
		a := accounts[e.AccountID]
		if a == nil {
			return t, false, fmt.Errorf("account %q: %w", e.AccountID, ledger.ErrNotFound)
		}
		if a.Currency != accounts[t.Entries[0].AccountID].Currency {
			return t, false, ledger.ErrCurrencyMismatch
		}
		a.BalanceCents += ledger.Delta(a.Type, e)
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO entries (transaction_id, account_id, side, amount_cents) VALUES ($1, $2, $3, $4)`,
			t.ID, e.AccountID, e.Side, e.AmountCents); err != nil {
			return t, false, err
		}
	}
	for _, a := range accounts {
		if a.BalanceCents < 0 && !a.AllowNegative {
			return t, false, fmt.Errorf("account %q: %w", a.ID, ledger.ErrInsufficientFunds)
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE accounts SET balance_cents = $1 WHERE id = $2`, a.BalanceCents, a.ID); err != nil {
			return t, false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return t, false, err
	}
	return t, true, nil
}

// Reverse posts the opposite of an existing transaction.
func (s *Store) Reverse(ctx context.Context, id, key string) (ledger.Transaction, bool, error) {
	original, err := s.Transaction(ctx, id)
	if err != nil {
		return original, false, err
	}
	return s.Post(ctx, original.Reversal(), key)
}

func (s *Store) Transaction(ctx context.Context, id string) (ledger.Transaction, error) {
	t := ledger.Transaction{ID: id}
	err := s.db.QueryRowContext(ctx,
		`SELECT description, COALESCE(reverses, ''), created_at FROM transactions WHERE id = $1`, id).
		Scan(&t.Description, &t.Reverses, &t.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return t, ledger.ErrNotFound
	}
	if err != nil {
		return t, err
	}
	t.CreatedAt = t.CreatedAt.UTC()

	rows, err := s.db.QueryContext(ctx,
		`SELECT account_id, side, amount_cents FROM entries WHERE transaction_id = $1 ORDER BY id`, id)
	if err != nil {
		return t, err
	}
	defer rows.Close()
	for rows.Next() {
		var e ledger.Entry
		if err := rows.Scan(&e.AccountID, &e.Side, &e.AmountCents); err != nil {
			return t, err
		}
		t.Entries = append(t.Entries, e)
	}
	return t, rows.Err()
}

// TrialBalance is the health check of a ledger.
type TrialBalance struct {
	DebitCents  int64 `json:"debit_cents"`
	CreditCents int64 `json:"credit_cents"`
	// Accounts whose cached balance differs from the sum of their entries.
	DriftedAccounts int  `json:"drifted_accounts"`
	OK              bool `json:"ok"`
}

// TrialBalance recomputes everything from the entries. It is one SQL
// statement, so it sees one consistent snapshot while payments keep running.
func (s *Store) TrialBalance(ctx context.Context) (TrialBalance, error) {
	var b TrialBalance
	err := s.db.QueryRowContext(ctx, `
		WITH per_account AS (
			SELECT a.balance_cents, a.type IN ('asset', 'expense') AS debit_grows,
			       COALESCE(SUM(e.amount_cents) FILTER (WHERE e.side = 'debit'), 0)  AS debits,
			       COALESCE(SUM(e.amount_cents) FILTER (WHERE e.side = 'credit'), 0) AS credits
			FROM accounts a LEFT JOIN entries e ON e.account_id = a.id
			GROUP BY a.id
		)
		SELECT COALESCE(SUM(debits), 0), COALESCE(SUM(credits), 0),
		       COUNT(*) FILTER (WHERE balance_cents <>
		           CASE WHEN debit_grows THEN debits - credits ELSE credits - debits END)
		FROM per_account`).Scan(&b.DebitCents, &b.CreditCents, &b.DriftedAccounts)
	b.OK = err == nil && b.DebitCents == b.CreditCents && b.DriftedAccounts == 0
	return b, err
}

// replay answers a retry with the transaction its key created.
func (s *Store) replay(ctx context.Context, key, hash string) (ledger.Transaction, error) {
	var id, savedHash string
	err := s.db.QueryRowContext(ctx,
		`SELECT id, request_hash FROM transactions WHERE idempotency_key = $1`, key).Scan(&id, &savedHash)
	if err != nil {
		return ledger.Transaction{}, err
	}
	if savedHash != hash {
		return ledger.Transaction{}, ledger.ErrKeyReused
	}
	return s.Transaction(ctx, id)
}

// lockAccounts locks every account in the transaction, always in id order.
// Without a fixed order, A->B and B->A running together could each hold one
// row and wait forever for the other one (a deadlock).
func lockAccounts(ctx context.Context, tx *sql.Tx, entries []ledger.Entry) (map[string]*ledger.Account, error) {
	ids := make([]string, len(entries))
	for i, e := range entries {
		ids[i] = e.AccountID
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT id, type, currency, allow_negative, balance_cents
		FROM accounts WHERE id = ANY($1) ORDER BY id FOR UPDATE`, pq.Array(ids))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := map[string]*ledger.Account{}
	for rows.Next() {
		var a ledger.Account
		if err := rows.Scan(&a.ID, &a.Type, &a.Currency, &a.AllowNegative, &a.BalanceCents); err != nil {
			return nil, err
		}
		out[a.ID] = &a
	}
	return out, rows.Err()
}

func isUniqueViolation(err error) bool {
	var pqErr *pq.Error
	return errors.As(err, &pqErr) && pqErr.Code == "23505"
}
