## Summary
Describe what this PR changes and why.

## Related Issues
Closes #

## Type of Change
- [ ] Bug fix
- [ ] New feature / enhancement
- [ ] Documentation update
- [ ] Refactor / chore / CI

## Checklist
- [ ] `go vet ./...` passes locally
- [ ] `go test -race ./...` passes locally
- [ ] `go build ./...` succeeds locally
- [ ] If `Store` (`internal/store/types.go`) changed, both `MemStore` and `PGStore` implement the change consistently
- [ ] If `migrations/001_initial_schema.sql` changed, migrations remain idempotent
- [ ] No secrets, `.env` files, or local `data/*.duckdb` files are included
