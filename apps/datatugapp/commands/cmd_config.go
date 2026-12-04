package commands

import (
	"fmt"
	"os"

	"github.com/datatug/datatug-core/pkg/dtconfig"
	"github.com/spf13/cobra"
)

// configPrintSettings is a seam over dtconfig.PrintSettings so tests can
// drive the print-failure branch. Always dtconfig.PrintSettings in production.
var configPrintSettings = dtconfig.PrintSettings

func configCommandAction(_ *cobra.Command, _ []string) error {
	settings, err := dtconfig.GetSettings()
	if err != nil {
		return fmt.Errorf("failed to get config: %w", err)
	}
	if err = configPrintSettings(settings, dtconfig.FormatYaml, os.Stdout); err != nil {
		return err
	}
	return nil
}

func configCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "config",
		Short: "Prints config",
		RunE:  configCommandAction,
	}
	cmd.AddCommand(configAllowedPipesCommand())
	return cmd
}

// configAllowedPipesCommand is `datatug config allowed-pipes`: the pipes the
// settings file allows `datatug serve` to run with permissions, each with
// its scope and the line it comes from. It reads what serve reads, so a bad
// entry fails here as it fails there.
func configAllowedPipesCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "allowed-pipes",
		Short: "Show which pipes the settings file allows `datatug serve` to run with permissions (server.allowPipes)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			settings, err := loadServeRuntimeSettings()
			if err != nil {
				return fmt.Errorf("failed to read %s: %w", dtconfig.GetConfigFilePath(), err)
			}
			allowed, err := serveAllowedPipes(nil, &settings)
			if err != nil {
				return Exit(err.Error(), exitCodeUsage)
			}
			out := cmd.OutOrStdout()
			lines := allowed.Describe(getProjPathsByID(configuredProjects()))
			if len(lines) == 0 {
				_, _ = fmt.Fprintf(out, "no pipes are allowed in %s; `datatug serve --allow-pipes` adds to this for one server process\n", dtconfig.GetConfigFilePath())
				return nil
			}
			for _, line := range lines {
				_, _ = fmt.Fprintln(out, line)
			}
			return nil
		},
	}
}

// configuredProjects is the settings of the user, or none when they cannot be read.
func configuredProjects() dtconfig.Settings {
	settings, err := dtconfig.GetSettings()
	if err != nil {
		return dtconfig.Settings{}
	}
	return settings
}
