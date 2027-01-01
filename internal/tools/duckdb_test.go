package tools

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestValidateReadOnlySQL(t *testing.T) {
	valid := []string{
		"SELECT 1;",
		"WITH cte AS (SELECT 42 AS n) SELECT * FROM cte",
		"SHOW TABLES",
		"DESCRIBE orders",
		"SUMMARIZE SELECT * FROM events",
		"SELECT 'delete is in a string literal' AS msg",
	}
	for _, q := range valid {
		if err := ValidateReadOnlySQL(q); err != nil {
			t.Fatalf("expected valid query %q, got error: %v", q, err)
		}
	}

	invalid := []string{
		"",
		"DROP TABLE users",
		"INSERT INTO t VALUES (1)",
		"SELECT 1; DROP TABLE users",
		"COPY (SELECT 1) TO '/tmp/x.csv'",
		"ATTACH '/tmp/other.duckdb' AS o",
		"WITH x AS (SELECT 1) DELETE FROM users",
	}
	for _, q := range invalid {
		if err := ValidateReadOnlySQL(q); err == nil {
			t.Fatalf("expected query %q to be rejected", q)
		}
	}
}

func TestDuckDBPathTraversalAndLiveQuery(t *testing.T) {
	tmpDir := t.TempDir()
	dbFile := filepath.Join(tmpDir, "sample.duckdb")

	runner := NewDuckDBRunner(DuckDBConfig{AllowedDir: tmpDir})
	if _, err := runner.ResolveDBPath("../etc/passwd"); err == nil {
		t.Fatalf("expected traversal path to be rejected")
	}

	if _, err := exec.LookPath("duckdb"); err != nil {
		t.Skip("duckdb CLI not installed; skipping live DuckDB CLI execution test")
	}

	// Create a tiny sample.duckdb via duckdb CLI for read-only verification.
	cmd := exec.Command("duckdb", dbFile, "-batch", "-light-mode", "-c", "CREATE TABLE metrics (svc VARCHAR, p99_ms INT); INSERT INTO metrics VALUES ('webhook', 1420), ('billing', 890);")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("failed to seed sample duckdb: %v (%s)", err, string(out))
	}

	caller := CallerContext{InstanceID: "inst_duck_01", AgentName: "duckdb-analyst", Role: "editor", Permissions: []string{"editor", "duckdb_reader"}}

	tablesEnv := runner.ListTables(context.Background(), caller, json.RawMessage(`{}`))
	if !tablesEnv.OK {
		t.Fatalf("ListTables failed: %+v", tablesEnv.Error)
	}

	queryEnv := runner.Query(context.Background(), caller, json.RawMessage(`{"sql":"SELECT svc, p99_ms FROM metrics ORDER BY p99_ms DESC"}`))
	if !queryEnv.OK {
		t.Fatalf("Query failed: %+v", queryEnv.Error)
	}
	data := queryEnv.Data.(map[string]any)
	if data["row_count"] != 2 {
		t.Fatalf("expected 2 rows, got %+v", data)
	}

	// Unprivileged caller without duckdb_reader must be denied.
	noPerm := CallerContext{InstanceID: "inst_other", AgentName: "drafter", Role: "editor", Permissions: []string{"editor"}}
	denied := runner.Query(context.Background(), noPerm, json.RawMessage(`{"sql":"SELECT 1"}`))
	if denied.OK || denied.Error.Code != ErrForbiddenRole {
		t.Fatalf("expected FORBIDDEN_ROLE for caller without duckdb_reader, got %+v", denied)
	}
	_ = os.Remove(dbFile)
}
