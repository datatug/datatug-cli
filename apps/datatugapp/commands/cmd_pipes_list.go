package commands

import (
	"fmt"

	"github.com/datatug/datatug-cli/pkg/pipelines"
	"github.com/spf13/cobra"
)

const pipesSourceFlag = "source"

// pipesListCommand is `datatug pipes list`.
func pipesListCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "list", Short: "List the pipes a pipeline of the project can use", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		source, _ := cmd.Flags().GetString(pipesSourceFlag)
		switch source {
		case "", pipelines.PipeSourceStd, pipelines.PipeSourceBuiltin, pipelines.PipeSourceProject:
		default:
			return Exit(fmt.Sprintf("--%s is one of std, builtin, project; not %q", pipesSourceFlag, source), exitCodeUsage)
		}
		workspace, err := openPipelinesWorkspace(cmd)
		if err != nil {
			return err
		}
		library, err := workspace.Library(cmd.Context())
		if err != nil {
			return pipelinesFailure(cmd, err)
		}
		if pipelinesJSON(cmd) {
			return writePipelinesJSON(cmd.OutOrStdout(), library)
		}
		table := newTable(cmd.OutOrStdout())
		_, _ = fmt.Fprintln(table, "REF\tKIND\tRUNS\tDESCRIPTION")
		for _, group := range [][]pipelines.PipeContract{library.Project, library.Builtin, library.Std} {
			for _, pipe := range group {
				if source != "" && pipe.Source != source {
					continue
				}
				runs := pipe.Location
				if !pipe.Supported {
					runs = "unsupported"
				}
				_, _ = fmt.Fprintf(table, "%s\t%s\t%s\t%s\n", pipe.Ref, pipe.Kind, runs, pipe.Description)
			}
		}
		_ = table.Flush()
		for _, group := range [][]pipelines.PipeContract{library.Project, library.Builtin, library.Std} {
			for _, pipe := range group {
				if !pipe.Supported && (source == "" || pipe.Source == source) {
					_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s cannot run here: %s\n", pipe.Ref, pipe.Unsupported)
				}
			}
		}
		return nil
	}}
	addPipelinesFlags(cmd)
	cmd.Flags().String(pipesSourceFlag, "", "Only pipes of one source: std, builtin or project")
	return cmd
}
