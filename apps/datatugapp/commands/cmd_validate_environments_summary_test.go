package commands

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestValidateReportsAndRenderRepairsEnvironmentsSummaryDrift covers #659:
// validate fails on a project file whose environments summary has drifted
// from the environments folder, naming both lists and the repair, and render
// (a store of the project file) repairs it.
func TestValidateReportsAndRenderRepairsEnvironmentsSummaryDrift(t *testing.T) {
	dir := t.TempDir()
	initCmd := initCommand()
	initCmd.SetArgs([]string{"drift", dir})
	if err := initCmd.Execute(); err != nil {
		t.Fatalf("init project: %v", err)
	}
	if err := validateProject(dir); err != nil {
		t.Fatalf("a new project: %v", err)
	}
	// An environment added outside DataTug (e.g. by hand or by a merge).
	envDir := filepath.Join(dir, "environments", "qa")
	if err := os.MkdirAll(envDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(envDir, "qa.env.json"), []byte(`{"id":"qa","title":"QA","dbServers":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	err := validateProject(dir)
	if err == nil || !strings.Contains(err.Error(), "summary lists [], environments folder holds [qa (\"QA\")]") || !strings.Contains(err.Error(), "datatug render --dir "+dir) {
		t.Fatalf("drift not reported with both lists and the repair: %v", err)
	}
	// The repair the hint names, run as the command line runs it.
	render := renderCommandArgs()
	render.SetArgs([]string{"--dir", dir})
	if err = render.Execute(); err != nil {
		t.Fatalf("render: %v", err)
	}
	if err = validateProject(dir); err != nil {
		t.Fatalf("after render: %v", err)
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
