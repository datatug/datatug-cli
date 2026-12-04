package commands

import (
	"context"
	"fmt"

	"github.com/datatug/datatug-cli/pkg/pipelines"
	"github.com/spf13/cobra"
)

// pipesTestCommand is `datatug pipe test [id]`.
func pipesTestCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "test [id]", Short: "Run the portable tests of project pipes (tests/*.test.yaml)",
		Long: "Run the portable tests of project pipes (tests/*.test.yaml). A test case is granted what --grant grants, never the `grants` its test file writes.",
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
			grants, _ := cmd.Flags().GetStringArray(pipelinesGrantFlag)
			// Ctrl+C stops the tests through their own path: the processes
			// they started (in process groups of their own) stop too.
			ctx, _, stop := interruptContext(pipelinesContext(cmd))
			defer stop()
			result, err := workspace.TestPipes(ctx, id, grants, onResult)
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
	cmd.Flags().StringArray(pipelinesGrantFlag, nil, "Permission granted to every test case: subprocess, network=host:port, fs.read=path, fs.write=path, env=NAME, secret=NAME (repeatable); a test file's own `grants` are not honoured")
	return cmd
}

// pipelinesContext is the context of a pipelines command: the command's, or
// the background when it was executed without one.
func pipelinesContext(cmd *cobra.Command) context.Context {
	if ctx := cmd.Context(); ctx != nil {
		return ctx
	}
	return context.Background()
}
