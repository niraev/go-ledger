package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/niraev/go-ledger/internal/ledger"
)

var ctx = context.Background()

// newStore gives each test its own Postgres schema, dropped at the end.
func newStore(t *testing.T) *Store {
	t.Helper()
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("DATABASE_URL not set")
	}
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("test_%d", time.Now().UnixNano())
	if _, err := admin.Exec(`CREATE SCHEMA ` + name); err != nil {
		t.Fatal(err)
	}

	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", name)
	u.RawQuery = q.Encode()
	db, err := sql.Open("postgres", u.String())
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(20)
	t.Cleanup(func() {
		db.Close()
		admin.Exec(`DROP SCHEMA ` + name + ` CASCADE`)
		admin.Close()
	})

	s := New(db)
	for range 2 { // the second call must do nothing
		if err := s.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for _, a := range []ledger.Account{
		{ID: "cash", Type: ledger.Asset, Currency: "USD"},
		{ID: "receivable", Type: ledger.Asset, Currency: "USD"},
		{ID: "merchant", Type: ledger.Liability, Currency: "USD"},
		{ID: "fees", Type: ledger.Revenue, Currency: "USD"},
		{ID: "capital", Type: ledger.Equity, Currency: "USD"},
		{ID: "cash_cad", Type: ledger.Asset, Currency: "CAD"},
	} {
		if err := s.CreateAccount(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func move(debit, credit string, cents int64) ledger.Transaction {
	return ledger.Transaction{Description: "test", Entries: []ledger.Entry{
		{AccountID: debit, Side: ledger.Debit, AmountCents: cents},
		{AccountID: credit, Side: ledger.Credit, AmountCents: cents},
	}}
}

func mustPost(t *testing.T, s *Store, tx ledger.Transaction, key string) ledger.Transaction {
	t.Helper()
	saved, created, err := s.Post(ctx, tx, key)
	if err != nil || !created {
		t.Fatalf("post %s: created=%v err=%v", key, created, err)
	}
	return saved
}

func wantBalances(t *testing.T, s *Store, want map[string]int64) {
	t.Helper()
	for id, cents := range want {
		a, err := s.Account(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if a.BalanceCents != cents {
			t.Errorf("%s balance %d, want %d", id, a.BalanceCents, cents)
		}
	}
	if b, err := s.TrialBalance(ctx); err != nil || !b.OK {
		t.Errorf("trial balance %+v, err %v", b, err)
	}
}

func TestPayIn4Lifecycle(t *testing.T) {
	s := newStore(t)
	mustPost(t, s, move("cash", "capital", 100_000), "fund")
	mustPost(t, s, ledger.Transaction{Description: "order", Entries: []ledger.Entry{
		{AccountID: "receivable", Side: ledger.Debit, AmountCents: 10_000},
		{AccountID: "merchant", Side: ledger.Credit, AmountCents: 9_400},
		{AccountID: "fees", Side: ledger.Credit, AmountCents: 600},
	}}, "order")
	mustPost(t, s, move("merchant", "cash", 9_400), "payout")
	for i := range 4 {
		mustPost(t, s, move("cash", "receivable", 2_500), fmt.Sprint("installment-", i+1))
	}
	// Everyone has been paid, and what is left over is the fee.
	wantBalances(t, s, map[string]int64{"cash": 100_600, "receivable": 0, "merchant": 0, "fees": 600})
}

func TestIdempotency(t *testing.T) {
	s := newStore(t)
	var created atomic.Int32
	var wg sync.WaitGroup
	for range 10 { // ten retries of one request, at the same moment
		wg.Go(func() {
			_, ok, err := s.Post(ctx, move("cash", "capital", 500), "same-key")
			if err != nil {
				t.Error(err)
			}
			if ok {
				created.Add(1)
			}
		})
	}
	wg.Wait()
	if created.Load() != 1 {
		t.Fatalf("created %d transactions, want 1", created.Load())
	}
	if _, _, err := s.Post(ctx, move("cash", "capital", 999), "same-key"); !errors.Is(err, ledger.ErrKeyReused) {
		t.Fatalf("same key, different amount: got %v, want ErrKeyReused", err)
	}
	wantBalances(t, s, map[string]int64{"cash": 500})
}

func TestNoOverdraftUnderConcurrency(t *testing.T) {
	s := newStore(t)
	mustPost(t, s, move("cash", "capital", 1_000), "fund")

	var ok, refused atomic.Int32
	var wg sync.WaitGroup
	for i := range 20 { // 20 x $1.00 out of an account that holds $10.00
		wg.Go(func() {
			_, _, err := s.Post(ctx, move("receivable", "cash", 100), fmt.Sprint("spend-", i))
			switch {
			case err == nil:
				ok.Add(1)
			case errors.Is(err, ledger.ErrInsufficientFunds):
				refused.Add(1)
			default:
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if ok.Load() != 10 || refused.Load() != 10 {
		t.Fatalf("%d succeeded and %d refused, want 10 and 10", ok.Load(), refused.Load())
	}
	wantBalances(t, s, map[string]int64{"cash": 0, "receivable": 1_000})
}

func TestOppositeTransfersDoNotDeadlock(t *testing.T) {
	s := newStore(t)
	mustPost(t, s, move("cash", "capital", 100_000), "fund-1")
	mustPost(t, s, move("receivable", "capital", 100_000), "fund-2")

	var wg sync.WaitGroup
	for i := range 50 {
		wg.Go(func() {
			tx := move("cash", "receivable", 10)
			if i%2 == 0 {
				tx = move("receivable", "cash", 10)
			}
			if _, _, err := s.Post(ctx, tx, fmt.Sprint("swap-", i)); err != nil {
				t.Error(err) // Postgres reports a deadlock as an error
			}
		})
	}
	wg.Wait()
	wantBalances(t, s, map[string]int64{"cash": 100_000, "receivable": 100_000})
}

func TestReverseOnlyOnce(t *testing.T) {
	s := newStore(t)
	tx := mustPost(t, s, move("cash", "capital", 700), "fund")

	first, created, err := s.Reverse(ctx, tx.ID, "undo")
	if err != nil || !created || first.Reverses != tx.ID {
		t.Fatalf("reverse: %+v created=%v err=%v", first, created, err)
	}
	if again, created, err := s.Reverse(ctx, tx.ID, "undo"); err != nil || created || again.ID != first.ID {
		t.Fatalf("retry should return the first reversal: %+v created=%v err=%v", again, created, err)
	}
	if _, _, err := s.Reverse(ctx, tx.ID, "another-key"); !errors.Is(err, ledger.ErrAlreadyReversed) {
		t.Fatalf("second reversal: got %v, want ErrAlreadyReversed", err)
	}
	wantBalances(t, s, map[string]int64{"cash": 0, "capital": 0})
}

func TestRejectedTransactionLeavesNothingBehind(t *testing.T) {
	s := newStore(t)
	for name, tc := range map[string]struct {
		tx   ledger.Transaction
		want error
	}{
		"currency": {move("cash_cad", "capital", 100), ledger.ErrCurrencyMismatch},
		"unknown":  {move("cash", "nobody", 100), ledger.ErrNotFound},
		"no funds": {move("receivable", "cash", 100), ledger.ErrInsufficientFunds},
	} {
		if _, _, err := s.Post(ctx, tc.tx, name); !errors.Is(err, tc.want) {
			t.Errorf("%s: got %v, want %v", name, err, tc.want)
		}
	}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM transactions`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d transactions saved, err %v; want none", n, err)
	}
}

// These bypass the Go code on purpose: the database must refuse on its own.
func TestDatabaseEnforcesTheRules(t *testing.T) {
	s := newStore(t)
	tx := mustPost(t, s, move("cash", "capital", 100), "fund")

	for name, tc := range map[string]struct{ query, want string }{
		"edit entry":   {`UPDATE entries SET amount_cents = 1`, "append-only"},
		"delete entry": {`DELETE FROM entries`, "append-only"},
		"one-sided": {`INSERT INTO entries (transaction_id, account_id, side, amount_cents)
			VALUES ('` + tx.ID + `', 'cash', 'debit', 5)`, "does not balance"},
		"overdraft": {`UPDATE accounts SET balance_cents = -1 WHERE id = 'cash'`, "no_overdraft"},
	} {
		if _, err := s.db.Exec(tc.query); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want an error containing %q", name, err, tc.want)
		}
	}

	// The trial balance notices a cached balance that was changed by hand.
	if _, err := s.db.Exec(`UPDATE accounts SET balance_cents = 12345 WHERE id = 'cash'`); err != nil {
		t.Fatal(err)
	}
	if b, err := s.TrialBalance(ctx); err != nil || b.OK || b.DriftedAccounts != 1 {
		t.Errorf("drift not detected: %+v, err %v", b, err)
	}
}
