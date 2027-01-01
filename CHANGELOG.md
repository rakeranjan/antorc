# Changelog

All notable changes to **AntOrc** will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added
- **Artifact-Centric Orchestrator Core (Phase 1):** Provider-agnostic OpenAI-compatible LLM client (`internal/llm`), YAML agent templates (`configs/agents/`), AI Ant Architect generator, bounded tool-calling runner (`internal/agent`), and in-memory mock store (`internal/tools`).
- **Dual-Mode Storage & Scoped MCP Server (Phase 2):** PostgreSQL (`PGStore` + `migrations/001_initial_schema.sql`) and in-memory (`MemStore`) OCC stores, Bearer-authenticated `/mcp` JSON-RPC 2.0 and `/mcp/tools/{toolName}` endpoints, and SSE live sync (`internal/server`).
- **Governance, Budgets & Context Router (Phase 3):** Document/instance token budgets, HITL `token_requests`, `@mention` handoffs with hop-count and polite-churn escalation guardrails, adaptive `ONBOARDING_PACK` / `DELTA` / `FULL_BLOCK` context assembly, and `BLIND` second-opinion spawning (`internal/context`).
- **Doc Steward, Tools & Working Memory (Phase 4):** Non-destructive `steward_compactions` preview/approval, `decision_summary` curation, read-only DuckDB query runner (`internal/tools/duckdb.go`), SSRF-safe web search & page fetch (`internal/tools/web.go`), and private cross-turn `agent_working_memory` with block-version staleness tracking.
- **3-Page Embedded Observatory UI (Phase 5):** Collaborative Canvas (`/`), Documents & Progress (`/docs`), Agents Observatory (`/agents`), Markdown rendering (`internal/web/markdown.js`), block revision time-travel replay, block deletion with confirmation modal, inline multi-agent/group `@mention` commenting, and Docker Compose stack (`Dockerfile`, `docker-compose.yml`).
- **Open-Source Community & CI Setup:** `README.md`, `CONTRIBUTING.md`, `SECURITY.md`, `CODE_OF_CONDUCT.md`, `.env.example`, `Makefile`, and GitHub Actions CI + issue/PR templates.
