package commands

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// cov100eResult is a canned result set served by the fake SQL driver (still used
// by cov100j_session_test.go).
type cov100eResult struct {
	cols    []string
	types   []string
	data    [][]driver.Value
	nextErr error
}

var (
	cov100eOnce    sync.Once
	cov100eResults = map[string]cov100eResult{}
)

const cov100eDriverName = "cov100e_fake"

type cov100eDrv struct{}

func (cov100eDrv) Open(string) (driver.Conn, error) { return cov100eConn{}, nil }

type cov100eConn struct{}

func (cov100eConn) Prepare(q string) (driver.Stmt, error) { return cov100eStmt{q: q}, nil }
func (cov100eConn) Close() error                          { return nil }
func (cov100eConn) Begin() (driver.Tx, error)             { return cov100eTx{}, nil }

type cov100eTx struct{}

func (cov100eTx) Commit() error   { return nil }
func (cov100eTx) Rollback() error { return nil }

func (cov100eConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	return cov100eTx{}, nil
}

type cov100eStmt struct{ q string }

func (cov100eStmt) Close() error  { return nil }
func (cov100eStmt) NumInput() int { return -1 }
func (cov100eStmt) Exec([]driver.Value) (driver.Result, error) {
	return nil, errors.New("no exec")
}
func (s cov100eStmt) Query([]driver.Value) (driver.Rows, error) {
	return &cov100eRows{res: cov100eResults[s.q]}, nil
}

type cov100eRows struct {
	res cov100eResult
	i   int
}

func (r *cov100eRows) Columns() []string { return r.res.cols }
func (r *cov100eRows) Close() error      { return nil }
func (r *cov100eRows) Next(dest []driver.Value) error {
	if r.res.nextErr != nil {
		return r.res.nextErr
	}
	if r.i >= len(r.res.data) {
		return io.EOF
	}
	copy(dest, r.res.data[r.i])
	r.i++
	return nil
}
func (r *cov100eRows) ColumnTypeDatabaseTypeName(i int) string { return r.res.types[i] }

func cov100eSetup(t *testing.T) {
	t.Helper()
	cov100eOnce.Do(func() { sql.Register(cov100eDriverName, cov100eDrv{}) })
	cov100eResults = map[string]cov100eResult{}
	t.Cleanup(func() {
		cov100eResults = map[string]cov100eResult{}
	})
}

func TestCov100eUpdateUrlConfigCommandAction_Retired(t *testing.T) {
	registerRetireGuardDriver(t)
	outputCSV := filepath.Join(t.TempDir(), "should-not-exist.csv")

	for _, tc := range []struct {
		name  string
		flags map[string]string
	}{
		{
			name: "command text select",
			flags: map[string]string{
				"driver":              retireGuardDriverName,
				"consoleCommand-text": "SELECT 1",
			},
		},
		{
			name: "insert with output path and port/mode",
			flags: map[string]string{
				"driver":              retireGuardDriverName,
				"host":                "db.example",
				"port":                "1433",
				"mode":                "rw",
				"user":                "sa",
				"password":            "cov100e-secret",
				"schema":              "shop",
				"consoleCommand-text": "INSERT INTO t VALUES (1)",
				"output-path":         outputCSV,
				"output-format":       "csv",
			},
		},
		{
			name: "drop table ddl",
			flags: map[string]string{
				"driver":              retireGuardDriverName,
				"consoleCommand-text": "DROP TABLE t",
			},
		},
		{
			name: "both query and command text",
			flags: map[string]string{
				"query":               "SELECT 1",
				"consoleCommand-text": "DROP TABLE t",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := updateUrlConfigCommandArgs()
			var stdout, stderr bytes.Buffer
			cmd.SetOut(&stdout)
			cmd.SetErr(&stderr)
			for k, val := range tc.flags {
				require.NoError(t, cmd.Flags().Set(k, val))
			}

			err := updateUrlConfigCommandAction(cmd, nil)
			require.ErrorIs(t, err, errLegacySQLRetired)
			assert.Contains(t, err.Error(), "retired")
			assert.Contains(t, err.Error(), "datatug query run")
			assert.False(t, retireGuardOpened.Load(), "retired command must never open a database")
			assert.NoFileExists(t, outputCSV)
			assert.Empty(t, stdout.String())
			assert.Empty(t, stderr.String())
		})
	}
}
