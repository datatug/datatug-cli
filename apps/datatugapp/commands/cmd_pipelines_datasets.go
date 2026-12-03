package commands

import (
	"fmt"
	"time"

	"github.com/datatug/datatug-cli/pkg/pipelines"
	"github.com/spf13/cobra"
)

// pipelinesDatasetsCommand is `datatug pipelines datasets`.
func pipelinesDatasetsCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "datasets",
		Short: "List, inspect and refresh pipeline datasets: the DuckDB snapshots pipelines write",
		Long: `A pipeline dataset is what the sink builtin:datatug/dataset stores: one DuckDB
file per dataset, private to you, outside every Git repository
(~/.datatug/pipeline-datasets/<project>/). It is a snapshot: it changes only when
its pipeline runs again. Each dataset records which pipeline, node and run wrote
it and from which queries, and is reported as stale once its pipeline changes.`,
	}
	cmd.AddCommand(pipelinesDatasetsListCommand(), pipelinesDatasetsShowCommand(), pipelinesDatasetsRefreshCommand())
	return cmd
}

// datasetState is fresh, or why the dataset is stale.
func datasetState(dataset pipelines.Dataset) string {
	if !dataset.Freshness.Stale {
		return "fresh"
	}
	return "stale (" + dataset.Freshness.Reason + ")"
}

// humanAge renders an age in the largest unit that fits.
func humanAge(seconds int64) string {
	age := time.Duration(seconds) * time.Second
	switch {
	case age < time.Minute:
		return fmt.Sprintf("%ds", seconds)
	case age < time.Hour:
		return fmt.Sprintf("%dm", int(age.Minutes()))
	case age < 48*time.Hour:
		return fmt.Sprintf("%dh", int(age.Hours()))
	}
	return fmt.Sprintf("%dd", int(age.Hours()/24))
}
