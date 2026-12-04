package commands

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"
)

const pipelinesRowsFlag = "rows"

// pipelinesDatasetsShowCommand is `datatug pipeline dataset show <name>`.
func pipelinesDatasetsShowCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "show <name>", Short: "Show one pipeline dataset: columns, provenance, freshness; --rows prints rows",
		Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
			workspace, err := openPipelinesWorkspace(cmd)
			if err != nil {
				return err
			}
			rows, _ := cmd.Flags().GetInt(pipelinesRowsFlag)
			dataset, err := workspace.Dataset(cmd.Context(), args[0])
			if err != nil {
				return pipelinesFailure(cmd, err)
			}
			if pipelinesJSON(cmd) {
				document := map[string]any{"dataset": dataset}
				if rows > 0 {
					preview, err := workspace.DatasetPreview(cmd.Context(), args[0], rows)
					if err != nil {
						return pipelinesFailure(cmd, err)
					}
					document["preview"] = preview
				}
				return writePipelinesJSON(cmd.OutOrStdout(), document)
			}
			info := cmd.ErrOrStderr()
			_, _ = fmt.Fprintf(info, "%s: %d rows, %s, written %s ago (%s)\n", dataset.Name, dataset.Rows, datasetState(*dataset),
				humanAge(dataset.Freshness.AgeSeconds), dataset.FinishedAt.Format(time.RFC3339))
			_, _ = fmt.Fprintf(info, "written by pipelines/%s, node %s, run %s\n", dataset.PipelineID, dataset.Node, dataset.RunID)
			for _, source := range dataset.Sources {
				_, _ = fmt.Fprintf(info, "source: node %s, %s %s %s %s\n", source.Node, source.Kind, source.QueryID, source.Environment, source.Connection)
			}
			_, _ = fmt.Fprintf(info, "table in builtin:datatug/dataset-source: %s\n", dataset.Table)
			table := newTable(info)
			_, _ = fmt.Fprintln(table, "COLUMN\tTYPE")
			for _, column := range dataset.Columns {
				_, _ = fmt.Fprintf(table, "%s\t%s\n", column.Name, column.Type)
			}
			_ = table.Flush()
			if rows > 0 {
				preview, err := workspace.DatasetPreview(cmd.Context(), args[0], rows)
				if err != nil {
					return pipelinesFailure(cmd, err)
				}
				for _, item := range preview.Items {
					_, _ = fmt.Fprintln(cmd.OutOrStdout(), string(item))
				}
				if preview.Truncated {
					_, _ = fmt.Fprintf(info, "showing %d of %d rows\n", len(preview.Items), preview.Rows)
				}
			}
			return nil
		}}
	addPipelinesFlags(cmd)
	addPipelinesSessionFlags(cmd)
	cmd.Flags().Int(pipelinesRowsFlag, 0, "Print the first N rows as NDJSON on stdout (at most 1000)")
	return cmd
}
