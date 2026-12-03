package server

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/datatug/datatug-cli/pkg/agentaccess"
	"github.com/datatug/datatug-cli/pkg/api"
	"github.com/datatug/datatug-cli/pkg/secureread"
)

// Issue #658: in a Git repository with no commit yet, environment state resolves the checked-out
// (unborn) branch, and the app then lists environments on that branch. Both reads must agree: the
// branch read serves the same working tree the state read did instead of a 409
// INITIALIZATION_REQUIRED.
func TestServeHTTP_EnvironmentsOnUnbornBranch(t *testing.T) {
	root := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(root, "datatug-project.json"), []byte(`{"id":"p","environmentOrder":["prod"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"dev", "prod"} {
		dir := filepath.Join(root, "environments", id)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, id+".env.json"), []byte(`{"id":"`+id+`","title":"`+strings.ToUpper(id)+`"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	secret, err := agentaccess.NewSecret()
	if err != nil {
		t.Fatal(err)
	}
	session, err := secureread.NewSession(secureread.SessionOptions{As: "admin", NoPolicies: true})
	if err != nil {
		t.Fatal(err)
	}
	base := startServeHTTPWithSessionAndCapabilities(t, map[string]string{"p": root}, session, api.Capabilities{Access: agentaccess.New(secret)})
	token := agentaccess.SessionToken(secret)
	get := func(path string) (int, []byte) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, base+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Origin", "https://datatug.app")
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := testHTTPClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode, body
	}

	status, body := get("/datatug/environments/state?storage=local&project=p")
	if status != http.StatusOK {
		t.Fatalf("state: status = %d, body %s", status, body)
	}
	var state struct {
		Scope struct {
			ResolvedBranch *string `json:"resolvedBranch"`
		} `json:"scope"`
	}
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatal(err)
	}
	if state.Scope.ResolvedBranch == nil || *state.Scope.ResolvedBranch != "main" {
		t.Fatalf("state resolvedBranch = %s", body)
	}

	listed := func() []string {
		t.Helper()
		status, body := get("/datatug/environments/all_environments?storage=local&project=p&branch=" + *state.Scope.ResolvedBranch)
		if status != http.StatusOK {
			t.Fatalf("all_environments on the resolved branch: status = %d, body %s", status, body)
		}
		var briefs []struct {
			ID    string `json:"id"`
			Title string `json:"title"`
		}
		if err := json.Unmarshal(body, &briefs); err != nil {
			t.Fatal(err)
		}
		ids := make([]string, len(briefs))
		for i, brief := range briefs {
			ids[i] = brief.ID + "=" + brief.Title
		}
		return ids
	}
	if got := strings.Join(listed(), ","); got != "prod=PROD,dev=DEV" {
		t.Errorf("unborn branch environments = %s", got)
	}

	// A branch that is not checked out is still refused, born or not.
	if status, body := get("/datatug/environments/all_environments?storage=local&project=p&branch=other"); status != http.StatusConflict || !strings.Contains(string(body), `"BRANCH_HEAD_CONFLICT"`) {
		t.Errorf("other branch: status = %d, body %s", status, body)
	}

	// The first commit keeps the same answer.
	git("add", "-A")
	git("commit", "-q", "-m", "initial")
	if got := strings.Join(listed(), ","); got != "prod=PROD,dev=DEV" {
		t.Errorf("committed branch environments = %s", got)
	}
}
