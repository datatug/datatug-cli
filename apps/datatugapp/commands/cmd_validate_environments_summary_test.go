package commands

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/datatug/datatug-core/pkg/datatug"
)

// driftedProject is a new project to which an environment was added outside
// DataTug (by hand, or by a merge), so its summary has drifted.
func driftedProject(t *testing.T) string {
	t.Helper()
	return driftedProjectAt(t, t.TempDir())
}

// driftedProjectAt makes a drifted project in dir (made if missing): core
// binds a project's environment store to its path, so a fixture is made
// where it is used, not moved there.
func driftedProjectAt(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	initCmd := initCommand()
	initCmd.SetArgs([]string{"drift", dir})
	if err := initCmd.Execute(); err != nil {
		t.Fatalf("init project: %v", err)
	}
	if err := validateProject(dir); err != nil {
		t.Fatalf("a new project: %v", err)
	}
	envDir := filepath.Join(dir, "environments", "qa")
	if err := os.MkdirAll(envDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(envDir, "qa.env.json"), []byte(`{"id":"qa","title":"QA","dbServers":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestValidateFixRepairsEnvironmentsSummaryDrift covers #659 and #662:
// validate fails on a drifted environments summary, naming both lists and
// the repair, and `validate --fix` repairs it by changing only that member
// of the project file.
func TestValidateFixRepairsEnvironmentsSummaryDrift(t *testing.T) {
	dir := driftedProject(t)
	err := validateProject(dir)
	if err == nil || !strings.Contains(err.Error(), "summary lists [], environments folder holds [qa (\"QA\")]") || !strings.Contains(err.Error(), "datatug validate --fix --dir "+shellQuote(dir)) {
		t.Fatalf("drift not reported with both lists and the repair: %v", err)
	}
	projectFile := filepath.Join(dir, "datatug-project.json")
	before, err := os.ReadFile(projectFile)
	if err != nil {
		t.Fatal(err)
	}
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	// The repair the hint names, run as the command line runs it.
	for range 2 {
		validate := testCommandArgs()
		validate.SetArgs([]string{"--fix", "--dir", dir})
		if err = validate.Execute(); err != nil {
			t.Fatalf("validate --fix: %v", err)
		}
	}
	if strings.Count(logged.String(), "Rebuilt the environments summary") != 1 {
		t.Fatalf("a repair in sync rewrote the summary:\n%s", logged.String())
	}
	after, err := os.ReadFile(projectFile)
	if err != nil {
		t.Fatal(err)
	}
	want, _, err := datatug.SyncProjectFileJSONEnvironments(before, datatug.Environments{{ProjectItem: datatug.ProjectItem{ProjItemBrief: datatug.ProjItemBrief{ID: "qa", Title: "QA"}}}})
	if err != nil || string(after) != string(want) {
		t.Fatalf("the repair changed more than the summary:\nbefore %s\nafter %s", before, after)
	}
	if err = validateProject(dir); err != nil {
		t.Fatalf("after the repair: %v", err)
	}
}

// render stores the project file, so it rebuilds the summary too.
func TestRenderRebuildsEnvironmentsSummary(t *testing.T) {
	dir := driftedProject(t)
	render := renderCommandArgs()
	render.SetArgs([]string{"--dir", dir})
	if err := render.Execute(); err != nil {
		t.Fatalf("render: %v", err)
	}
	if err := validateProject(dir); err != nil {
		t.Fatalf("after render: %v", err)
	}
}

func TestValidateFixReportsARepairThatFails(t *testing.T) {
	dir := driftedProject(t)
	old := repairEnvironmentsSummary
	t.Cleanup(func() { repairEnvironmentsSummary = old })
	want := errors.New("cannot write the project file")
	repairEnvironmentsSummary = func(context.Context, string) (bool, error) { return false, want }
	if err := validateProjectWith(dir, true); !errors.Is(err, want) || !strings.Contains(err.Error(), "failed to rebuild the environments summary") {
		t.Fatalf("got %v", err)
	}
}

func TestValidateReportsEnvironmentsSummaryCheckFailure(t *testing.T) {
	dir := t.TempDir()
	initCmd := initCommand()
	initCmd.SetArgs([]string{"check-failure", dir})
	if err := initCmd.Execute(); err != nil {
		t.Fatalf("init project: %v", err)
	}
	old := validateEnvironmentsSummary
	t.Cleanup(func() { validateEnvironmentsSummary = old })
	want := errors.New("cannot read the environments folder")
	validateEnvironmentsSummary = func(context.Context, string) error { return want }
	if err := validateProject(dir); !errors.Is(err, want) || !strings.Contains(err.Error(), "failed to check the environments summary") {
		t.Fatalf("got %v", err)
	}
}

// repoWithProjects is a repository folder whose root .datatug.yaml lists the
// given project paths.
func repoWithProjects(t *testing.T, root string, projects ...string) {
	t.Helper()
	body := "projects:\n"
	for _, p := range projects {
		body += "  - " + p + "\n"
	}
	if err := os.WriteFile(filepath.Join(root, ".datatug.yaml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestValidateFixRefusesProjectsOutsideTheRepoRoot: in repo-root mode,
// `validate --fix` writes only projects whose real path is inside the
// folder it was given. A .datatug.yaml entry that leaves it (`../outproj`)
// or a link that points out of it is refused, and nothing is written.
func TestValidateFixRefusesProjectsOutsideTheRepoRoot(t *testing.T) {
	for _, name := range []string{"dot-dot entry", "link out of the root"} {
		t.Run(name, func(t *testing.T) {
			parent := t.TempDir()
			root := filepath.Join(parent, "repo")
			if err := os.Mkdir(root, 0o755); err != nil {
				t.Fatal(err)
			}
			outside := driftedProjectAt(t, filepath.Join(parent, "outproj"))
			entry := "../outproj"
			if name != "dot-dot entry" {
				entry = "p"
				if err := os.Symlink(outside, filepath.Join(root, "p")); err != nil {
					t.Fatal(err)
				}
			}
			repoWithProjects(t, root, entry)
			projectFile := filepath.Join(outside, "datatug-project.json")
			before, err := os.ReadFile(projectFile)
			if err != nil {
				t.Fatal(err)
			}
			validate := testCommandArgs()
			validate.SetArgs([]string{"--fix", "--dir", root})
			err = validate.Execute()
			if err == nil || !strings.Contains(err.Error(), "outside the repository folder") {
				t.Fatalf("expected the project outside the root to be refused, got: %v", err)
			}
			if after, _ := os.ReadFile(projectFile); string(after) != string(before) {
				t.Fatalf("validate --fix wrote a project outside the root:\n%s", after)
			}
		})
	}
}

// TestValidateFixRepairsProjectsInsideTheRepoRoot: an entry inside the root,
// written with a redundant `./` and `..`, is repaired.
func TestValidateFixRepairsProjectsInsideTheRepoRoot(t *testing.T) {
	root := t.TempDir()
	driftedProjectAt(t, filepath.Join(root, "proj"))
	repoWithProjects(t, root, "./other/../proj")
	validate := testCommandArgs()
	validate.SetArgs([]string{"--fix", "--dir", root})
	if err := validate.Execute(); err != nil {
		t.Fatalf("validate --fix of a project inside the root: %v", err)
	}
	if err := validateProject(filepath.Join(root, "proj")); err != nil {
		t.Fatalf("not repaired: %v", err)
	}
	// An entry that does not resolve is reported, not written.
	repoWithProjects(t, root, "missing")
	validate = testCommandArgs()
	validate.SetArgs([]string{"--fix", "--dir", root})
	if err := validate.Execute(); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("expected a missing project to be reported, got: %v", err)
	}
}

// TestValidateDriftErrorHasOneQuotedRepairHint: the drift error names one
// repair, the command line, with the folder quoted so it can be pasted even
// when the path has spaces or quotes.
func TestValidateDriftErrorHasOneQuotedRepairHint(t *testing.T) {
	parent := driftedProjectAt(t, filepath.Join(t.TempDir(), "my 'proj'"))
	err := validateProject(parent)
	if err == nil || !errors.Is(err, datatug.ErrEnvironmentsSummaryDrift) {
		t.Fatalf("expected drift: %v", err)
	}
	if strings.Contains(err.Error(), datatug.EnvironmentsSummaryRepairHint) {
		t.Fatalf("the error carries core's hint as well: %v", err)
	}
	quoted := `'` + strings.ReplaceAll(parent, `'`, `'\''`) + `'`
	if !strings.Contains(err.Error(), "datatug validate --fix --dir "+quoted) {
		t.Fatalf("the repair is not one pasteable command: %v", err)
	}
	if strings.Count(err.Error(), "datatug validate --fix") != 1 {
		t.Fatalf("more than one repair hint: %v", err)
	}
}
