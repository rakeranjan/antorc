package migrations

import _ "embed"

// InitialSchemaSQL contains 001_initial_schema.sql for automatic startup migration.
//
//go:embed 001_initial_schema.sql
var InitialSchemaSQL string
