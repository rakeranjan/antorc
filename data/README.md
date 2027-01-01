# DuckDB Data Directory

Drop `.duckdb` (or `.db`) files here to expose them read-only to AntOrc agents with `duckdb_reader` permission (such as `duckdb-analyst`).

In `docker-compose.yml`, `./data` is mounted read-only at `/data` inside the `antorc` container. To point directly to an existing folder on your Mac instead, edit the volume line in `docker-compose.yml`:

```yaml
volumes:
  - /path/to/your/duckdb/folder:/data:ro
```
