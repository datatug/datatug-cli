package commands

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	retireGuardOnce   sync.Once
	retireGuardOpened atomic.Bool
)

const retireGuardDriverName = "updateurlconfig_retire_guard"

type retireGuardDriver struct{}

func (retireGuardDriver) Open(string) (driver.Conn, error) {
	retireGuardOpened.Store(true)
	return nil, errors.New("retired command must never open a database")
}

func registerRetireGuardDriver(t *testing.T) {
	t.Helper()
	retireGuardOnce.Do(func() {
		sql.Register(retireGuardDriverName, retireGuardDriver{})
	})
	retireGuardOpened.Store(false)
	t.Cleanup(func() { retireGuardOpened.Store(false) })
}

// TestUpdateUrlConfigCommandArgs_HelpDoesNotPanic is the repro/regression
// test for the audit's "`datatug updateUrlConfig --help` panics" finding:
// updateUrlConfigCommandArgs registered `flags.StringP("host", "h", ...)`,
// and cobra auto-registers its own `-h, --help` flag on first Execute -
// colliding on the "h" shorthand and panicking
// ("unable to redefine 'h' shorthand"). Every other command in this package
// leaves --help alone, so --host is the one that has to move.
func TestUpdateUrlConfigCommandArgs_HelpDoesNotPanic(t *testing.T) {
	cmd := updateUrlConfigCommandArgs()
	cmd.SetArgs([]string{"--help"})
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)

	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute(--help): %v", err)
	}
	assert.Contains(t, out.String(), "--host")
}

func TestUpdateUrlConfigCommandArgs_HostFlagStillParses(t *testing.T) {
	cmd := updateUrlConfigCommandArgs()
	if err := cmd.Flags().Set("host", "example.com"); err != nil {
		t.Fatalf("Set(host): %v", err)
	}
	got, err := cmd.Flags().GetString("host")
	if err != nil {
		t.Fatalf("GetString(host): %v", err)
	}
	if got != "example.com" {
		t.Errorf("host = %q, want %q", got, "example.com")
	}
}

func TestUpdateUrlConfigCommand_FailsClosedWithZeroDBOpen(t *testing.T) {
	registerRetireGuardDriver(t)
	nonExistentSQLite := filepath.Join(t.TempDir(), "must-not-be-created.db")

	cases := []struct {
		name string
		args []string
	}{
		{
			name: "sentinel driver read query",
			args: []string{"updateUrlConfig", "--driver", retireGuardDriverName, "--host", "db.example", "--user", "alice", "--password", "secret-pw", "--query", "SELECT 1"},
		},
		{
			name: "sentinel driver insert statement",
			args: []string{"updateUrlConfig", "--driver", retireGuardDriverName, "--host", "db.example", "--password", "secret-pw", "--consoleCommand-text", "INSERT INTO users(id) VALUES (1)"},
		},
		{
			name: "sentinel driver drop ddl",
			args: []string{"updateUrlConfig", "--driver", retireGuardDriverName, "--host", "db.example", "--password", "secret-pw", "--consoleCommand-text", "DROP TABLE users"},
		},
		{
			name: "sqlite3 drop ddl does not create or open file",
			args: []string{"updateUrlConfig", "--driver", "sqlite3", "--schema", nonExistentSQLite, "--mode", "rw", "--consoleCommand-text", "DROP TABLE users"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := DatatugCommand()
			var stdout, stderr bytes.Buffer
			root.SetOut(&stdout)
			root.SetErr(&stderr)
			root.SetArgs(tc.args)

			err := root.ExecuteContext(context.Background())
			require.Error(t, err)
			require.ErrorIs(t, err, errLegacySQLRetired)
			assert.Contains(t, err.Error(), "retired")
			assert.Contains(t, err.Error(), "datatug query run")
			assert.False(t, retireGuardOpened.Load(), "retired updateUrlConfig must never open a database")
			assert.NoFileExists(t, nonExistentSQLite)
			assert.NotContains(t, err.Error()+stdout.String()+stderr.String(), "secret-pw")
		})
	}
}
