# go-ledger

[![CI](https://github.com/niraev/go-ledger/actions/workflows/ci.yml/badge.svg)](https://github.com/niraev/go-ledger/actions/workflows/ci.yml)

A double-entry ledger in Go and PostgreSQL: the part of a payments company that knows where every cent is.

Each transaction has debits and credits that must be equal. Balances come from those entries, and history is never edited. A mistake is fixed by posting its opposite.

## One pay-in-4 order

A customer buys something for $100. The merchant gets $94 right away, and the customer pays back $25 four times.

| Step | Debit | Credit |
|---|---|---|
| Order | receivable 100.00 | merchant 94.00, fees 6.00 |
| Pay the merchant | merchant 94.00 | cash 94.00 |
| Each installment (x4) | cash 25.00 | receivable 25.00 |

At the end `receivable` and `merchant` are both zero and the $6 fee is left. `make demo` runs this against the real API, and `TestPayIn4Lifecycle` checks it.

## What it guarantees

- **Every transaction balances.** Go checks it first. A deferred constraint trigger in Postgres checks it again at `COMMIT`, so a bug in the Go code can't save a one-sided transaction.
- **Entries are append-only.** A trigger rejects `UPDATE` and `DELETE` on entries and transactions. `POST /transactions/{id}/reverse` posts the opposite, and a transaction can be reversed only once.
- **No overdraft, even under load.** Account rows are locked with `SELECT … FOR UPDATE` before the balance is checked. In the test, 20 requests try to take $1 each from an account that holds $10, and exactly 10 succeed.
- **No deadlocks between transfers.** Rows are always locked in account-id order, so A→B and B→A can run together. I checked the test by locking in request order instead, and Postgres reported deadlocks right away.
- **Safe retries.** `Idempotency-Key` is required. The same key with the same request returns the first result. The same key with a different request is an error, because it is probably a bug in the caller.
- **It can check itself.** `GET /trial-balance` adds up all entries again and reports any account whose stored balance has drifted. The service also runs this check every minute and publishes the result as a metric, so an alert can fire.

## How a transaction is saved

```mermaid
sequenceDiagram
    participant C as Client
    participant L as Ledger
    participant DB as PostgreSQL

    C->>L: POST /transactions + Idempotency-Key
    L->>L: debits = credits?
    L->>DB: BEGIN, insert transaction (key is UNIQUE)
    alt key already used
        L-->>C: 200 and the first result
    else new key
        L->>DB: lock accounts in id order
        L->>L: same currency? enough money?
        L->>DB: insert entries, update balances
        L->>DB: COMMIT (trigger checks the sum again)
        L-->>C: 201 Created
    end
```

## API

| Method | Path | |
|---|---|---|
| `POST` | `/accounts` | Create an account (`asset`, `expense`, `liability`, `equity`, `revenue`) |
| `GET` | `/accounts/{id}` | Account and balance |
| `POST` | `/transactions` | Post a balanced transaction |
| `GET` | `/transactions/{id}` | Transaction with its entries |
| `POST` | `/transactions/{id}/reverse` | Undo a transaction by posting its opposite |
| `GET` | `/trial-balance` | Recompute and check the whole ledger |

## Run it

```bash
make up       # Postgres + API on :8080
make demo     # the pay-in-4 order above, plus a retry and an unbalanced request
make test-db  # all tests with the race detector, against real Postgres
make down
```

Set `METRICS_ADDR=:9100` to serve Prometheus metrics on a separate port.

## Layout

```
internal/ledger/    the bookkeeping rules, with no database or HTTP code
internal/postgres/  schema, triggers, locking, idempotency
internal/httpapi/   handlers and error-to-status mapping
internal/metrics/   Prometheus metrics and the check of the books
cmd/ledger/         startup and graceful shutdown
```

## Limits

- This is a portfolio project. It has no authentication and moves no real money.
- A busy account, such as `cash`, is a bottleneck because every transaction locks its row. A common fix is to split it into several sub-accounts and add them up when reading.
- `/trial-balance` reads every entry. A large ledger would check one day at a time from a saved snapshot.

Built by [Mert Tellioglu](https://github.com/niraev) while learning Go, working AI-first with Claude Code.
