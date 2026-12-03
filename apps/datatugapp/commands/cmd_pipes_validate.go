package commands

import (
	"fmt"

	"github.com/datatug/datatug-cli/pkg/pipelines"
	"github.com/spf13/cobra"
)

// pipesValidateCommand is `datatug pipes validate [id...]`.
func pipesValidateCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "validate [id...]", Short: "Validate project pipes: manifest, implementation and, for a composite, its graph",
		Long: "Validates the named pipes of the project's pipes/ folder, or all of them. Every problem\nis reported with its code, location and a hint; the exit code is 1 when a pipe is not valid.",
		RunE: func(cmd *cobra.Command, args []string) error {
			workspace, err := openPipelinesWorkspace(cmd)
			if err != nil {
				return err
			}
			if len(args) == 0 {
				library, err := workspace.Library(cmd.Context())
				if err != nil {
					return pipelinesFailure(cmd, err)
				}
				for _, pipe := range library.Project {
					args = append(args, pipe.ID)
				}
			}
			results := map[string]*pipelines.Validation{}
			failed := 0
			for _, id := range args {
				validation, err := workspace.ValidatePipe(cmd.Context(), id)
				if err != nil {
					return pipelinesFailure(cmd, err)
				}
				results[id] = validation
				if !pipelinesJSON(cmd) {
					writeValidation(cmd.ErrOrStderr(), "pipes/"+id, validation)
				}
				if !validation.OK {
					failed++
				}
			}
			if pipelinesJSON(cmd) {
				if err := writePipelinesJSON(cmd.OutOrStdout(), map[string]any{"ok": failed == 0, "pipes": results}); err != nil {
					return err
				}
			}
			if failed > 0 {
				return Reported(fmt.Sprintf("%d of %d pipes are not valid", failed, len(args)), exitCodePipelineFailed)
			}
			return nil
		}}
	addPipelinesFlags(cmd)
	return cmd
}
