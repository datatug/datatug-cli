package commands

import (
	"fmt"
	"sort"
	"strings"

	"github.com/spf13/cobra"
)

// pipelinesShowCommand is `datatug pipelines show <id>`.
func pipelinesShowCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "show <id>", Short: "Show one pipeline: its nodes, connections and whether it validates",
		Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
			workspace, err := openPipelinesWorkspace(cmd)
			if err != nil {
				return err
			}
			pipeline, err := workspace.GetPipeline(cmd.Context(), args[0])
			if err != nil {
				return pipelinesFailure(cmd, err)
			}
			if pipelinesJSON(cmd) {
				return writePipelinesJSON(cmd.OutOrStdout(), pipeline)
			}
			out := cmd.OutOrStdout()
			_, _ = fmt.Fprintf(out, "pipelines/%s  %s\n", pipeline.ID, pipeline.Hash)
			if pipeline.Document != nil {
				table := newTable(out)
				_, _ = fmt.Fprintln(table, "NODE\tPIPE\tINPUTS")
				for _, node := range pipeline.Document.Nodes {
					var inputs []string
					for port, sources := range node.Inputs {
						inputs = append(inputs, port+" <- "+strings.Join(sources, ", "))
					}
					sort.Strings(inputs)
					_, _ = fmt.Fprintf(table, "%s\t%s\t%s\n", node.ID, node.Pipe, strings.Join(inputs, "; "))
				}
				_ = table.Flush()
				names := make([]string, 0, len(pipeline.Document.Outputs))
				for name := range pipeline.Document.Outputs {
					names = append(names, name)
				}
				sort.Strings(names)
				for _, name := range names {
					_, _ = fmt.Fprintf(out, "output %s <- %s\n", name, pipeline.Document.Outputs[name])
				}
			}
			writeValidation(cmd.ErrOrStderr(), "pipelines/"+pipeline.ID, pipeline.Validation)
			return nil
		}}
	addPipelinesFlags(cmd)
	return cmd
}
