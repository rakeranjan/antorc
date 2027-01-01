# Contributing to AntOrc

Thanks for helping build **AntOrc**! Whether you are fixing a bug, adding a new specialist tool, improving the Observatory UI, or proposing consensus/orchestration changes, this guide covers how to set up and contribute cleanly.

---

## Local Development Setup

### Prerequisites

- **Go `1.25+`**
- **Docker & Docker Compose** (for PostgreSQL 16 and/or containerized DuckDB CLI)
- **Ollama** (optional for live LLM runs, e.g. `ollama pull gemma4:latest`) or any OpenAI-compatible API configured in `configs/models.yaml`

### 1. Run with Zero External Dependencies (In-Memory)

```bash
go run ./cmd/antorc serve --in-memory
```

### 2. Run with Local PostgreSQL

```bash
cp .env.example .env
docker compose up -d postgres
go run ./cmd/antorc serve --addr :8090
```

Or run both Postgres and AntOrc in Docker:

```bash
docker compose up -d --build
```

### 3. Running Tests & Lints

```bash
# Run full unit/integration test suite with race detector
go test -race ./...

# Static analysis & formatting check
go vet ./...
gofmt -l .

# Optional: run PostgreSQL OCC concurrency tests against local Postgres
ANTORC_TEST_DSN="postgres://antorc:antorc@localhost:5431/antorc?sslmode=disable" go test -race ./internal/store/...
```

Or use the `Makefile` shortcuts: `make test`, `make test-pg`, `make lint`, `make build`.

---

## Architecture & Store Parity Rules

1. **Dual Store Parity (`MemStore` + `PGStore`):**  
   Every new persistence method or behavior added to `Store` (`internal/store/types.go`) must be implemented consistently in **both**:
   - `internal/store/memstore.go`
   - `internal/store/pgstore.go`

2. **Database Migrations (`migrations/`):**
   - `migrations/001_initial_schema.sql` is embedded into the binary via `migrations/migrations.go` and executed automatically by `NewPGStore` on startup.
   - Keep schema changes **idempotent** (`CREATE TABLE IF NOT EXISTS`, `ALTER TABLE ... ADD COLUMN IF NOT EXISTS`, `CREATE INDEX IF NOT EXISTS`, guarded enum blocks) so both fresh volumes and existing Postgres volumes upgrade cleanly.
   - Never drop or mutate immutable audit log rows (`events`); use `archived = true` for Doc Steward compaction.

3. **Embedded Web Assets (`internal/web/`):**
   - Static files in `internal/web/` are embedded via `//go:embed` in `internal/web/embed.go`. If you add a new UI asset, register it in the `//go:embed` directive.
   - Keep UI JavaScript vanilla and XSS-safe (always escape untrusted text before inserting into HTML).

---

## 5-Phase Architecture & Roadmap

AntOrc is organized across five progressive phases:

- **Phase 1 — BYO-LLM Core & Agent Templates:** Provider-agnostic OpenAI-compatible client (`internal/llm`), YAML agent templates (`configs/agents/*.yaml`), AI Ant Architect (`internal/agent/generator.go`), bounded tool-calling runner (`internal/agent/runner.go`), and mock OCC tool store (`internal/tools`).
- **Phase 2 — Dual-Mode Persistence & Scoped MCP:** PostgreSQL + In-Memory OCC stores (`internal/store`), SHA-256 Bearer-scoped `/mcp` JSON-RPC 2.0 and `/mcp/tools/{toolName}` endpoints (`internal/server`), and live SSE event bus (`internal/server/hub.go`).
- **Phase 3 — Token Budgets, `@mention` Handoffs & Governance:** Per-document/per-instance token caps, HITL `token_requests`, `agent_mentions` hop-count guard (`DefaultMaxHops = 3`), polite churn escalation (`DefaultMaxChurn = 6`), and adaptive `ContextRouter` (`AUTO`/`DELTA`/`FULL_BLOCK`/`ONBOARDING_PACK` + `BLIND` second opinions).
- **Phase 4 — Doc Steward & Tool Ecosystem:** Non-destructive `steward_compactions` preview-and-verify workflow, `decision_summary` updates, read-only DuckDB analytics (`internal/tools/duckdb.go`), SSRF-safe public web search/fetch (`internal/tools/web.go`), and private cross-turn `agent_working_memory`.
- **Phase 5 — Live 3-Page Observatory UI & Human Controls:** Embedded `/`, `/docs`, and `/agents` views, live agent activity tracking (`internal/server/activity.go`), block revision replay, direct-on-block multi-agent `@mention` tagging, and block deletion with confirmation.

---

## Pull Request Process

1. Fork the repository and create a branch from `main`.
2. Ensure `go test -race ./...`, `go vet ./...`, and `go build ./...` pass locally.
3. Keep changes focused and add/update tests in the relevant package (`*_test.go`).
4. Never commit `.env` files, local `.duckdb`/`.db` datasets, or real API keys.
5. Open a PR using `.github/PULL_REQUEST_TEMPLATE.md`.
