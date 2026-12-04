package commands

import (
	"fmt"

	"github.com/spf13/cobra"
)

// pipelinesListCommand is `datatug pipeline list`.
func pipelinesListCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "list", Short: "List the project's pipelines", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		workspace, err := openPipelinesWorkspace(cmd)
		if err != nil {
			return err
		}
		list, err := workspace.ListPipelines(cmd.Context())
		if err != nil {
			return pipelinesFailure(cmd, err)
		}
		if pipelinesJSON(cmd) {
			return writePipelinesJSON(cmd.OutOrStdout(), map[string]any{"pipelines": list})
		}
		if len(list) == 0 {
			_, _ = fmt.Fprintln(cmd.ErrOrStderr(), "the project has no pipelines yet (pipelines/<id>/pipeline.yaml)")
			return nil
		}
		table := newTable(cmd.OutOrStdout())
		_, _ = fmt.Fprintln(table, "ID\tNODES\tTITLE")
		for _, pipeline := range list {
			nodes := fmt.Sprint(pipeline.Nodes)
			if pipeline.Nodes < 0 {
				nodes = "invalid"
			}
			if pipeline.Draft {
				nodes += " (draft)"
			}
			_, _ = fmt.Fprintf(table, "%s\t%s\t%s\n", pipeline.ID, nodes, pipeline.Title)
		}
		return table.Flush()
	}}
	addPipelinesFlags(cmd)
	return cmd
}
