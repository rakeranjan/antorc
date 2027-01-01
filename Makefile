.PHONY: help up down migrate test test-pg lint build run run-mem

DATABASE_URL ?= postgres://antorc:antorc@localhost:5431/antorc?sslmode=disable
ADDR ?= :8090

help:
	@echo "AntOrc Makefile targets:"
	@echo "  make up        Start Postgres and AntOrc via Docker Compose (rebuilds app)"
	@echo "  make down      Stop Docker Compose services"
	@echo "  make migrate   Start Postgres and apply migrations/001_initial_schema.sql"
	@echo "  make test      Run full Go test suite with race detector"
	@echo "  make test-pg   Run PostgreSQL OCC concurrency tests (requires Postgres up)"
	@echo "  make lint      Run go vet and check gofmt formatting"
	@echo "  make build     Build all Go packages"
	@echo "  make run       Run AntOrc locally against Postgres ($(ADDR))"
	@echo "  make run-mem   Run AntOrc locally with --in-memory store ($(ADDR))"

up:
	docker compose up -d --build

down:
	docker compose down

migrate:
	docker compose up -d postgres
	docker compose exec -T postgres psql -U antorc -d antorc < migrations/001_initial_schema.sql

test:
	go test -race ./...

test-pg:
	ANTORC_TEST_DSN="$(DATABASE_URL)" go test -race ./internal/store/...

lint:
	go vet ./...
	@unformatted=$$(gofmt -l .); if [ -n "$$unformatted" ]; then echo "Unformatted files:"; echo "$$unformatted"; exit 1; fi

build:
	go build ./...

run:
	go run ./cmd/antorc serve --addr "$(ADDR)" --dsn "$(DATABASE_URL)"

run-mem:
	go run ./cmd/antorc serve --addr "$(ADDR)" --in-memory
