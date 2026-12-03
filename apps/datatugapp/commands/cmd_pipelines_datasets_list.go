package commands

import (
	"fmt"

	"github.com/spf13/cobra"
)

// pipelinesDatasetsListCommand is `datatug pipelines datasets list`.
func pipelinesDatasetsListCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "list", Short: "List the project's pipeline datasets with their freshness", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		workspace, err := openPipelinesWorkspace(cmd)
		if err != nil {
			return err
		}
		datasets, err := workspace.Datasets(cmd.Context())
		if err != nil {
			return pipelinesFailure(cmd, err)
		}
		if pipelinesJSON(cmd) {
			return writePipelinesJSON(cmd.OutOrStdout(), map[string]any{"datasets": datasets})
		}
		if len(datasets) == 0 {
			_, _ = fmt.Fprintln(cmd.ErrOrStderr(), "no pipeline datasets yet: a pipeline writes one with the sink builtin:datatug/dataset")
			return nil
		}
		table := newTable(cmd.OutOrStdout())
		_, _ = fmt.Fprintln(table, "NAME\tROWS\tAGE\tSTATE\tPIPELINE")
		for _, dataset := range datasets {
			_, _ = fmt.Fprintf(table, "%s\t%d\t%s\t%s\t%s\n", dataset.Name, dataset.Rows, humanAge(dataset.Freshness.AgeSeconds), datasetState(dataset), dataset.PipelineID)
		}
		return table.Flush()
	}}
	addPipelinesFlags(cmd)
	return cmd
}
