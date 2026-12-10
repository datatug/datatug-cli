package commands

import (
	"github.com/spf13/cobra"
)

func updateUrlConfigCommandArgs() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "updateUrlConfig",
		Short: "Retired legacy SQL execution command (use `datatug query run`)",
		Long:  "The `updateUrlConfig` command has been retired because unguarded legacy SQL execution is outside unified access grants. Use `datatug query run` instead.",
		RunE:  updateUrlConfigCommandAction,
	}
	flags := cmd.Flags()
	flags.StringP("driver", "D", "", "SQL driver")
	// No shorthand: "-h" collides with cobra's own --help flag, which it
	// auto-registers on first Execute and panics if the shorthand is taken.
	flags.String("host", "localhost", "Database host")
	flags.String("mode", "", "rw - ReadWrite, ro - ReadOnly (default for SQLite)")
	flags.String("port", "", "Database port")
	flags.StringP("user", "U", "", "Database user")
	flags.StringP("password", "P", "", "Database password")
	flags.StringP("project", "p", "", "DataTug project ID")
	flags.StringP("schema", "s", "", "Database schema")
	flags.StringP("query", "q", "", "SQL query")
	flags.StringP("consoleCommand-text", "t", "", "SQL command text")
	flags.StringP("output-path", "o", "", "Output path")
	flags.StringP("output-format", "f", "csv", "Output format (csv)")
	return cmd
}

func updateUrlConfigCommandAction(_ *cobra.Command, _ []string) error {
	return errLegacySQLRetired
}
