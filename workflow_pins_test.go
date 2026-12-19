package main

import (
	"reflect"
	"regexp"
	"strings"
	"testing"
)

// Renovate updates uses: entries together. Use the package publisher as
// the reference for both other token consumers, without copying a digest
// into Go code that Renovate cannot update.
func appTokenPin(t *testing.T) string {
	t.Helper()
	for _, step := range readWorkflow(t, "publish-packages.yml").Jobs["homebrew"].Steps {
		if step.ID == "public-release-token" {
			if !pinnedAction(step.Uses, "actions/create-github-app-token") {
				t.Fatalf("invalid package publisher token action: %q", step.Uses)
			}
			return step.Uses
		}
	}
	t.Fatal("package publisher token step absent")
	return ""
}

var fullActionSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

func pinnedAction(uses, action string) bool {
	name, ref, ok := strings.Cut(uses, "@")
	return ok && name == action && fullActionSHA.MatchString(ref)
}

func TestPinnedAction(t *testing.T) {
	const action = "actions/checkout"
	for _, digit := range []string{"1", "f"} {
		if !pinnedAction(action+"@"+strings.Repeat(digit, 40), action) {
			t.Fatal("valid new pin rejected")
		}
	}
	for _, uses := range []string{
		"other/checkout@" + strings.Repeat("a", 40), action + "@main", action + "@v7",
		action + "@" + strings.Repeat("a", 39), action + "@" + strings.Repeat("a", 41),
		action + "@" + strings.Repeat("z", 40),
	} {
		if pinnedAction(uses, action) {
			t.Errorf("accepted invalid action %q", uses)
		}
	}
}

func TestRefreshRepairRunsOnlyTrustedCode(t *testing.T) {
	const file = "renovate-copilot-fix.yml"
	job := readWorkflow(t, file).Jobs["refresh-repair"]
	for _, guard := range []string{
		"github.event_name == 'workflow_run'",
		"github.event.workflow_run.head_repository.full_name == github.repository",
		"github.event.workflow_run.path == '.github/workflows/golangci.yml'",
	} {
		if !strings.Contains(job.If, guard) {
			t.Fatalf("missing refresh guard %s", guard)
		}
	}
	want := map[string]string{"contents": "read", "checks": "read", "pull-requests": "read"}
	if !reflect.DeepEqual(job.Permissions, want) || len(job.Steps) != 2 {
		t.Fatal("repair refresh must only check out trusted code and run it with read-only workflow permissions")
	}
	checkout, run := job.Steps[0], job.Steps[1]
	if !pinnedAction(checkout.Uses, "actions/checkout") || checkout.With["ref"] != "${{ github.sha }}" ||
		checkout.With["persist-credentials"] != "false" || checkout.With["sparse-checkout"] != "scripts" {
		t.Fatal("refresh must check out only default-branch scripts without saved credentials")
	}
	if run.Run != "python3 scripts/refresh_renovate.py" || run.Env["UPDATE_TOKEN"] != "${{ secrets.COPILOT_TRIGGER_TOKEN }}" {
		t.Fatal("only the trusted refresh script should receive the PR-write token")
	}
}
