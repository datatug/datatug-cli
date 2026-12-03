package commands

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/datatug/datatug-cli/pkg/pipelines"
	"github.com/openflange/openflange-go/stream"
	"github.com/spf13/cobra"
)

const (
	pipelinesInputFlag  = "input"
	pipelinesOutputFlag = "output"
)

// pipelineRuns keeps the runs of this process.
var pipelineRuns = pipelines.NewManager()

// pipelinesRunCommand is `datatug pipelines run <id>`.
func pipelinesRunCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "run <id>", Short: "Run a pipeline: queries in, transformed records and pipeline datasets out",
		Long: `Validates the pipeline, then runs it. Query nodes read through the project's
connections and access policies, exactly as ` + "`datatug query run`" + ` does.

Data goes to stdout and nothing else does: a pipeline with one output writes it
there as NDJSON unless --output sends it to a file. Status, diagnostics and the
summary go to stderr. Ctrl-C stops the run cleanly; a pipeline dataset is
replaced only by a run that delivered all of it.

Exit codes: 0 completed, 1 failed or not valid, 2 usage, 130 interrupted.`,
		Example: `  datatug pipelines run customer-emails
  datatug pipelines run customer-emails --param since=2026-01-01 --output masked=masked.ndjson
  datatug pipelines run enrich --input people=people.ndjson --grant network=api.example.com:443 --json`,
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
			options := pipelines.StartOptions{Inputs: map[string]stream.Reader{}, Outputs: map[string]stream.Writer{}}
			var files []*os.File
			defer func() {
				for _, file := range files {
					_ = file.Close()
				}
			}()
			inputs, _ := cmd.Flags().GetStringArray(pipelinesInputFlag)
			for _, pair := range inputs {
				name, path, ok := cutPair(pair)
				if !ok {
					return Exit(fmt.Sprintf("--%s takes name=path, not %q", pipelinesInputFlag, pair), exitCodeUsage)
				}
				var reader io.Reader = cmd.InOrStdin()
				if path != "-" {
					file, err := os.Open(path)
					if err != nil {
						return Exit(fmt.Sprintf("--%s %s: the file cannot be read", pipelinesInputFlag, name), exitCodeUsage)
					}
					files, reader = append(files, file), file
				}
				options.Inputs[name] = stream.NewNDJSONReader(reader)
			}
			outputs, _ := cmd.Flags().GetStringArray(pipelinesOutputFlag)
			for _, pair := range outputs {
				name, path, ok := cutPair(pair)
				if !ok {
					return Exit(fmt.Sprintf("--%s takes name=path, not %q", pipelinesOutputFlag, pair), exitCodeUsage)
				}
				var writer io.Writer = cmd.OutOrStdout()
				if path != "-" {
					file, err := os.Create(path)
					if err != nil {
						return Exit(fmt.Sprintf("--%s %s: the file cannot be written", pipelinesOutputFlag, name), exitCodeUsage)
					}
					files, writer = append(files, file), file
				}
				options.Outputs[name] = stream.NewNDJSONWriter(writer)
			}
			if !pipelinesJSON(cmd) {
				options.DefaultOutput = stream.NewNDJSONWriter(cmd.OutOrStdout())
			}
			return runPipelineCommand(cmd, func(ctx context.Context) (*pipelines.Run, error) {
				return pipelineRuns.Start(ctx, workspace, args[0], request, options)
			})
		}}
	addPipelinesFlags(cmd)
	addPipelinesRunInputFlags(cmd)
	addPipelinesSessionFlags(cmd)
	cmd.Flags().StringArray(pipelinesInputFlag, nil, "NDJSON file for a pipeline input, name=path; `-` is stdin (repeatable)")
	cmd.Flags().StringArray(pipelinesOutputFlag, nil, "NDJSON file for a pipeline output, name=path; `-` is stdout (repeatable)")
	cmd.Flags().BoolP(queryQuietFlag, "q", false, "No live status and no summary; diagnostics of level warn and error only")
	return cmd
}

// runPipelineCommand starts a run, shows it while it runs, and reports it:
// live status on a terminal, then diagnostics and a summary on stderr, or
// the final status as JSON on stdout.
func runPipelineCommand(cmd *cobra.Command, start func(context.Context) (*pipelines.Run, error)) error {
	parent := cmd.Context()
	if parent == nil {
		parent = context.Background()
	}
	ctx, _, stop := interruptContext(parent)
	defer stop()
	run, err := start(ctx)
	if err != nil {
		return pipelinesFailure(cmd, err)
	}
	stderr := cmd.ErrOrStderr()
	quiet, _ := cmd.Flags().GetBool(queryQuietFlag)
	live := !quiet && !pipelinesJSON(cmd) && writerIsTerminal(stderr)
	status := run.Status()
	for !status.Terminal() {
		// The run ends soon after ctx does, so waiting is not bound to ctx.
		status = run.Wait(context.Background(), status.Revision)
		if live {
			_, _ = fmt.Fprint(stderr, "\r\033[K"+liveStatusLine(status))
		}
	}
	if live {
		_, _ = fmt.Fprint(stderr, "\r\033[K")
	}
	for _, entry := range run.Logs("", 0).Entries {
		if entry.Level == "debug" || quiet && entry.Level == "info" {
			continue
		}
		_, _ = fmt.Fprintf(stderr, "%s [%s] %s\n", entry.Level, entry.Node, entry.Message)
	}
	if pipelinesJSON(cmd) {
		if err := writePipelinesJSON(cmd.OutOrStdout(), status); err != nil {
			return err
		}
	} else if !quiet {
		writeRunSummary(stderr, status)
	}
	switch status.State {
	case pipelines.StateCompleted:
		return nil
	case pipelines.StateCancelled:
		return Reported("the run was cancelled", exitCodeInterrupted)
	}
	if quiet && status.Error != nil {
		_, _ = fmt.Fprintln(stderr, problemLine(*status.Error))
	}
	return Reported("the run failed", exitCodePipelineFailed)
}

// liveStatusLine is the one line a terminal shows while a run is in progress.
func liveStatusLine(status pipelines.RunStatus) string {
	done, records := 0, int64(0)
	var active []string
	for _, node := range status.Nodes {
		records += node.RecordsOut
		switch node.State {
		case pipelines.StateCompleted:
			done++
		case pipelines.StateRunning:
			if len(active) < 3 {
				active = append(active, fmt.Sprintf("%s %d", node.ID, node.RecordsOut))
			}
		}
	}
	return fmt.Sprintf("running %s  %d/%d nodes done  %d records  %s", (time.Duration(status.DurationMs) * time.Millisecond).Round(100*time.Millisecond),
		done, len(status.Nodes), records, strings.Join(active, "  "))
}

// writeRunSummary is the summary of a run that has ended.
func writeRunSummary(w io.Writer, status pipelines.RunStatus) {
	_, _ = fmt.Fprintf(w, "run %s of pipelines/%s: %s in %s\n", status.RunID, status.PipelineID, status.State, time.Duration(status.DurationMs)*time.Millisecond)
	table := newTable(w)
	_, _ = fmt.Fprintln(table, "  NODE\tSTATE\tIN\tOUT\tTIME")
	for _, node := range status.Nodes {
		_, _ = fmt.Fprintf(table, "  %s\t%s\t%d\t%d\t%dms\n", node.ID, node.State, node.RecordsIn, node.RecordsOut, node.DurationMs)
	}
	_ = table.Flush()
	for _, conversion := range status.Conversions {
		_, _ = fmt.Fprintf(w, "  converted %s -> %s: %s\n", conversion.From, conversion.To, conversion.Conversion)
	}
	if len(status.Datasets) > 0 {
		_, _ = fmt.Fprintf(w, "  pipeline datasets written: %s\n", strings.Join(status.Datasets, ", "))
	}
	if status.Error != nil {
		_, _ = fmt.Fprintln(w, problemLine(*status.Error))
		if status.PartialOutput {
			_, _ = fmt.Fprintln(w, "  output was partly delivered before the run ended; treat it as incomplete")
		}
	}
}
