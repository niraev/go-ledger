// Package ledger holds the double-entry bookkeeping rules. It has no database
// or HTTP code, so the rules can be read and tested on their own.
package ledger

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Side says which column of the ledger an entry goes in.
type Side string

const (
	Debit  Side = "debit"
	Credit Side = "credit"
)

// AccountType decides which side makes the balance grow.
type AccountType string

const (
	Asset     AccountType = "asset"     // what we own, e.g. cash, money customers owe us
	Expense   AccountType = "expense"   // what we spent, e.g. processor fees
	Liability AccountType = "liability" // what we owe, e.g. money due to merchants
	Equity    AccountType = "equity"    // what the owners put in
	Revenue   AccountType = "revenue"   // what we earned, e.g. merchant fees
)

// Limits keep int64 sums far away from overflow.
const (
	MaxEntries     = 100
	MaxAmountCents = 1_000_000_000_000 // $10 billion
)

var (
	ErrInvalid           = errors.New("invalid request")
	ErrUnbalanced        = errors.New("debits and credits must be equal")
	ErrCurrencyMismatch  = errors.New("all accounts in a transaction must use the same currency")
	ErrInsufficientFunds = errors.New("insufficient funds")
	ErrNotFound          = errors.New("not found")
	ErrAccountExists     = errors.New("account already exists")
	ErrKeyReused         = errors.New("idempotency key was already used for a different request")
	ErrAlreadyReversed   = errors.New("transaction was already reversed")
)

type Account struct {
	ID            string      `json:"id"`
	Type          AccountType `json:"type"`
	Currency      string      `json:"currency"`
	AllowNegative bool        `json:"allow_negative"`
	BalanceCents  int64       `json:"balance_cents"`
}

type Entry struct {
	AccountID   string `json:"account_id"`
	Side        Side   `json:"side"`
	AmountCents int64  `json:"amount_cents"`
}

// Transaction is a set of entries that are saved together or not at all.
type Transaction struct {
	ID          string    `json:"id"`
	Description string    `json:"description"`
	Reverses    string    `json:"reverses,omitempty"` // id of the transaction this one undoes
	Entries     []Entry   `json:"entries"`
	CreatedAt   time.Time `json:"created_at"`
}

// Validate checks everything that can be checked without reading accounts.
func (t Transaction) Validate() error {
	if len(t.Entries) < 2 || len(t.Entries) > MaxEntries {
		return fmt.Errorf("%w: a transaction needs 2 to %d entries", ErrInvalid, MaxEntries)
	}
	var debits, credits int64
	for i, e := range t.Entries {
		if e.AccountID == "" {
			return fmt.Errorf("%w: entry %d has no account_id", ErrInvalid, i+1)
		}
		if e.AmountCents <= 0 || e.AmountCents > MaxAmountCents {
			return fmt.Errorf("%w: entry %d amount_cents is out of range", ErrInvalid, i+1)
		}
		switch e.Side {
		case Debit:
			debits += e.AmountCents
		case Credit:
			credits += e.AmountCents
		default:
			return fmt.Errorf("%w: entry %d side must be debit or credit", ErrInvalid, i+1)
		}
	}
	if debits != credits {
		return fmt.Errorf("%w: debits %d, credits %d", ErrUnbalanced, debits, credits)
	}
	return nil
}

// Delta returns how much an entry changes the balance of an account.
// Debits grow assets and expenses. Credits grow everything else.
func Delta(t AccountType, e Entry) int64 {
	debitGrows := t == Asset || t == Expense
	if debitGrows == (e.Side == Debit) {
		return e.AmountCents
	}
	return -e.AmountCents
}

// Reversal returns a new transaction that cancels t by swapping every side.
// History is never edited: a mistake is fixed by adding its opposite.
func (t Transaction) Reversal() Transaction {
	r := Transaction{Description: "Reversal of " + t.ID, Reverses: t.ID}
	for _, e := range t.Entries {
		if e.Side == Debit {
			e.Side = Credit
		} else {
			e.Side = Debit
		}
		r.Entries = append(r.Entries, e)
	}
	return r
}

// Hash identifies the content of a request. It is stored next to the
// idempotency key to notice when a key is reused for something else.
func (t Transaction) Hash() string {
	b, _ := json.Marshal([]any{t.Description, t.Reverses, t.Entries}) // plain data cannot fail
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// ValidType reports whether t is one of the five account types.
func ValidType(t AccountType) bool {
	switch t {
	case Asset, Expense, Liability, Equity, Revenue:
		return true
	}
	return false
}
