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
)

// TestValidateReportsAndRenderRepairsEnvironmentsSummaryDrift covers #659:
// validate warns about a project file whose environments summary has drifted
// from the environments folder (without failing), and render (a store of the
// project file) repairs it.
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
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	err := validateProject(dir)
	if err != nil {
		t.Fatalf("drift failed validation: %v", err)
	}
	if out := logged.String(); !strings.Contains(out, "WARNING: project file environments summary does not match the environments folder") || !strings.Contains(out, "datatug render --dir "+dir) {
		t.Fatalf("drift not reported with a hint: %s", out)
	}
	logged.Reset()
	old := renderInitProject
	t.Cleanup(func() { renderInitProject = old })
	renderInitProject = func(v *renderCommand) error {
		v.ProjectDir = dir
		return nil
	}
	if err = renderCommandAction(nil, nil); err != nil {
		t.Fatalf("render: %v", err)
	}
	if err = validateProject(dir); err != nil {
		t.Fatalf("after render: %v", err)
	}
	if strings.Contains(logged.String(), "WARNING") {
		t.Fatalf("drift reported after render: %s", logged.String())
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
