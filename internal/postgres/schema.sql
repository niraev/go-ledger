CREATE TABLE accounts (
    id             TEXT    PRIMARY KEY,
    type           TEXT    NOT NULL CHECK (type IN ('asset', 'expense', 'liability', 'equity', 'revenue')),
    currency       CHAR(3) NOT NULL,
    allow_negative BOOLEAN NOT NULL DEFAULT FALSE,
    -- Cached so reads don't sum the whole history. Always updated in the same
    -- transaction as the entries, and checked by GET /trial-balance.
    balance_cents  BIGINT  NOT NULL DEFAULT 0,
    CONSTRAINT no_overdraft CHECK (allow_negative OR balance_cents >= 0)
);

CREATE TABLE transactions (
    id              TEXT        PRIMARY KEY,
    description     TEXT        NOT NULL,
    idempotency_key TEXT        NOT NULL UNIQUE,
    request_hash    TEXT        NOT NULL,
    -- UNIQUE: a transaction can be reversed at most once.
    reverses        TEXT        UNIQUE REFERENCES transactions (id),
    created_at      TIMESTAMPTZ NOT NULL
);

CREATE TABLE entries (
    id             BIGSERIAL PRIMARY KEY,
    transaction_id TEXT      NOT NULL REFERENCES transactions (id),
    account_id     TEXT      NOT NULL REFERENCES accounts (id),
    side           TEXT      NOT NULL CHECK (side IN ('debit', 'credit')),
    amount_cents   BIGINT    NOT NULL CHECK (amount_cents > 0)
);
CREATE INDEX idx_entries_transaction ON entries (transaction_id);
CREATE INDEX idx_entries_account     ON entries (account_id);

-- Rule 1: history is append-only. Mistakes are fixed with a reversal.
CREATE FUNCTION reject_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION '% is append-only', TG_TABLE_NAME;
END $$;

CREATE TRIGGER entries_append_only BEFORE UPDATE OR DELETE ON entries
    FOR EACH ROW EXECUTE FUNCTION reject_change();
CREATE TRIGGER transactions_append_only BEFORE UPDATE OR DELETE ON transactions
    FOR EACH ROW EXECUTE FUNCTION reject_change();

-- Rule 2: every transaction balances. The check is deferred to COMMIT,
-- because halfway through the inserts a transaction is always unbalanced.
CREATE FUNCTION check_balanced() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF (SELECT SUM(CASE side WHEN 'debit' THEN amount_cents ELSE -amount_cents END)
        FROM entries WHERE transaction_id = NEW.transaction_id) <> 0 THEN
        RAISE EXCEPTION 'transaction % does not balance', NEW.transaction_id;
    END IF;
    RETURN NULL;
END $$;

CREATE CONSTRAINT TRIGGER entries_balanced AFTER INSERT ON entries
    DEFERRABLE INITIALLY DEFERRED
    FOR EACH ROW EXECUTE FUNCTION check_balanced();
