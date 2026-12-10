package commands

import (
	"bytes"
	"database/sql"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The PostgreSQL adapter's import registers the database/sql drivers "pgx" and
// "pgx/v5" in the binary. Even with those drivers linked in, retired
// updateUrlConfig must fail closed with a static error and never open them.
func TestUpdateUrlConfig_RefusesThePgxDrivers(t *testing.T) {
	registered := sql.Drivers()
	var messages []string
	for _, driver := range []string{"pgx", "pgx/v5"} {
		assert.Truef(t, slices.Contains(registered, driver), "%q is registered in the binary: this test is about a real driver name", driver)

		cmd := updateUrlConfigCommandArgs()
		var stdout, stderr bytes.Buffer
		cmd.SetOut(&stdout)
		cmd.SetErr(&stderr)
		cmd.SetArgs([]string{
			"--driver", driver,
			"--host", "db.example.com",
			"--user", "alice",
			"--password", "hunter2-p4ss",
			"--schema", "shop",
			"--consoleCommand-text", "SELECT 1",
		})

		err := cmd.Execute()
		require.Errorf(t, err, "driver %q", driver)
		require.ErrorIs(t, err, errLegacySQLRetired)
		assert.Contains(t, err.Error(), "datatug query run")
		assert.NotContains(t, err.Error(), "hunter2-p4ss")
		assert.NotContains(t, err.Error(), "db.example.com")
		assert.NotContains(t, stdout.String()+stderr.String(), "hunter2-p4ss")
		messages = append(messages, err.Error())
	}
	assert.Equal(t, messages[0], messages[1], "a static message: nothing the caller typed, not even the driver name, is echoed")
}
