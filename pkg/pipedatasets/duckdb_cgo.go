//go:build cgo

package pipedatasets

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"

	_ "github.com/duckdb/duckdb-go/v2" // the DuckDB driver of database/sql
)

// Available reports whether this build can write and read pipeline datasets.
func Available() bool { return true }

// openDuckDB is the single opener of this package: a private DuckDB file of
// the store, or an in-memory session for a query over attached datasets. It
// never opens a project source, and no credential ever reaches it.
var openDuckDB = func(dsn string) (*sql.DB, error) { return sql.Open("duckdb", dsn) }

func quoteLiteral(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
func quoteIdent(s string) string   { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

// duckErr keeps the message of a DuckDB failure and drops nothing else: the
// paths it can name are the store's own.
func duckErr(action string, err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return fmt.Errorf("pipeline dataset: %s: %w", action, err)
}

// materialize builds the DuckDB file dbPath with the table `data` from the
// NDJSON file ndjsonPath and returns the columns DuckDB gave it.
func materialize(ctx context.Context, dbPath, ndjsonPath string, rows int64) ([]Column, error) {
	db, err := openDuckDB(dbPath)
	if err != nil {
		return nil, duckErr("open", err)
	}
	create := "CREATE TABLE " + TableName + " AS SELECT * FROM read_json_auto(" + quoteLiteral(ndjsonPath) + ", format='newline_delimited')"
	if rows == 0 {
		// read_json_auto cannot give an empty file columns.
		create = "CREATE TABLE " + TableName + " (" + quoteIdent(ValueColumn) + " JSON)"
	}
	if _, err = db.ExecContext(ctx, create); err != nil {
		_ = db.Close()
		return nil, duckErr("materialise", err)
	}
	columns, err := describe(ctx, db)
	if closeErr := db.Close(); err == nil && closeErr != nil {
		err = duckErr("close", closeErr)
	}
	return columns, err
}

func describe(ctx context.Context, db *sql.DB) ([]Column, error) {
	rows, err := db.QueryContext(ctx, "SELECT column_name, data_type FROM information_schema.columns WHERE table_name = "+quoteLiteral(TableName)+" ORDER BY ordinal_position")
	if err != nil {
		return nil, duckErr("describe", err)
	}
	defer func() { _ = rows.Close() }()
	var columns []Column
	for rows.Next() {
		var c Column
		if err := rows.Scan(&c.Name, &c.Type); err != nil {
			return nil, duckErr("describe", err)
		}
		columns = append(columns, c)
	}
	return columns, rows.Err()
}

// emitJSONRows runs query, whose single column is one JSON object per row.
func emitJSONRows(ctx context.Context, conn *sql.Conn, query string, emit func([]byte) error) error {
	rows, err := conn.QueryContext(ctx, query)
	if err != nil {
		return duckErr("query", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var row sql.RawBytes
		if err := rows.Scan(&row); err != nil {
			return duckErr("read", err)
		}
		// RawBytes is valid until the next call of Next: the row is copied.
		if err := emit(append([]byte(nil), row...)); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return duckErr("read", err)
	}
	return ctx.Err()
}

func readTable(ctx context.Context, dbPath string, wrapped bool, o ReadOptions, emit func([]byte) error) error {
	db, err := openDuckDB(dbPath + "?access_mode=read_only")
	if err != nil {
		return duckErr("open", err)
	}
	defer func() { _ = db.Close() }()
	conn, err := db.Conn(ctx)
	if err != nil {
		return duckErr("open", err)
	}
	defer func() { _ = conn.Close() }()
	query := "SELECT CAST(to_json(q) AS VARCHAR) FROM " + TableName + " AS q"
	if wrapped {
		query = "SELECT CAST(to_json(q." + quoteIdent(ValueColumn) + ") AS VARCHAR) FROM " + TableName + " AS q"
	}
	if o.Limit > 0 {
		query += fmt.Sprintf(" LIMIT %d", o.Limit)
	}
	if o.Offset > 0 {
		query += fmt.Sprintf(" OFFSET %d", o.Offset)
	}
	return emitJSONRows(ctx, conn, query, emit)
}

func queryTables(ctx context.Context, tables map[string]string, sqlText string, emit func([]byte) error) error {
	db, err := openDuckDB("")
	if err != nil {
		return duckErr("open", err)
	}
	defer func() { _ = db.Close() }()
	conn, err := db.Conn(ctx)
	if err != nil {
		return duckErr("open", err)
	}
	defer func() { _ = conn.Close() }()
	ids := make([]string, 0, len(tables))
	for id := range tables {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var setup []string
	for i, id := range ids {
		alias := fmt.Sprintf("pipeline_dataset_%d", i)
		setup = append(setup,
			"ATTACH "+quoteLiteral(tables[id])+" AS "+alias+" (READ_ONLY)",
			"CREATE VIEW "+quoteIdent(id)+" AS SELECT * FROM "+alias+"."+TableName)
	}
	// From here on the session reaches nothing but what is attached.
	setup = append(setup,
		"SET autoinstall_known_extensions=false",
		"SET autoload_known_extensions=false",
		"SET enable_external_access=false",
		"SET lock_configuration=true")
	for _, statement := range setup {
		if _, err := conn.ExecContext(ctx, statement); err != nil {
			return duckErr("prepare the query session", err)
		}
	}
	text := strings.TrimRight(strings.TrimSpace(sqlText), "; \t\r\n")
	return emitJSONRows(ctx, conn, "SELECT CAST(to_json(q) AS VARCHAR) FROM (\n"+text+"\n) AS q", emit)
}
