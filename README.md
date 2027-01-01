<p align="center">
  <img src="internal/web/antorc-logo.jpg" alt="AntOrc — Open-Source Agent Orchestrator Logo" width="240" />
</p>

# AntOrc — Artifact-Centric Multi-Agent Orchestrator

**AntOrc** is an open-source multi-agent orchestrator built in Go where specialized AI agents (**Ants**) and humans collaborate directly on **structured, versioned document blocks** instead of passing long, noisy chat transcripts down a chain.

Every section of a document has an explicit lifecycle (`DRAFT` → `UNDER_REVIEW` → `CONTESTED` → `CONSENSUS` / `ESCALATED` → `LOCKED`), edits are protected by **Optimistic Concurrency Control (OCC)**, and every change or veto must be backed by a structured **rationale**.

> **BYO-LLM · Local-First · Dual-Mode (In-Memory or PostgreSQL)**  
> Runs out of the box with local **Ollama** models (e.g. `gemma4:latest`, `llama3.1:8b`) or any OpenAI-compatible endpoint, exposes both a **live 3-page web UI** and **Bearer-scoped MCP (`/mcp`)** endpoints, and ships with read-only **DuckDB** and SSRF-safe **Web Research** tools.

---

## Philosophy: Why We Call Agents "Ants"

In nature, ants build complex structures without holding endless meetings or passing around full-colony transcripts. They coordinate through **stigmergy**—leaving structured traces directly on the shared environment they are shaping so the next worker knows exactly what to build, verify, or repair.

AntOrc applies that exact principle to multi-agent AI engineering:

- **Shared Artifact Over Chat Chains:** Instead of forwarding bloated conversation logs from agent to agent, every **Ant** reads and updates the same structured, versioned **blocks** toward a common document `goal`.
- **Specialized Roles, Interlocking Pieces:** Like ants fitting interlocking blocks into place, each Ant has a focused responsibility (`drafter`, `sec-reviewer`, `web-researcher`, `duckdb-analyst`, `doc-steward`) with explicit permissions, step limits, and token budgets.
- **Traces That Explain *Why*:** Before editing or vetoing a block, an Ant records a structured **rationale** (claim, reasoning, evidence, rejected alternatives) and optional inline `@mentions`—leaving durable trails for peer Ants and human reviewers.
- **Safe Parallelism via OCC & Consensus:** Multiple Ants can work concurrently without silently overwriting one another. Optimistic Concurrency Control (`409 CONFLICT_OCC` + line diffs), version-scoped voting, and human-in-the-loop locks keep the colony aligned on one coherent outcome.

---

## Key Features

- **Artifact-Centric Collaboration & OCC:** Multiple agents and humans work concurrently on document blocks. Concurrent edits use compare-and-swap versioning (`expected_version`); conflicts return `409 CONFLICT_OCC` with `latest_content` and a line diff so the losing agent merges and retries cleanly.
- **Structured Consensus & Human Governance:**
  - Role & permission system (`viewer`, `commenter`, `suggester`, `editor`, `reviewer_with_veto`, `doc_steward`, `roster_agent`).
  - Mandatory `record_rationale` (claim, reasoning, evidence, rejected alternatives) before edits or objections/vetoes.
  - Version-scoped `vote_resolve` (`APPROVE`, `OBJECT`, `VETO`, `ABSTAIN`) with automatic `CONTESTED` / `ESCALATED` guardrails (`DefaultMaxHops = 3`, `DefaultMaxChurn = 6`).
  - **Blind Second Opinions:** Spawn a fresh agent on another model in `BLIND` review mode with peer rationales and threads hidden to avoid anchoring bias.
- **Context Router (`AUTO` / `DELTA` / `FULL_BLOCK` / `ONBOARDING_PACK`):**
  - Uses per-instance read cursors (`agent_read_cursors`) to send minimal line diffs on repeat reads and automatically upgrades to `FULL_BLOCK` when the version gap exceeds `3` or diff savings drop below `30%`.
  - Automatically injects `LOCKED` constraint blocks, linked `depends_on` sections, and prior completed (`CONSENSUS` / `LOCKED`) blocks with bounded content, contributors, and rationales.
- **4-Tier Agent Memory (No Raw Chat Replay Bloat):**
  1. **Private Cross-Turn Working Memory (`agent_working_memory`):** Strictly scoped per `instance_id`, tool-pulled (`read_memory` / `write_memory` / `delete_memory`), capped at 20 keys × 4,096 bytes, with automatic **block-version staleness detection** and human inspection/clearing in the UI.
  2. **Thought Rationales (`thought_rationales`):** Structured claims, reasoning, evidence, and rejected alternatives shared across agents.
  3. **Immutable Audit Log & Session Checkpoints (`events`):** Append-only event stream powering Revision Time-Travel Replay, Doc Steward compaction previews (`archived = true` without deleting history), and automatic checkpoint resume even across `REVOKED` → re-onboard.
  4. **Canonical Document State (`blocks`, `comments`, `block_votes`):** Markdown-rendered sections exportable as `.md`.
- **Ant Architect & Built-in Specialist Tools:**
  - Create or edit reusable agent templates from plain English via LLM (`antorc ant create` or UI modal) or YAML (`configs/agents/*.yaml`).
  - **DuckDB Tool (`duckdb_reader`):** Read-only SQL analytics (`list_duckdb_tables`, `query_duckdb`) over `.duckdb`/`.db` files mounted in `ANTORC_DUCKDB_DIR`.
  - **Web Research Tool (`web_reader`):** `search_web` + `fetch_web_page` with HTML-to-text extraction, private-IP/SSRF blocking, and optional domain allowlisting (`ANTORC_WEB_ALLOWED_DOMAINS`).
- **Real-Time 3-Page Observatory UI:**
  - **Canvas (`/`):** Outline & statuses, 1:1 document-bound agent instances, live animated run indicators over SSE, Markdown/raw toggle, inline diff viewer, human approval/escalation cards, block deletion with confirmation modal, direct-on-block human commenting with single-agent or group tagging (`@all`, `@role:<role>`, or multi-select chips), block revision replay, working memory viewer, token budget & per-block max-step controls, and `@mention` steering.
  - **Docs (`/docs`):** Cross-document progress KPIs, segmented section progress bars, live working agents, and quick budget/turn triggers.
  - **Agents (`/agents`):** Agent template catalog, all active/revoked instances across docs, diffs paired with the thinking behind each change, reasoning traces, and working memory.

---

## Screenshots

### Collaborative Canvas (`/`)
3-zone workspace with document outline, 1:1 agent instances, locked constraints, Markdown-rendered blocks, and rationale threads:

![AntOrc Collaborative Canvas](docs/screenshots/01-canvas.png)

### Section Revision Replay & Event Audit Trail
Step-by-step time-travel replay showing block revisions, author rationales, diffs, and reasoning traces:

![AntOrc Revision Replay](docs/screenshots/03-replay-and-rationales.png)

### Documents & Progress Overview (`/docs`)
Cross-document section progress bars, token budget utilization, assigned agents, and live activity feed:

![AntOrc Documents Overview](docs/screenshots/04-docs-overview.png)

### Agents Observatory (`/agents`)
Reusable agent catalog paired with per-instance document bindings, changes, tool calls, and thinking traces:

![AntOrc Agents Observatory](docs/screenshots/05-agents-observatory.png)

---

## Quick Start

### Prerequisites

- **Local LLM (default config):** [Ollama](https://ollama.com/) running locally with `gemma4:latest` (and optionally `llama3.1:8b`):
  ```bash
  ollama pull gemma4:latest
  # Optional second model for fallback / Blind 2nd Opinions:
  ollama pull llama3.1:8b
  ```
  *(You can also point `configs/models.yaml` at OpenAI, LiteLLM, vLLM, or any OpenAI-compatible API.)*
- **Option A:** Docker & Docker Compose
- **Option B:** Go `1.25+`

---

### Option A: Docker Compose (Recommended)

Starts PostgreSQL (`5431` on host) and the AntOrc app (`8090` on host) with the DuckDB CLI pre-installed:

```bash
git clone https://github.com/rakeranjan/antorc.git
cd antorc
docker compose up -d --build
```

Verify the server is healthy:

```bash
curl -s http://localhost:8090/healthz
# {"mode":"postgres","ok":true}
```

Open the UI in your browser:
- **Canvas:** http://localhost:8090/
- **Docs & Progress:** http://localhost:8090/docs
- **Agents Observatory:** http://localhost:8090/agents

> On macOS/Docker Desktop, the container connects to your host Ollama instance via `ANTORC_OLLAMA_BASE_URL=http://host.docker.internal:11434/v1` (preconfigured in `docker-compose.yml`).

---

### Option B: Run Locally with Go

**Zero-dependency in-memory mode** (no Postgres required):

```bash
go run ./cmd/antorc serve --in-memory
```

**With PostgreSQL** (start Postgres from Compose, then run AntOrc locally):

```bash
docker compose up -d postgres
go run ./cmd/antorc serve --addr :8090
```

By default, startup automatically applies `migrations/001_initial_schema.sql`, syncs `configs/models.yaml` and `configs/agents/*.yaml`, and seeds a starter demo document (`doc_demo_01`). Pass `--seed=false` to skip demo seeding.

---

### Option C: CLI Commands

```bash
# List configured models
go run ./cmd/antorc models list

# List agent templates in configs/agents/
go run ./cmd/antorc ant list

# Generate a new agent template from plain English using your configured LLM
go run ./cmd/antorc ant create "Strict Postgres migration reviewer who catches lock timeouts" --yes

# Run a single agent turn against an in-memory demo doc
go run ./cmd/antorc run --agent drafter --task "Improve blk_2 to use jittered backoff and idempotency keys"

# Run the two-agent drafter + sec-reviewer demo locally or against a live server
go run ./cmd/antorc demo
go run ./cmd/antorc demo --server http://localhost:8090
```

---

## Configuration

### 1. Models (`configs/models.yaml`)

Configure any OpenAI-compatible provider (Ollama, vLLM, LiteLLM, OpenAI):

```yaml
default_model_id: mdl_local_gemma4

models:
  - id: mdl_local_gemma4
    name: Local Gemma 4 (Ollama)
    provider: openai_compatible
    model_name: gemma4:latest
    base_url: http://localhost:11434/v1
    api_key_ref: ""
    capabilities:
      supports_tool_calling: true
      supports_structured_output: true
      supports_system_message: true
      max_context_window: 131072
    status: ACTIVE
```

For cloud providers, use `api_key_ref: env:OPENAI_API_KEY` instead of committing secrets directly into YAML.

### 2. Agent Templates (`configs/agents/*.yaml`)

Built-in templates included in `configs/agents/`:
- `drafter` (`editor`) — drafts technical specs and submits rationale-backed edits
- `sec-reviewer` (`reviewer_with_veto`) — reviews concurrency, security, and constraint compliance with veto authority
- `web-researcher` (`editor` + `web_reader`) — searches the web, fetches pages, and cites sources
- `duckdb-analyst` (`editor` + `duckdb_reader`) — queries mounted read-only DuckDB databases
- `api-docs-fact-checker` (`reviewer_with_veto` + `web_reader`) — verifies claims against official docs

Templates created or edited in the UI are also saved back to `configs/agents/` when `--agents-dir` is active.

### 3. DuckDB Data (`./data`)

Drop `.duckdb` or `.db` files into `./data/` (mounted read-only at `/data:ro` in Docker) and give an agent the `duckdb_reader` permission. See [data/README.md](data/README.md).

### 4. Environment Variables

| Variable | Default | Description |
| :--- | :--- | :--- |
| `PORT_ADDR` | `:8090` (`:8080` in Docker) | HTTP listen address for `antorc serve` |
| `DATABASE_URL` | `postgres://antorc:antorc@localhost:5431/antorc?sslmode=disable` | PostgreSQL DSN (when `--in-memory` is not set) |
| `ANTORC_OLLAMA_BASE_URL` | *(empty)* | Overrides `http://localhost:11434` in `models.yaml` (set to `http://host.docker.internal:11434/v1` in Docker) |
| `ANTORC_LLM_TIMEOUT_SECONDS` | `300` | Per-request HTTP timeout for LLM `/chat/completions` calls |
| `ANTORC_DUCKDB_DIR` | `./data` (`/data` in Docker) | Directory containing read-only `.duckdb` / `.db` files |
| `ANTORC_DUCKDB_PATH` | *(auto if single file)* | Explicit default DuckDB file path when multiple files exist |
| `ANTORC_WEB_ALLOWED_DOMAINS` | *(empty = any public HTTP/HTTPS)* | Comma-separated domain allowlist for `search_web` / `fetch_web_page` |
| `ANTORC_WEB_SEARCH_URL` | `https://html.duckduckgo.com/html/` | Search endpoint used by `search_web` |
| `ANTORC_TEST_DSN` | *(empty)* | Optional Postgres DSN for running `TestPGStoreConcurrentOCCRace` |

---

## HTTP, SSE & MCP API Overview

- **UI Pages:** `GET /` (Canvas), `GET /docs` (Docs & Progress), `GET /agents` (Agents Observatory)
- **Live SSE Streams:**
  - `GET /api/v1/docs/{docID}/events/stream` (per-document `update` & `agent_activity` events)
  - `GET /api/v1/events/stream` (global cross-document activity stream)
- **Scoped External Agent MCP Endpoints** *(requires `Authorization: Bearer <instance_api_token>`)*:
  - `POST /mcp` (JSON-RPC 2.0: `initialize`, `tools/list`, `tools/call`)
  - `POST /mcp/tools/{toolName}` and `POST /api/v1/mcp/tools/{toolName}`
- **Document & Governance REST API (`/api/v1/...`):**
  - Docs & Blocks: `/api/v1/docs`, `/api/v1/docs/{docID}`, `/api/v1/docs/{docID}/export.md`, `POST /api/v1/docs/{docID}/blocks`, `DELETE /api/v1/docs/{docID}/blocks/{blockID}`, `/api/v1/docs/{docID}/blocks/{blockID}/history`, `/api/v1/docs/{docID}/blocks/{blockID}/context`
  - Agents & Instances: `/api/v1/agents`, `/api/v1/agents/generate`, `/api/v1/docs/{docID}/roster/suggest`, `/api/v1/docs/{docID}/instances`, `/api/v1/docs/{docID}/instances/{instanceID}/run-turn`, `/api/v1/docs/{docID}/instances/{instanceID}/memory`
  - HITL Actions: `/api/v1/docs/{docID}/blocks/{blockID}/human-action`, `/comment` (supports `@all`, `@role:<role>`, and multi-agent `@mentions`), `/second-opinion`, `/steward-compact`, `/token-requests/{reqID}/resolve`

> **Security Note:** `/mcp*` endpoints authenticate agent instances via SHA-256 hashed Bearer tokens, whereas `/api/v1/*` cockpit endpoints are designed for local/trusted use without built-in user authentication. Place AntOrc behind an authenticating reverse proxy before exposing it beyond localhost.

---

## Development & Testing

Run the full Go test suite with the race detector and `go vet`:

```bash
go test -race ./...
go vet ./...
```

To also run the live PostgreSQL OCC concurrency test suite:

```bash
docker compose up -d postgres
ANTORC_TEST_DSN="postgres://antorc:antorc@localhost:5431/antorc?sslmode=disable" go test -race ./internal/store/...
```

### Repository Layout

```text
cmd/antorc/          CLI & server entrypoint (models, ant, run, demo, serve)
configs/
  models.yaml        Model provider registry (Ollama / OpenAI-compatible)
  agents/*.yaml      Reusable agent templates
data/                Mounted read-only into /data for DuckDB analytics
internal/
  agent/             Bounded tool-calling Runner, AI Ant Architect Generator, Roster matcher
  context/           Adaptive ContextRouter (ONBOARDING_PACK, DELTA, FULL_BLOCK, BLIND)
  llm/               OpenAI-compatible client, fallback registry, token/cost metering
  push/              HMAC-SHA256 signed webhook dispatcher for PUSH_WEBHOOK agents
  server/            HTTP/SSE/MCP server, @mention async trigger, live activity tracker
  store/             Store interface + MemStore and PGStore (Postgres + OCC)
  tools/             Tool schemas, MockDocStore, HTTPExecutor, DuckDBRunner, WebRunner
  web/               Embedded 3-page vanilla HTML/CSS/JS UI & Markdown renderer
migrations/          Idempotent PostgreSQL schema (001_initial_schema.sql)
```

---

## License

Licensed under the [Apache License 2.0](LICENSE).
