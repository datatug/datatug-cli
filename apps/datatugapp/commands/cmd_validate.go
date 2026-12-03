package commands

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"path/filepath"

	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/storage/filestore"
	"github.com/spf13/cobra"
)

func testCommandArgs() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "validate",
		Short: "Runs validation scripts",
		Long:  "The `test` consoleCommand executes validation scripts.",
		RunE:  validateAction,
	}
	cmd.Flags().StringP("dir", "d", "", "")
	cmd.Flags().Bool("fix", false, "First rebuild the environments summary of datatug-project.json from the environments folder, changing only that member")
	return cmd
}

func validateAction(cmd *cobra.Command, _ []string) (err error) {
	dirPath, _ := cmd.Flags().GetString("dir")
	fix, _ := cmd.Flags().GetBool("fix")
	log.Println("Project path:", dirPath)

	var repoRootFile *datatug.RepoRootFile

	repoRootFile, err = filestore.LoadRootDatatugFile(dirPath)
	if err != nil {
		// filestore.LoadRootDatatugFile wraps the underlying os error with
		// fmt.Errorf("...: %w", ...); os.IsNotExist predates errors.Is and
		// does not see through that wrapping, so it never recognizes a
		// missing root .datatug.yaml here - use errors.Is against
		// fs.ErrNotExist instead, which does unwrap.
		if !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("failed to load root repo file: %w", err)
		}
		return validateProjectWith(dirPath, fix)
	}

	for i, projPath := range repoRootFile.Projects {
		err = validateProjectWith(filepath.Join(dirPath, projPath), fix)
		if err != nil {
			return fmt.Errorf("failed to validate project #%d @ %s: %w", i+1, projPath, err)
		}
	}
	return nil
}

// validateProjectStore resolves the project store of an initialised command.
// It is a seam so tests can drive the nil-store guard, which a real store
// never trips. Always the store's own GetProjectStore in production.
var validateProjectStore = func(v *projectBaseCommand) datatug.ProjectStore {
	return v.store.GetProjectStore(v.projectID)
}

// validateEnvironmentsSummary is a seam over the drift check of the project
// file's environments summary, so tests can drive a failure to run it.
var validateEnvironmentsSummary = filestore.CheckProjectEnvironmentsSummary

// repairEnvironmentsSummary is the seam over `validate --fix`'s repair.
var repairEnvironmentsSummary = filestore.RepairProjectEnvironmentsSummary

func validateProject(projDir string) error {
	return validateProjectWith(projDir, false)
}

// validateProjectWith validates the project at projDir. With fix it first
// rebuilds the project file's environments summary from the environments
// folder (#659), changing only that member's bytes in the file's layout
// (#662), so the repair is a one-member diff.
func validateProjectWith(projDir string, fix bool) (err error) {
	var v projectBaseCommand
	v.ProjectDir = projDir
	if err = v.initProjectCommand(projectCommandOptions{projNameOrDirRequired: true}); err != nil {
		return err
	}

	log.Printf("Project: ID=%s, path=%s", v.projectID, v.ProjectDir)

	store := validateProjectStore(&v)

	if store == nil {
		return fmt.Errorf("project store is nil for project ID=%s", v.projectID)
	}

	ctx := context.Background()

	var project *datatug.Project

	log.Println("Loading DataTug project...")
	if project, err = store.LoadProject(ctx); err != nil {
		return fmt.Errorf("failed to load project from [%s]: %w", v.ProjectDir, err)
	}

	log.Println("Validating loaded project...")
	if err = project.Validate(); err != nil {
		return fmt.Errorf("DataTug project is not valid: %w", err)
	}

	// The project file's environments summary is what a project summary
	// lists (#659); it must match the environments folder. A project made
	// before #659 has none: `datatug validate --fix` writes it.
	if fix {
		changed, err := repairEnvironmentsSummary(ctx, v.ProjectDir)
		if err != nil {
			return fmt.Errorf("failed to rebuild the environments summary of [%s]: %w", v.ProjectDir, err)
		}
		if changed {
			log.Printf("Rebuilt the environments summary of %s.", v.ProjectDir)
		}
	}
	if err = validateEnvironmentsSummary(ctx, v.ProjectDir); err != nil {
		if errors.Is(err, datatug.ErrEnvironmentsSummaryDrift) {
			return fmt.Errorf("DataTug project is not valid: %w (`datatug validate --fix --dir %s` rebuilds it, changing only that member)", err, v.ProjectDir)
		}
		return fmt.Errorf("failed to check the environments summary of [%s]: %w", v.ProjectDir, err)
	}

	log.Println("DataTug project is valid.")

	return err
}
