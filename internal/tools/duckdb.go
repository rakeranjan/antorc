package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/rakeranjan/antorc/internal/llm"
)

const (
	defaultDuckDBMaxRows = 50
	hardDuckDBMaxRows    = 200
	defaultDuckDBTimeout = 10 * time.Second
)

var (
	singleLineCommentRe = regexp.MustCompile(`--[^\n]*`)
	blockCommentRe      = regexp.MustCompile(`(?s)/\*.*?\*/`)
	disallowedSQLRe     = regexp.MustCompile(`(?i)\b(insert|update|delete|drop|alter|create|truncate|merge|replace|copy|attach|detach|install|load|export|import|call|vacuum|checkpoint)\b`)
)

// DuckDBConfig configures read-only DuckDB access for agents.
type DuckDBConfig struct {
	AllowedDir   string
	DefaultDB    string
	BinaryPath   string
	MaxRows      int
	QueryTimeout time.Duration
}

// DuckDBConfigFromEnv builds DuckDBConfig from ANTORC_DUCKDB_DIR and ANTORC_DUCKDB_PATH.
func DuckDBConfigFromEnv() DuckDBConfig {
	dir := strings.TrimSpace(os.Getenv("ANTORC_DUCKDB_DIR"))
	if dir == "" {
		dir = "./data"
	}
	return DuckDBConfig{
		AllowedDir:   dir,
		DefaultDB:    strings.TrimSpace(os.Getenv("ANTORC_DUCKDB_PATH")),
		BinaryPath:   "duckdb",
		MaxRows:      defaultDuckDBMaxRows,
		QueryTimeout: defaultDuckDBTimeout,
	}
}

// DuckDBRunner executes validated read-only SQL queries via the duckdb CLI.
type DuckDBRunner struct {
	cfg DuckDBConfig
}

// NewDuckDBRunner constructs a DuckDBRunner with safe defaults.
func NewDuckDBRunner(cfg DuckDBConfig) *DuckDBRunner {
	if strings.TrimSpace(cfg.BinaryPath) == "" {
		cfg.BinaryPath = "duckdb"
	}
	if cfg.MaxRows <= 0 || cfg.MaxRows > hardDuckDBMaxRows {
		cfg.MaxRows = defaultDuckDBMaxRows
	}
	if cfg.QueryTimeout <= 0 {
		cfg.QueryTimeout = defaultDuckDBTimeout
	}
	return &DuckDBRunner{cfg: cfg}
}

// DuckDBToolDefinitions returns the read-only DuckDB tool schemas.
func DuckDBToolDefinitions() []llm.ToolDefinition {
	return []llm.ToolDefinition{
		toolDef("list_duckdb_tables", "List tables and available database files inside the mounted read-only DuckDB directory.", `{
			"type": "object",
			"properties": {
				"database": {"type": "string", "description": "Optional .duckdb filename relative to ANTORC_DUCKDB_DIR"}
			}
		}`),
		toolDef("query_duckdb", "Execute a read-only SQL query (SELECT/WITH/SHOW/DESCRIBE/EXPLAIN/SUMMARIZE) against the local DuckDB database.", `{
			"type": "object",
			"required": ["sql"],
			"properties": {
				"sql": {"type": "string", "description": "Read-only SQL statement"},
				"database": {"type": "string", "description": "Optional .duckdb filename relative to ANTORC_DUCKDB_DIR"},
				"limit": {"type": "integer", "description": "Max rows to return (default 50, max 200)"}
			}
		}`),
	}
}

// ListTables lists available DuckDB files and tables in the resolved database.
func (d *DuckDBRunner) ListTables(ctx context.Context, caller CallerContext, args json.RawMessage) Envelope {
	if !hasDuckDBAccess(caller) {
		return Failure(ErrForbiddenRole, fmt.Sprintf("agent %q lacks duckdb_reader permission", caller.AgentName), false, "Enable duckdb_reader permission on this agent template.", nil)
	}
	var in struct {
		Database string `json:"database"`
	}
	if len(args) > 0 && string(args) != "null" {
		_ = json.Unmarshal(args, &in)
	}

	files, _ := d.listAvailableFiles()
	dbPath, err := d.ResolveDBPath(in.Database)
	if err != nil {
		return Failure(ErrNotFound, err.Error(), false, "Place a .duckdb file inside the mounted data directory or set ANTORC_DUCKDB_PATH.", map[string]any{
			"allowed_dir":     d.cfg.AllowedDir,
			"available_files": files,
		})
	}

	rows, err := d.runQueryJSON(ctx, dbPath, `SELECT table_schema, table_name, table_type FROM information_schema.tables WHERE table_schema NOT IN ('information_schema','pg_catalog') ORDER BY table_schema, table_name`)
	if err != nil {
		return Failure(ErrValidation, err.Error(), false, "", nil)
	}
	return Success(map[string]any{
		"database":        filepath.Base(dbPath),
		"available_files": files,
		"tables":          rows,
	})
}

// Query validates and executes a read-only SQL query against DuckDB.
func (d *DuckDBRunner) Query(ctx context.Context, caller CallerContext, args json.RawMessage) Envelope {
	if !hasDuckDBAccess(caller) {
		return Failure(ErrForbiddenRole, fmt.Sprintf("agent %q lacks duckdb_reader permission", caller.AgentName), false, "Enable duckdb_reader permission on this agent template.", nil)
	}
	var in struct {
		SQL      string `json:"sql"`
		Database string `json:"database"`
		Limit    int    `json:"limit"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return Failure(ErrValidation, "invalid arguments: "+err.Error(), false, "", nil)
	}
	if err := ValidateReadOnlySQL(in.SQL); err != nil {
		return Failure(ErrValidation, err.Error(), false, "Submit a single read-only SELECT, WITH, SHOW, DESCRIBE, EXPLAIN, or SUMMARIZE query.", nil)
	}

	dbPath, err := d.ResolveDBPath(in.Database)
	if err != nil {
		files, _ := d.listAvailableFiles()
		return Failure(ErrNotFound, err.Error(), false, "Call list_duckdb_tables to inspect available database files.", map[string]any{
			"available_files": files,
		})
	}

	limit := in.Limit
	if limit <= 0 || limit > hardDuckDBMaxRows {
		limit = d.cfg.MaxRows
	}

	rows, err := d.runQueryJSON(ctx, dbPath, in.SQL)
	if err != nil {
		return Failure(ErrValidation, err.Error(), false, "Check SQL syntax and table/column names with list_duckdb_tables.", nil)
	}

	truncated := false
	if len(rows) > limit {
		rows = rows[:limit]
		truncated = true
	}

	return Success(map[string]any{
		"database":  filepath.Base(dbPath),
		"row_count": len(rows),
		"truncated": truncated,
		"rows":      rows,
	})
}

// ResolveDBPath safely resolves a database path constrained within AllowedDir (or DefaultDB).
func (d *DuckDBRunner) ResolveDBPath(requested string) (string, error) {
	req := strings.TrimSpace(requested)
	if req == "" {
		if d.cfg.DefaultDB != "" {
			req = d.cfg.DefaultDB
		} else {
			files, err := d.listAvailableFiles()
			if err != nil {
				return "", err
			}
			if len(files) == 1 {
				req = files[0]
			} else if len(files) == 0 {
				return "", fmt.Errorf("no .duckdb files found in %s", d.cfg.AllowedDir)
			} else {
				return "", fmt.Errorf("multiple .duckdb files found (%s); specify 'database'", strings.Join(files, ", "))
			}
		}
	}

	// Reject explicit path traversal before resolving.
	if strings.Contains(req, "..") {
		return "", errors.New("database path must not contain '..'")
	}

	candidate := req
	if !filepath.IsAbs(candidate) && d.cfg.AllowedDir != "" {
		candidate = filepath.Join(d.cfg.AllowedDir, candidate)
	}

	absCandidate, err := filepath.Abs(candidate)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(absCandidate)
	if err != nil || info.IsDir() {
		return "", fmt.Errorf("database file %q not found", req)
	}

	realCandidate, err := filepath.EvalSymlinks(absCandidate)
	if err != nil {
		return "", err
	}

	if d.cfg.AllowedDir != "" && req != d.cfg.DefaultDB {
		absDir, err := filepath.Abs(d.cfg.AllowedDir)
		if err != nil {
			return "", err
		}
		realDir, err := filepath.EvalSymlinks(absDir)
		if err != nil {
			return "", err
		}
		rel, err := filepath.Rel(realDir, realCandidate)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return "", fmt.Errorf("database path %q is outside allowed directory", req)
		}
	}

	return realCandidate, nil
}

func (d *DuckDBRunner) listAvailableFiles() ([]string, error) {
	if strings.TrimSpace(d.cfg.AllowedDir) == "" {
		return nil, errors.New("ANTORC_DUCKDB_DIR is not configured")
	}
	entries, err := os.ReadDir(d.cfg.AllowedDir)
	if err != nil {
		return nil, fmt.Errorf("read DuckDB dir %q: %w", d.cfg.AllowedDir, err)
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		ext := strings.ToLower(filepath.Ext(e.Name()))
		if ext == ".duckdb" || ext == ".db" {
			out = append(out, e.Name())
		}
	}
	return out, nil
}

// ValidateReadOnlySQL ensures only single-statement read-only SQL runs.
func ValidateReadOnlySQL(raw string) error {
	cleaned := blockCommentRe.ReplaceAllString(raw, " ")
	cleaned = singleLineCommentRe.ReplaceAllString(cleaned, " ")
	cleaned = strings.TrimSpace(cleaned)
	if cleaned == "" {
		return errors.New("sql query cannot be empty")
	}

	// Allow a single trailing semicolon, reject multi-statement batches.
	cleaned = strings.TrimSpace(strings.TrimSuffix(cleaned, ";"))
	if strings.Contains(cleaned, ";") {
		return errors.New("only a single SQL statement is allowed")
	}

	fields := strings.Fields(cleaned)
	if len(fields) == 0 {
		return errors.New("sql query cannot be empty")
	}
	first := strings.ToUpper(fields[0])
	switch first {
	case "SELECT", "WITH", "SHOW", "DESCRIBE", "DESC", "EXPLAIN", "SUMMARIZE", "PRAGMA":
	default:
		return fmt.Errorf("statement starting with %q is not allowed in read-only mode", first)
	}

	// Strip string literals before checking for write/DDL keywords.
	withoutStrings := stripSingleQuotedStrings(cleaned)
	if m := disallowedSQLRe.FindString(withoutStrings); m != "" {
		return fmt.Errorf("keyword %q is forbidden in read-only DuckDB queries", strings.ToUpper(m))
	}
	return nil
}

func stripSingleQuotedStrings(s string) string {
	var sb strings.Builder
	inQuote := false
	for i := 0; i < len(s); i++ {
		if s[i] == '\'' {
			if inQuote && i+1 < len(s) && s[i+1] == '\'' {
				i++
				continue
			}
			inQuote = !inQuote
			continue
		}
		if !inQuote {
			sb.WriteByte(s[i])
		}
	}
	return sb.String()
}

func (d *DuckDBRunner) runQueryJSON(ctx context.Context, dbPath, sql string) ([]map[string]any, error) {
	qCtx, cancel := context.WithTimeout(ctx, d.cfg.QueryTimeout)
	defer cancel()

	cmd := exec.CommandContext(qCtx, d.cfg.BinaryPath, dbPath, "-readonly", "-batch", "-light-mode", "-json", "-c", sql)
	cmd.Stdin = nil
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		errText := strings.TrimSpace(stderr.String())
		if errText == "" {
			errText = err.Error()
		}
		return nil, fmt.Errorf("duckdb query failed: %s", errText)
	}

	out := strings.TrimSpace(stdout.String())
	if out == "" {
		return []map[string]any{}, nil
	}
	var rows []map[string]any
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		return nil, fmt.Errorf("decode duckdb JSON output: %w", err)
	}
	return rows, nil
}

func hasDuckDBAccess(caller CallerContext) bool {
	if caller.AgentName == "duckdb-analyst" {
		return true
	}
	for _, p := range caller.Permissions {
		if strings.EqualFold(p, "duckdb_reader") {
			return true
		}
	}
	return false
}
