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
	return cmd
}

func validateAction(cmd *cobra.Command, _ []string) (err error) {
	dirPath, _ := cmd.Flags().GetString("dir")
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
		return validateProject(dirPath)
	}

	for i, projPath := range repoRootFile.Projects {
		err = validateProject(filepath.Join(dirPath, projPath))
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

func validateProject(projDir string) (err error) {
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
	// lists (#659); it should match the environments folder. It is derived
	// data that the next store of the project file rebuilds, and projects
	// made before #659 have none, so drift is reported as a warning rather
	// than failing validation (and every CI that runs it) on upgrade.
	if err = validateEnvironmentsSummary(ctx, v.ProjectDir); err != nil {
		if !errors.Is(err, datatug.ErrEnvironmentsSummaryDrift) {
			return fmt.Errorf("failed to check the environments summary of [%s]: %w", v.ProjectDir, err)
		}
		log.Printf("WARNING: %v (`datatug render --dir %s` stores it again)", err, v.ProjectDir)
		err = nil
	}

	log.Println("DataTug project is valid.")

	return err
}
