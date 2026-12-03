package commands

import (
	"fmt"

	"github.com/datatug/datatug-cli/pkg/pipelines"
	"github.com/spf13/cobra"
)

// pipesImportCommand is `datatug pipes import <publisher>/<name>[@range]`.
func pipesImportCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "import <publisher>/<name>[@range]", Short: "Copy a registry pipe into the project's pipes/ folder and pin it in openflange.lock.yaml",
		Long: `Fetches the pipe, copies its files into pipes/<id>/ and records in the project's
openflange.lock.yaml where it came from: the registry reference, the exact
distribution, its version and the integrity of its files. A pipeline that uses an
imported pipe whose files no longer match the lockfile is refused (E_LOCK).`,
		Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
			workspace, err := openPipelinesWorkspace(cmd)
			if err != nil {
				return err
			}
			request := pipelines.ImportRequest{Reference: args[0]}
			request.As, _ = cmd.Flags().GetString("as")
			request.Replace, _ = cmd.Flags().GetBool("replace")
			result, err := workspace.Import(cmd.Context(), request)
			if err != nil {
				return pipelinesFailure(cmd, err)
			}
			for _, warning := range result.Warnings {
				_, _ = fmt.Fprintln(cmd.ErrOrStderr(), "warning: "+warning)
			}
			if pipelinesJSON(cmd) {
				return writePipelinesJSON(cmd.OutOrStdout(), result)
			}
			_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "imported %s %s into pipes/%s, pinned in %s\nuse it in a pipeline as: pipe: %s\n",
				result.Pipe.Imported.Reference, result.Pipe.Version, lastSegment(result.Pipe.Ref), result.Lockfile, result.Pipe.Ref)
			return nil
		}}
	addPipelinesFlags(cmd)
	addPipelinesRegistryFlags(cmd)
	cmd.Flags().String("as", "", "Id of the project pipe (default: the pipe's own id)")
	cmd.Flags().Bool("replace", false, "Overwrite a project pipe of that id")
	return cmd
}

func lastSegment(ref string) string {
	for i := len(ref) - 1; i >= 0; i-- {
		if ref[i] == '/' {
			return ref[i+1:]
		}
	}
	return ref
}
