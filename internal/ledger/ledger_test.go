package ledger

import (
	"errors"
	"testing"
)

func TestValidate(t *testing.T) {
	d := func(n int64) Entry { return Entry{"a", Debit, n} }
	c := func(n int64) Entry { return Entry{"b", Credit, n} }

	tests := []struct {
		name    string
		entries []Entry
		want    error
	}{
		{"balanced", []Entry{d(100), c(100)}, nil},
		{"one debit, two credits", []Entry{d(10000), c(9400), c(600)}, nil},
		{"off by one cent", []Entry{d(100), c(99)}, ErrUnbalanced},
		{"single entry", []Entry{d(100)}, ErrInvalid},
		{"zero amount", []Entry{d(0), c(0)}, ErrInvalid},
		{"negative amount", []Entry{d(-5), c(-5)}, ErrInvalid},
		{"too large", []Entry{d(MaxAmountCents + 1), c(MaxAmountCents + 1)}, ErrInvalid},
		{"unknown side", []Entry{d(1), {"b", "left", 1}}, ErrInvalid},
		{"no account", []Entry{d(1), {"", Credit, 1}}, ErrInvalid},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if err := (Transaction{Entries: tc.entries}).Validate(); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}

func TestDelta(t *testing.T) {
	tests := []struct {
		typ  AccountType
		side Side
		want int64
	}{
		{Asset, Debit, 5}, {Asset, Credit, -5},
		{Expense, Debit, 5}, {Expense, Credit, -5},
		{Liability, Debit, -5}, {Liability, Credit, 5},
		{Equity, Debit, -5}, {Equity, Credit, 5},
		{Revenue, Debit, -5}, {Revenue, Credit, 5},
	}
	for _, tc := range tests {
		if got := Delta(tc.typ, Entry{Side: tc.side, AmountCents: 5}); got != tc.want {
			t.Errorf("%s %s: got %d, want %d", tc.typ, tc.side, got, tc.want)
		}
	}
}

func TestReversalCancelsOriginal(t *testing.T) {
	tx := Transaction{ID: "txn_1", Entries: []Entry{{"a", Debit, 100}, {"b", Credit, 60}, {"c", Credit, 40}}}
	rev := tx.Reversal()
	if err := rev.Validate(); err != nil {
		t.Fatal(err)
	}
	for i := range tx.Entries {
		if sum := Delta(Asset, tx.Entries[i]) + Delta(Asset, rev.Entries[i]); sum != 0 {
			t.Errorf("entry %d leaves %d behind", i, sum)
		}
	}
	if tx.Entries[0].Side != Debit {
		t.Error("Reversal changed the original transaction")
	}
}
