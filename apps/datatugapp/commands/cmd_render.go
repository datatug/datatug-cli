package commands

import (
	"context"
	"fmt"
	"log"
	"os"

	"github.com/datatug/datatug-core/pkg/storage"
	"github.com/datatug/datatug-core/pkg/storage/filestore"
	"github.com/spf13/cobra"
)

// renderInitProject is a seam over the project initialisation of
// renderCommandAction (see datasetInitProject). Always the real
// initProjectCommand in production.
var renderInitProject = func(v *renderCommand) error {
	return v.initProjectCommand(projectCommandOptions{projNameOrDirRequired: true})
}

func renderCommandAction(cmd *cobra.Command, _ []string) error {
	v := &renderCommand{}
	if cmd != nil {
		// The project is given as its spec says (`--dir <path>` or
		// `--project <id>`); with neither the command used to have no way to
		// name one, and it always failed.
		v.ProjectDir, _ = cmd.Flags().GetString("dir")
		v.ProjectName, _ = cmd.Flags().GetString("project")
	}
	if err := renderInitProject(v); err != nil {
		return err
	}
	if v.projectID != "" {
		_, _ = fmt.Printf("Rendering project: %v...", v.projectID)
	} else {
		_, _ = fmt.Printf("Rendering project: %v...", v.ProjectDir)
	}
	log.Println("Initiating project...")
	if _, err := os.Stat(v.ProjectDir); os.IsNotExist(err) {
		return fmt.Errorf("ProjectDir=[%v] not found: %w", v.ProjectDir, err)
	}

	store, _ := filestore.NewSingleProjectStore(v.ProjectDir, storage.SingleProjectID)
	projectStore := store.GetProjectStore(storage.SingleProjectID)
	datatugProject, err := projectStore.LoadProject(context.Background())
	if err != nil {
		return fmt.Errorf("failed to load project by ID=%v: %w", v.projectID, err)
	}

	log.Println("Saving project", datatugProject.ID, "...")
	if err = projectStore.SaveProject(context.Background(), datatugProject); err != nil {
		err = fmt.Errorf("failed to save datatug project: %w", err)
		return err
	}

	return err
}

func renderCommandArgs() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "render",
		Short: "Renders readme.md files",
		Long:  "Updates readme.md files and the environments summary of the project file - this is useful for updating them without scan",
		RunE:  renderCommandAction,
	}
	cmd.Flags().StringP("dir", "d", "", "Project directory")
	cmd.Flags().StringP("project", "p", "", "Registered project id/name")
	return cmd
}

// scanDbCommand defines parameters for scan consoleCommand
type renderCommand struct {
	projectBaseCommand
}
