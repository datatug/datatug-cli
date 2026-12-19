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
	wf := readWorkflow(t, file)
	fix := map[string]string{"actions": "read", "contents": "read", "issues": "write", "pull-requests": "read"}
	if !reflect.DeepEqual(wf.Jobs["request-fix"].Permissions, fix) {
		t.Fatal("only request-fix needs issue write access")
	}
	job := wf.Jobs["refresh-repair"]
	for _, guard := range []string{
		"github.event_name == 'workflow_run'",
		"github.event.workflow_run.conclusion == 'success'",
		"github.event.workflow_run.head_repository.full_name == github.repository",
		"github.event.workflow_run.path == '.github/workflows/golangci.yml'",
		"github.event.workflow_run.path == '.github/workflows/go-github-major-migration.lock.yml'",
		"github.event.workflow_run.event == 'pull_request'",
		"startsWith(github.event.workflow_run.head_branch, 'renovate/')",
		"github.event.workflow_run.event == 'push'",
		"github.event.workflow_run.head_branch == github.event.repository.default_branch",
	} {
		if !strings.Contains(job.If, guard) {
			t.Fatalf("missing refresh guard %s", guard)
		}
	}
	want := map[string]string{"contents": "read", "checks": "read", "pull-requests": "read"}
	if !reflect.DeepEqual(job.Permissions, want) || len(job.Steps) != 1 {
		t.Fatal("repair refresh must run a single trusted action with read-only workflow permissions")
	}
	step := job.Steps[0]
	if !pinnedAction(step.Uses, "sneat-co/cicd/actions/renovate-copilot-refresh") ||
		step.With["copilot-trigger-token"] != "${{ secrets.COPILOT_TRIGGER_TOKEN }}" ||
		step.With["required-check"] != "ci-ok" {
		t.Fatal("only the pinned shared action may update a repaired PR after ci-ok")
	}
}
