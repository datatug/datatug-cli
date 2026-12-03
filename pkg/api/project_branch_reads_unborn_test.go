package api

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/datatug/datatug-cli/pkg/secureread"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/stretchr/testify/require"
)

// unbornGitProject is a served project in a Git repository whose branch main
// has no commit yet: `git init`, project files written, nothing committed.
func unbornGitProject(t *testing.T, projectID string) (string, func(args ...string)) {
	t.Helper()
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "git %v: %s", args, string(out))
	}
	git("init", "-q", "-b", "main")
	write := func(name, body string) {
		require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600))
	}
	write("datatug-project.json", `{"id":"`+projectID+`","title":"Unborn"}`)
	write("environments/dev/dev.env.json", `{"id":"dev","title":"Dev"}`)
	write("boards/sales.board.json", `{"id":"sales","title":"Sales","tags":["sales"]}`)
	configureBranchReadTest(t, projectID, dir)
	return dir, git
}

// Issue #658: environment state resolves an unborn branch, so branch reads of
// that branch serve the same working tree instead of INITIALIZATION_REQUIRED.
func TestBranchReadsAgreeWithEnvironmentStateOnUnbornBranch(t *testing.T) {
	const projectID = "unborn-branch-reads"
	unbornGitProject(t, projectID)
	ctx := context.Background()
	ref := dto.ProjectRef{StoreID: LocalStoreID, ProjectID: projectID}

	state, err := LocalEnvironmentState(ctx, dto.EnvironmentScope{StoreID: LocalStoreID, ProjectID: projectID})
	require.NoError(t, err)
	require.NotNil(t, state.Scope.ResolvedBranch)
	branch := *state.Scope.ResolvedBranch
	require.Equal(t, "main", branch)

	environments, err := LocalProjectEnvironments(ctx, ref, branch)
	require.NoError(t, err)
	require.Equal(t, []LocalEnvironmentBrief{{ID: "dev", Title: "Dev"}}, environments)
	boards, err := LocalProjectBoards(ctx, ref, branch)
	require.NoError(t, err)
	require.Len(t, boards, 1)
	require.Equal(t, "Sales", boards[0].Title)
	summary, err := LocalProjectSummary(ctx, ref, branch)
	require.NoError(t, err)
	require.Equal(t, "Unborn", summary.Title)

	// Only the checked-out branch is readable, born or not.
	_, err = LocalProjectEnvironments(ctx, ref, "other")
	require.ErrorIs(t, err, dto.ErrBranchHeadConflict)
}

// Reads that hand out a branch head for a later save, and the saves
// themselves, still need the first commit.
func TestItemTagsStillNeedInitialCommitOnUnbornBranch(t *testing.T) {
	const projectID = "unborn-item-tags"
	dir, _ := unbornGitProject(t, projectID)
	session, err := secureread.NewSession(secureread.SessionOptions{As: "admin", NoPolicies: true})
	require.NoError(t, err)
	ConfigureSecureSession(session, map[string]string{projectID: dir}, Capabilities{AllowWrites: true})
	selector := ItemTagsSelector{ProjectRef: dto.ProjectRef{StoreID: LocalStoreID, ProjectID: projectID}, Branch: "main", Kind: "board", ID: "sales"}

	_, err = LocalProjectItemTags(context.Background(), selector)
	require.ErrorIs(t, err, dto.ErrInitializationRequired)
	_, err = SaveLocalProjectItemTags(context.Background(), SaveItemTagsRequest{ItemTagsSelector: selector, Tags: []string{"updated"}, IfMatch: strings.Repeat("0", 64), ExpectedBranchHead: unbornBranchHead})
	require.ErrorIs(t, err, dto.ErrInitializationRequired)
	body, err := os.ReadFile(filepath.Join(dir, "boards", "sales.board.json"))
	require.NoError(t, err)
	require.Contains(t, string(body), `"tags":["sales"]`)
}

// The unborn marker fences the read: a first commit landing while the branch
// is read moves the head, and the read is refused rather than served.
func TestUnbornBranchReadRefusesFirstCommitDuringRead(t *testing.T) {
	const projectID = "unborn-first-commit"
	_, git := unbornGitProject(t, projectID)
	original := openQualifiedProjectReaderSeam
	t.Cleanup(func() { openQualifiedProjectReaderSeam = original })
	openQualifiedProjectReaderSeam = func(dir string) (*qualifiedProjectReader, error) {
		git("add", "-A")
		git("commit", "-q", "-m", "initial")
		return original(dir)
	}
	rows, err := LocalProjectEnvironments(context.Background(), dto.ProjectRef{StoreID: LocalStoreID, ProjectID: projectID}, "main")
	require.ErrorIs(t, err, dto.ErrBranchHeadConflict)
	require.Nil(t, rows)
}

// A Git state that cannot name the branch keeps the refusal it had.
func TestCurrentBranchReadStateKeepsUnnamedRefusal(t *testing.T) {
	original := localGitStateSeam
	t.Cleanup(func() { localGitStateSeam = original })
	localGitStateSeam = func(context.Context, string) (gitState, error) {
		return gitState{}, dto.ErrInitializationRequired
	}
	_, err := currentBranchReadState(context.Background(), t.TempDir())
	require.ErrorIs(t, err, dto.ErrInitializationRequired)
}
