package commands

import (
	"fmt"

	"github.com/datatug/datatug-cli/pkg/pipelines"
	"github.com/spf13/cobra"
)

// pipesTestCommand is `datatug pipes test [id]`.
func pipesTestCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "test [id]", Short: "Run the portable tests of project pipes (tests/*.test.yaml)",
		Args: cobra.MaximumNArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
			workspace, err := openPipelinesWorkspace(cmd)
			if err != nil {
				return err
			}
			id := ""
			if len(args) == 1 {
				id = args[0]
			}
			var onResult func(pipelines.TestCase)
			if !pipelinesJSON(cmd) {
				onResult = func(c pipelines.TestCase) {
					mark := "ok  "
					if !c.Passed {
						mark = "FAIL"
					}
					_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s %s: %s (%dms)\n", mark, c.File, c.Name, c.DurationMs)
					for _, failure := range c.Failures {
						_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "     %s %s\n", failure.Port, failure.Message)
						if failure.Diff != "" {
							_, _ = fmt.Fprintln(cmd.ErrOrStderr(), failure.Diff)
						}
					}
				}
			}
			result, err := workspace.TestPipes(cmd.Context(), id, onResult)
			if err != nil {
				return pipelinesFailure(cmd, err)
			}
			if pipelinesJSON(cmd) {
				if err := writePipelinesJSON(cmd.OutOrStdout(), result); err != nil {
					return err
				}
			} else {
				_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%d passed, %d failed in %d %s\n", result.Passed, result.Failed, result.Files, plural(result.Files, "file"))
			}
			if result.Failed > 0 {
				return Reported(fmt.Sprintf("%d tests failed", result.Failed), exitCodePipelineFailed)
			}
			return nil
		}}
	addPipelinesFlags(cmd)
	return cmd
}
