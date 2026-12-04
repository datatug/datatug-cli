package commands

import "github.com/spf13/cobra"

// pipesCommand is `datatug pipe`: the OpenFlange pipes a pipeline of the
// project can use.
func pipesCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "pipe",
		Short: "List, inspect, validate, test, search and import OpenFlange pipes",
		Long: `A pipe is one step of a pipeline: a source, a transformation or a sink with
named inputs, outputs and parameters (https://openflange.org/). A pipeline of a
project can use the standard library (std:...), the DataTug builtins
(builtin:datatug/...) and the project's own pipes in pipes/<id>/OPENFLANGE.md.`,
	}
	cmd.AddCommand(pipesListCommand(), pipesShowCommand(), pipesValidateCommand(), pipesTestCommand(), pipesSearchCommand(), pipesImportCommand())
	return cmd
}

// hiddenPlural is a command group under its plural name: it works, and help
// lists the singular name only (the convention of this command line).
func hiddenPlural(group *cobra.Command, plural string) *cobra.Command {
	group.Use, group.Hidden = plural, true
	return group
}
