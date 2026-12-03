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
	dir := t.TempDir()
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
	if err == nil || !strings.Contains(err.Error(), "summary lists [], environments folder holds [qa (\"QA\")]") || !strings.Contains(err.Error(), "datatug validate --fix --dir "+dir) {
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
