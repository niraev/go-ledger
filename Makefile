DATABASE_URL ?= postgres://app:app@localhost:5432/ledger?sslmode=disable

.PHONY: up demo test test-db lint down

up:       ## start Postgres and the ledger
	docker compose up --build -d --wait

demo:     ## run one pay-in-4 order through the ledger (after make up)
	./scripts/demo.sh

test:     ## tests that need no database
	go test -race ./...

test-db:  ## all tests, including Postgres (after make up)
	DATABASE_URL="$(DATABASE_URL)" go test -race -count=1 ./...

lint:
	test -z "$$(gofmt -l .)" && go vet ./...

down:
	docker compose down -v
