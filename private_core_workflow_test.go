package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestPrivateCoreCredentialMatchesOnlyExactRepository(t *testing.T) {
	data, err := os.ReadFile(".github/actions/private-core/action.yml")
	if err != nil {
		t.Fatal(err)
	}
	var composite struct {
		Runs workflowJob `yaml:"runs"`
	}
	if err := yaml.Unmarshal(data, &composite); err != nil {
		t.Fatal(err)
	}
	steps := composite.Runs.Steps
	if len(steps) == 0 || steps[0].ID != "core" || steps[0].Uses != appTokenPin(t) {
		t.Fatal("private Core must mint its token with the same pinned action as the package publisher")
	}
	action := string(data)
	for _, value := range []string{"client-id: Iv23li26w131Kv6u3IdM", "owner: datatug", "repositories: datatug-core", "permission-contents: read"} {
		if !strings.Contains(action, value) {
			t.Fatalf("missing scoped App input %s", value)
		}
	}
	start := strings.Index(action, "      run: |\n")
	if start < 0 {
		t.Fatal("missing credential script")
	}
	script := strings.ReplaceAll(action[start+len("      run: |\n"):], "        ", "")
	temp := filepath.Join(t.TempDir(), "runner temp")
	if err := os.Mkdir(temp, 0700); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(temp, "home")
	if err := os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	gitConfig := filepath.Join(temp, "core-test.gitconfig")
	gitEnv := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "XDG_CONFIG_HOME=" + filepath.Join(home, "xdg"), "GIT_CONFIG_GLOBAL=" + gitConfig, "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0"}
	run := exec.Command("bash", "-c", script)
	// Neither setup nor lookup may inherit this checkout's credential helpers.
	run.Dir = temp
	run.Env = append(append([]string{}, gitEnv...), "RUNNER_TEMP="+temp, "GITHUB_JOB=test", "RUNNER_OS="+os.Getenv("RUNNER_OS"), "GITHUB_ENV="+filepath.Join(temp, "env"), "CORE_READ_TOKEN=TEST_READ_TOKEN")
	if out, err := run.CombinedOutput(); err != nil {
		t.Fatalf("credential setup failed: %v %s", err, out)
	}
	for _, repo := range []string{"datatug/datatug-core", "datatug/datatug-core.git", "datatug/datatug-core-tools", "other/datatug-core", "datatug/datatug"} {
		command := exec.Command("git", "credential", "fill")
		command.Dir = temp
		command.Env = gitEnv
		command.Stdin = strings.NewReader("protocol=https\nhost=github.com\npath=" + repo + "\n\n")
		out, err := command.CombinedOutput()
		exact := repo == "datatug/datatug-core" || repo == "datatug/datatug-core.git"
		if exact && (err != nil || !strings.Contains(string(out), "username=x-access-token") || !strings.Contains(string(out), "password=TEST_READ_TOKEN")) {
			t.Fatalf("exact Core credential lookup failed for %s: %v", repo, err)
		}
		if !exact && (err == nil || strings.Contains(string(out), "TEST_READ_TOKEN") || strings.Contains(string(out), "username=x-access-token")) {
			t.Fatalf("Core credential exposed to %s", repo)
		}
	}
}

func TestPrivateCoreAuthPrecedesEveryLocalGoJob(t *testing.T) {
	data, err := os.ReadFile(".github/workflows/golangci.yml")
	if err != nil {
		t.Fatal(err)
	}
	workflow := string(data)
	count := 0
	for _, file := range []string{"golangci.yml", "native-release.yml"} {
		for name, job := range readWorkflow(t, file).Jobs {
			setup, auth := -1, -1
			for i, step := range job.Steps {
				if setup < 0 && strings.HasPrefix(step.Uses, "actions/setup-go@") {
					setup = i
				}
				if auth < 0 && step.Uses == "./.github/actions/private-core" {
					auth = i
					if step.If != "" {
						t.Errorf("%s job %s authenticates private Core only if %q", file, name, step.If)
					}
				}
			}
			if setup < 0 {
				continue
			}
			count++
			if auth < 0 || auth > setup {
				t.Fatalf("%s job %s fetches dependencies before private Core authentication", file, name)
			}
		}
	}
	// Go CI's pure-go, hermetic-tests, journey-postgres, watch-firestore and
	// five journey jobs, plus the native build: a count far below that means
	// the test stopped seeing the jobs it guards.
	if count < 10 {
		t.Fatalf("expected at least ten independently authenticated Go jobs, got %d", count)
	}
	if !strings.Contains(workflow, "GOPRIVATE: github.com/datatug/datatug-core") {
		t.Fatal("private Core could reach public module proxy")
	}
	release, err := os.ReadFile(".github/workflows/release.yml")
	if err != nil {
		t.Fatal(err)
	}
	releaseJob := readWorkflow(t, "release.yml").Jobs["release"]
	gates, _ := releaseJob.With["require_workflow_success"].(string)
	for _, gate := range []string{"Go CI"} {
		found := false
		for _, configured := range strings.Split(gates, "\n") {
			if strings.TrimSpace(configured) == gate {
				found = true
			}
		}
		if !found {
			t.Fatalf("release must require exact-head %s workflow", gate)
		}
	}
	for _, required := range []string{"goprivate_github_app_repositories: datatug-core", "GOPRIVATE_GITHUB_APP_PRIVATE_KEY: ${{ secrets.SNEAT_RELEASER_PRIVATE_KEY }}", `bash scripts/publish-datatug-release.sh "$TAG" "datatug/datatug-cli" "datatug/datatug"`, "require_notarized_macos: true"} {
		if !strings.Contains(string(release), required) {
			t.Fatalf("release invariant missing: %s", required)
		}
	}
}
