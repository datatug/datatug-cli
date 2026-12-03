package commands

import (
	"fmt"
	"strings"

	"github.com/datatug/datatug-cli/pkg/pipelines"
	"github.com/spf13/cobra"
)

// pipesSearchCommand is `datatug pipes search [text]`.
func pipesSearchCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "search [text]", Short: "Search the OpenFlange registry for pipes",
		RunE: func(cmd *cobra.Command, args []string) error {
			workspace, err := openPipelinesWorkspace(cmd)
			if err != nil {
				return err
			}
			query := pipelines.SearchQuery{Text: strings.Join(args, " ")}
			query.Language, _ = cmd.Flags().GetString("language")
			query.License, _ = cmd.Flags().GetString("license")
			query.Limit, _ = cmd.Flags().GetInt("limit")
			query.IncludeDeprecated, _ = cmd.Flags().GetBool("deprecated")
			found, err := workspace.Search(cmd.Context(), query)
			if err != nil {
				return pipelinesFailure(cmd, err)
			}
			if pipelinesJSON(cmd) {
				return writePipelinesJSON(cmd.OutOrStdout(), found)
			}
			if len(found.Pipes) == 0 {
				_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "no pipe matches in %s\n", found.Registry)
				return nil
			}
			table := newTable(cmd.OutOrStdout())
			_, _ = fmt.Fprintln(table, "ID\tLATEST\tLANGUAGES\tDESCRIPTION")
			for _, pipe := range found.Pipes {
				description := pipe.Description
				if pipe.Deprecated {
					description = "(deprecated) " + description
				}
				_, _ = fmt.Fprintf(table, "%s\t%s\t%s\t%s\n", pipe.ID, pipe.Latest, strings.Join(pipe.Languages, ","), description)
			}
			_ = table.Flush()
			_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "import one with: datatug pipes import <id>\n")
			return nil
		}}
	addPipelinesFlags(cmd)
	addPipelinesRegistryFlags(cmd)
	cmd.Flags().String("language", "", "Only pipes implemented in this language")
	cmd.Flags().String("license", "", "Only pipes under this license")
	cmd.Flags().Int("limit", 0, "The most hits to show (default 50)")
	cmd.Flags().Bool("deprecated", false, "Include deprecated pipes")
	return cmd
}
