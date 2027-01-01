# Security Policy

## Supported Versions

AntOrc is currently in pre-release (`0.1.0-alpha`) development on the `main` branch. Security fixes are applied directly to `main`.

---

## Reporting a Vulnerability

**Please do not report security vulnerabilities through public GitHub issues.**

If you discover a security issue in AntOrc—including issues related to:
- **Bearer token / `api_token_hash` validation** on `/mcp` and `/mcp/tools/{toolName}`
- **HMAC-SHA256 webhook signatures** (`X-AntOrc-Signature` in `internal/push/dispatcher.go`)
- **SSRF protections** in `internal/tools/web.go` (`validatePublicHost`, redirect checks, `ANTORC_WEB_ALLOWED_DOMAINS`)
- **Read-only SQL & path-traversal guards** in `internal/tools/duckdb.go` (`ValidateReadOnlySQL`, `ResolveDBPath`)
- **Cross-site scripting (XSS)** in `internal/web/` Markdown rendering or UI templates

Please report it privately via **GitHub Private Vulnerability Reporting**:
1. Open the repository's **Security** tab → **Advisories** → **Report a vulnerability**:  
   `https://github.com/rakeranjan/antorc/security/advisories/new`
2. Include a clear description, affected file(s) or endpoint(s), reproduction steps or proof-of-concept, and any suggested mitigation.

You can expect an acknowledgment within **72 hours** and regular updates while we investigate and prepare a fix.

---

## Deployment Security Notes

- **Cockpit `/api/v1/*` vs. Scoped `/mcp*` Endpoints:**  
  Agent endpoints (`/mcp` and `/mcp/tools/{toolName}`) enforce SHA-256 hashed instance Bearer tokens (`api_token_hash`) scoped to a single `(doc_id, instance_id)`. However, human cockpit and management routes (`/`, `/docs`, `/agents`, `/api/v1/*`) are intentionally designed for **local single-user / trusted-network development** without built-in user authentication. **Always place AntOrc behind an authenticating reverse proxy before exposing it beyond `localhost`.**
- **Secrets Management:**  
  Store provider API keys (`api_key_ref: env:OPENAI_API_KEY`) and webhook HMAC secrets (`push_auth_secret_ref: env:...`) in environment variables—never hardcode secrets in `configs/models.yaml` or agent YAML files.
- **Database & Tool Isolation:**  
  Mount DuckDB directories read-only (`./data:/data:ro` in Docker) and configure `ANTORC_WEB_ALLOWED_DOMAINS` in restricted environments.
