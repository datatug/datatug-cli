package commands

import (
	"context"

	"github.com/datatug/datatug-cli/pkg/pipelines"
	"github.com/spf13/cobra"
)

// pipelinesDatasetsRefreshCommand is `datatug pipelines datasets refresh <name>`.
func pipelinesDatasetsRefreshCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "refresh <name>", Short: "Refresh a pipeline dataset by running the pipeline that writes it",
		Long: `Runs the pipeline that wrote the dataset. Every dataset that pipeline writes is
refreshed with it. A run that fails or is interrupted leaves the previous
snapshot as it was.`,
		Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
			workspace, err := openPipelinesWorkspace(cmd)
			if err != nil {
				return err
			}
			params, err := pipelineParams(cmd)
			if err != nil {
				return err
			}
			request := pipelines.RunRequest{Parameters: params, CoerceParameters: true}
			request.Grants, _ = cmd.Flags().GetStringArray(pipelinesGrantFlag)
			return runPipelineCommand(cmd, func(ctx context.Context) (*pipelines.Run, error) {
				return pipelineRuns.Refresh(ctx, workspace, args[0], request)
			})
		}}
	addPipelinesFlags(cmd)
	addPipelinesRunInputFlags(cmd)
	addPipelinesSessionFlags(cmd)
	cmd.Flags().BoolP(queryQuietFlag, "q", false, "No live status and no summary; diagnostics of level warn and error only")
	return cmd
}
