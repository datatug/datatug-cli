package main

import (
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
