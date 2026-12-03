package commands

import (
	"fmt"
	"io"
	"strings"

	"github.com/datatug/datatug-cli/pkg/pipelines"
	"github.com/spf13/cobra"
)

// pipesShowCommand is `datatug pipes show <ref>`.
func pipesShowCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "show <ref>", Short: "Show the contract of one pipe: ports, parameters, where it runs",
		Example: "  datatug pipes show std:filter\n  datatug pipes show builtin:datatug/query\n  datatug pipes show mask-email",
		Args:    cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
			workspace, err := openPipelinesWorkspace(cmd)
			if err != nil {
				return err
			}
			pipe, err := workspace.Pipe(cmd.Context(), args[0])
			if err != nil {
				return pipelinesFailure(cmd, err)
			}
			if pipelinesJSON(cmd) {
				return writePipelinesJSON(cmd.OutOrStdout(), pipe)
			}
			writePipeContract(cmd.OutOrStdout(), pipe)
			return nil
		}}
	addPipelinesFlags(cmd)
	return cmd
}

func writePorts(w io.Writer, title string, ports []pipelines.PortContract) {
	if len(ports) == 0 {
		return
	}
	_, _ = fmt.Fprintln(w, title+":")
	table := newTable(w)
	for _, port := range ports {
		notes := []string{port.Kind}
		if !port.Required {
			notes = append(notes, "optional")
		}
		if port.Variadic {
			notes = append(notes, "variadic")
		}
		_, _ = fmt.Fprintf(table, "  %s\t%s\t%s\n", port.Name, strings.Join(notes, ", "), port.Description)
	}
	_ = table.Flush()
}

// writePipeContract renders a pipe for a person.
func writePipeContract(w io.Writer, pipe *pipelines.PipeContract) {
	_, _ = fmt.Fprintf(w, "%s  (%s %s, %s)\n", pipe.Ref, pipe.ID, pipe.Version, pipe.Kind)
	if pipe.Description != "" {
		_, _ = fmt.Fprintln(w, pipe.Description)
	}
	implementation := pipe.Implementation
	if pipe.Language != "" {
		implementation += " " + pipe.Language
	}
	_, _ = fmt.Fprintf(w, "implementation: %s", implementation)
	if pipe.Location != "" {
		_, _ = fmt.Fprintf(w, ", runs %s", pipe.Location)
	}
	_, _ = fmt.Fprintln(w)
	if !pipe.Supported {
		_, _ = fmt.Fprintf(w, "cannot run here: %s\n", pipe.Unsupported)
	}
	if pipe.Imported != nil {
		state := "unchanged"
		if pipe.Imported.Modified {
			state = "MODIFIED since import"
		}
		_, _ = fmt.Fprintf(w, "imported from %s %s (%s)\n", pipe.Imported.Reference, pipe.Imported.Version, state)
	}
	writePorts(w, "inputs", pipe.Inputs)
	writePorts(w, "outputs", pipe.Outputs)
	if len(pipe.Parameters) > 0 {
		_, _ = fmt.Fprintln(w, "parameters:")
		table := newTable(w)
		for _, parameter := range pipe.Parameters {
			note := parameter.Type
			switch {
			case parameter.Required:
				note += ", required"
			case parameter.HasDefault:
				note += fmt.Sprintf(", default %v", parameter.Default)
			}
			_, _ = fmt.Fprintf(table, "  %s\t%s\t%s\n", parameter.Name, note, parameter.Description)
		}
		_ = table.Flush()
	}
	for _, problem := range pipe.Problems {
		_, _ = fmt.Fprintln(w, problemLine(problem))
	}
}
