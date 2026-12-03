package commands

import "github.com/spf13/cobra"

// pipelinesCommand is `datatug pipeline`: the OpenFlange pipelines of a project.
func pipelinesCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "pipeline",
		Short: "List, inspect, validate and run the project's pipelines, and manage their datasets",
		Long: `A pipeline connects pipes into a graph (https://openflange.org/): queries of
the project's databases as sources, transformations, and pipeline datasets as
sinks. A pipeline lives in pipelines/<id>/pipeline.yaml; its visual layout is a
separate file beside it and never changes what the pipeline does.`,
	}
	cmd.AddCommand(pipelinesListCommand(), pipelinesShowCommand(), pipelinesValidateCommand(), pipelinesRunCommand(), pipelinesDatasetsCommand(), hiddenPlural(pipelinesDatasetsCommand(), "datasets"))
	return cmd
}
