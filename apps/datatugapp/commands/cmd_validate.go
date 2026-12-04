package commands

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"path/filepath"
	"strings"

	"github.com/datatug/datatug-cli/pkg/pipelines"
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
		projDir := filepath.Join(dirPath, projPath)
		if fix {
			// --fix writes: a repository's .datatug.yaml must not point it at
			// a project outside the repository, by `..` or through a link.
			if err = insideRoot(dirPath, projDir); err != nil {
				return fmt.Errorf("refusing to fix project #%d @ %s: %w", i+1, projPath, err)
			}
		}
		err = validateProjectWith(projDir, fix)
		if err != nil {
			return fmt.Errorf("failed to validate project #%d @ %s: %w", i+1, projPath, err)
		}
	}
	return nil
}

// insideRoot returns an error unless the real path of dir (links resolved)
// is the real path of root or inside it.
func insideRoot(root, dir string) error {
	realRoot, err := realPath(root)
	realDir, dirErr := realPath(dir)
	if err = errors.Join(err, dirErr); err != nil {
		return err
	}
	rel, err := filepath.Rel(realRoot, realDir)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("%s resolves to %s, outside the repository folder %s", dir, realDir, realRoot)
	}
	return nil
}

// realPath is the absolute path of p with every link resolved.
func realPath(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err == nil {
		abs, err = filepath.EvalSymlinks(abs)
	}
	return abs, err
}

// shellQuote quotes p for a POSIX shell, so a hint that names it can be
// pasted as it is.
func shellQuote(p string) string {
	return "'" + strings.ReplaceAll(p, "'", `'\''`) + "'"
}

// driftError is core's drift error with core's generic repair hint left
// out: the cli names its own command instead. errors.Is still sees core's
// error.
type driftError struct{ err error }

func (e driftError) Error() string {
	return strings.Replace(e.err.Error(), "; "+datatug.EnvironmentsSummaryRepairHint, "", 1)
}

func (e driftError) Unwrap() error { return e.err }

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
			return fmt.Errorf("DataTug project is not valid: %w; to rebuild the summary, changing only that member, run `datatug validate --fix --dir %s`", driftError{err}, shellQuote(v.ProjectDir))
		}
		return fmt.Errorf("failed to check the environments summary of [%s]: %w", v.ProjectDir, err)
	}

	// A draft pipeline is work in progress that was saved without validating: it is said, not passed over.
	for _, id := range pipelines.Drafts(v.ProjectDir) {
		log.Printf("WARNING: pipelines/%s is a draft: it does not run until it is saved again and validates (datatug pipeline validate %s)", id, id)
	}

	log.Println("DataTug project is valid.")

	return err
}
