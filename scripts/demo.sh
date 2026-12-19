#!/usr/bin/env sh
# One $100 pay-in-4 order, from checkout to the last installment.
set -eu
API=${API:-http://localhost:8080}
RUN=$$ # makes account names and keys unique, so the demo can run again

account() { curl -sf -o /dev/null "$API/accounts" -d "{\"id\":\"$1:$RUN\",\"type\":\"$2\",\"currency\":\"USD\"}"; }
entry()   { printf '{"account_id":"%s:%s","side":"%s","amount_cents":%s}' "$1" "$RUN" "$2" "$3"; }
post()    { curl -s "$API/transactions" -H "Idempotency-Key: $1-$RUN" -d "{\"description\":\"$1\",\"entries\":[$2]}"; }
show()    { for a in cash receivable merchant fees; do
              printf '   %-11s %s\n' "$a" "$(curl -s "$API/accounts/$a:$RUN" | sed -E 's/.*"balance_cents":(-?[0-9]+).*/\1/')"
            done; }

account cash asset; account receivable asset; account merchant liability; account fees revenue; account capital equity

echo "1) Fund the company with \$1,000"
post fund "$(entry cash debit 100000),$(entry capital credit 100000)" >/dev/null; show

echo "2) Customer buys for \$100: the merchant is owed \$94, we keep a \$6 fee"
post order "$(entry receivable debit 10000),$(entry merchant credit 9400),$(entry fees credit 600)" >/dev/null; show

echo "3) Pay the merchant now, collect 4 x \$25 from the customer"
post payout "$(entry merchant debit 9400),$(entry cash credit 9400)" >/dev/null
for i in 1 2 3 4; do post "installment$i" "$(entry cash debit 2500),$(entry receivable credit 2500)" >/dev/null; done
show

echo "4) Send installment 4 again with the same key: balances don't move"
post installment4 "$(entry cash debit 2500),$(entry receivable credit 2500)" >/dev/null; show

echo "5) Try an entry that is one cent off"
printf '   '; post wrong "$(entry cash debit 100),$(entry fees credit 99)"

echo "6) Trial balance"
printf '   '; curl -s "$API/trial-balance"
