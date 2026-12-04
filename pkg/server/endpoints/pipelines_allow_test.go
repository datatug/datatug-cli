package endpoints

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/datatug/datatug-cli/pkg/pipeallow"
	"github.com/datatug/datatug-cli/pkg/pipelines"
	"github.com/julienschmidt/httprouter"
	"github.com/openflange/openflange-go/resolve"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const serverPassManifest = `---
spec: openflange.org/pipe/v0.1
id: pass
version: 0.1.0
title: Pass
description: Copies its input with the program cat.
license: Apache-2.0
inputs:
  in: {description: Anything.}
outputs:
  out: {description: The same.}
implementation:
  type: executable
  command: [cat]
---
# Pass

Implements the [OpenFlange](https://openflange.org/) specification.
`

const serverPassPipeline = "spec: openflange.org/pipeline/v0.1\nnodes:\n  copy:\n    pipe: ./pipes/pass\n    inputs: {in: {from: inputs.text}}\noutputs:\n  text: {from: copy.outputs.out}\n"

// The operator of the server decides which pipes run with permissions: a
// request never does, and a project scope applies to its project only.
func TestPipelinesAPI_OnlyAllowedPipesRunWithPermissions(t *testing.T) {
	if _, err := osexec.LookPath("cat"); err != nil {
		t.Skip("the fixture pipe runs the program cat")
	}
	api := newPipelinesAPI(t, Capabilities{AllowWrites: true})
	require.NoError(t, os.MkdirAll(filepath.Join(api.dir, "pipes", "pass"), 0o755))
	mustWriteFile(t, filepath.Join(api.dir, "pipes", "pass", "OPENFLANGE.md"), serverPassManifest)
	serve := func(config pipeallow.Config) {
		api.router = httprouter.New()
		registerRoutes("", api.router, nil, false, Capabilities{AllowWrites: true, AllowPipes: config})
	}
	entries := func(value, source string) []pipeallow.Entry {
		parsed, err := pipeallow.Parse(value, source)
		require.NoError(t, err)
		return parsed
	}
	pipe := func() pipelines.PipeContract {
		return into[pipelines.PipeContract](t, api.call(http.MethodGet, "/pipes/contract?ref="+url.QueryEscape("./pipes/pass"), nil), http.StatusOK)
	}
	input := map[string]any{"inputs": map[string]any{"text": []any{"abc"}}}

	// Nothing allowed (the default): saved, since a save asks only whether the
	// pipeline is well-formed, and not run.
	api.save("pass", serverPassPipeline)
	library := into[pipelines.Library](t, api.call(http.MethodGet, "/pipes", nil), http.StatusOK)
	assert.True(t, library.AllowPipesEnforced)
	assert.Empty(t, library.AllowPipes)
	for _, listed := range library.Project {
		assert.Equal(t, listed.ID != "pass", listed.Runnable, listed.ID)
	}
	contract := pipe()
	assert.Equal(t, "executable", contract.Runtime)
	assert.False(t, contract.Runnable)
	assert.Contains(t, contract.NotRunnable, "needs subprocess")
	assert.Equal(t, "--allow-pipes=executable:pipes/pass", contract.AllowWith)
	validation := into[pipelines.Validation](t, api.call(http.MethodPost, "/pipelines/pass/validate", nil), http.StatusOK)
	require.False(t, validation.OK)
	assert.Equal(t, "E_PERMISSION", validation.Errors[0].Code)
	assert.Equal(t, "copy", validation.Errors[0].Node)
	denied := refused(t, api.call(http.MethodPost, "/pipelines/pass/runs", api.runBody(input)), http.StatusForbidden, "ACCESS_DENIED")
	details := string(denied.Details.(json.RawMessage))
	assert.Contains(t, details, "does not run on this host")
	assert.Contains(t, details, "--allow-pipes=executable:pipes/pass")
	assert.Empty(t, into[pipelineRunsResponse](t, api.call(http.MethodGet, "/pipelines/pass/runs", nil), http.StatusOK).Runs, "nothing was started")
	withGrants := map[string]any{"inputs": input["inputs"], "grants": []string{"subprocess"}}
	refused(t, api.call(http.MethodPost, "/pipelines/pass/runs", api.runBody(withGrants)), http.StatusForbidden, "ACCESS_DENIED")

	// A scope of another folder, or of this folder under another id, does not apply.
	serve(pipeallow.Config{Projects: []pipeallow.ProjectScope{
		{Path: t.TempDir(), Entries: entries("executable", "settings:3")},
		{Path: api.dir, ID: "another-project", Entries: entries("executable", "settings:5")},
	}})
	assert.False(t, pipe().Runnable)
	refused(t, api.call(http.MethodPost, "/pipelines/pass/runs", api.runBody(input)), http.StatusForbidden, "ACCESS_DENIED")

	// Allowed for this project, or for all: it runs, with what it declares.
	for _, config := range []pipeallow.Config{
		{Projects: []pipeallow.ProjectScope{{Path: api.dir, ID: api.project, Entries: entries("executable:pipes/pass", "settings:3")}}},
		{All: entries("python,executable", "--allow-pipes")},
	} {
		serve(config)
		inForce := into[pipelines.Library](t, api.call(http.MethodGet, "/pipes", nil), http.StatusOK).AllowPipes
		require.NotEmpty(t, inForce)
		if config.Projects != nil {
			assert.Equal(t, []pipelines.AllowedPipes{{Entry: "executable:pipes/pass", Source: "settings:3", Scope: "project"}}, inForce)
		}
		contract = pipe()
		assert.True(t, contract.Runnable)
		assert.Empty(t, contract.NotRunnable+contract.AllowWith)
		status := api.run("pass", input)
		require.Equal(t, pipelines.StateCompleted, status.State, "%+v", status.Error)
		preview := into[pipelines.Preview](t, api.call(http.MethodGet, "/pipelines/pass/runs/"+status.RunID+"/preview?port=text", nil), http.StatusOK)
		require.Len(t, preview.Items, 1)
		assert.Equal(t, `"abc"`, string(preview.Items[0]))
		// Still nothing a request can add.
		refused(t, api.call(http.MethodPost, "/pipelines/pass/runs", api.runBody(withGrants)), http.StatusForbidden, "ACCESS_DENIED")
	}
	library = into[pipelines.Library](t, api.call(http.MethodGet, "/pipes", nil), http.StatusOK)
	assert.Equal(t, []pipelines.AllowedPipes{{Entry: "python", Source: "--allow-pipes", Scope: "all"}, {Entry: "executable", Source: "--allow-pipes", Scope: "all"}}, library.AllowPipes)
}

func gitFixture(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := osexec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "init.defaultBranch=main", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	return strings.TrimSpace(string(out))
}

// A registry pipe is imported over HTTP from a registry on this machine: no
// network. The pipe is copied into pipes/, pinned in the lockfile, and usable.
func TestPipelinesAPI_ImportFromALocalRegistry(t *testing.T) {
	if _, err := osexec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	api := newPipelinesAPI(t, Capabilities{AllowWrites: true})
	repo := filepath.Join(t.TempDir(), "repo")
	require.NoError(t, os.MkdirAll(repo, 0o755))
	require.NoError(t, os.CopyFS(repo, os.DirFS(filepath.Join("..", "..", "pipelines", "testdata", "email"))))
	gitFixture(t, repo, "init", "--quiet")
	gitFixture(t, repo, "add", ".")
	gitFixture(t, repo, "commit", "--quiet", "-m", "fixture")
	commit := gitFixture(t, repo, "rev-parse", "HEAD")
	manifest, err := os.ReadFile(filepath.Join(repo, "pipes", "mask-email", "OPENFLANGE.md"))
	require.NoError(t, err)
	index := filepath.Join(t.TempDir(), "index.json")
	mustWriteFile(t, index, fmt.Sprintf(`{"spec":"openflange.org/registry/v0.1","generatedAt":"2026-12-03T12:00:00Z","pipes":[
{"id":"acme/mask-email","spec":"openflange.org/registry/v0.1","publisher":"acme","name":"mask-email","title":"Mask","description":"Masks e-mail addresses",
 "license":"Apache-2.0","keywords":["email"],"languages":["starlark"],"runtimes":[],"mediaTypes":[],"deprecated":false,
 "distribution":{"type":"git","url":%q,"path":"pipes/mask-email"},"latest":"0.1.0",
 "versions":[{"version":"0.1.0","manifest":"https://example.invalid/OPENFLANGE.md","revision":%q,"integrity":%q}]}]}`,
		"file://"+filepath.ToSlash(repo), commit, resolve.BytesIntegrity(manifest)))
	restore(t, &pipelineRegistry, index)

	// A file:// repository is not a source a server imports from ...
	refusedImport := api.call(http.MethodPost, "/pipes/import", map[string]any{"reference": "acme/mask-email", "as": "masker"})
	assert.NotEqual(t, http.StatusOK, refusedImport.Code, refusedImport.Body.String())
	assert.NoDirExists(t, filepath.Join(api.dir, "pipes", "masker"))
	// ... except the fixture registry of this test.
	restore(t, &pipelineLocalGit, true)
	refused(t, api.call(http.MethodPost, "/pipes/import", map[string]any{"reference": "acme/mask-email"}), http.StatusBadRequest, "INVALID_REQUEST")
	imported := into[pipelines.ImportResult](t, api.call(http.MethodPost, "/pipes/import", map[string]any{"reference": "acme/mask-email@^0.1.0", "as": "masker"}), http.StatusOK)
	assert.Equal(t, "openflange.lock.yaml", imported.Lockfile)
	assert.Equal(t, "../../pipes/masker", imported.Pipe.Ref)
	assert.Equal(t, pipelines.PipeSourceProject, imported.Pipe.Source)
	assert.ElementsMatch(t, []string{"OPENFLANGE.md", "mask.star"}, imported.Pipe.Files)
	require.NotNil(t, imported.Pipe.Imported)
	assert.Equal(t, "acme/mask-email", imported.Pipe.Imported.Reference)
	assert.Equal(t, commit, imported.Pipe.Imported.Revision)
	assert.True(t, strings.HasPrefix(imported.Pipe.Imported.Integrity, "sha256-"))
	assert.False(t, imported.Pipe.Imported.Modified)
	assert.True(t, strings.HasPrefix(imported.Pipe.Imported.Resolved, "git:file://"), imported.Pipe.Imported.Resolved)
	assert.FileExists(t, filepath.Join(api.dir, "pipes", "masker", "mask.star"))
	lock, err := os.ReadFile(filepath.Join(api.dir, "openflange.lock.yaml"))
	require.NoError(t, err)
	assert.Contains(t, string(lock), `"x-datatug-imported": "pipes/masker"`)

	// The imported pipe is in the library and runs in a pipeline.
	library := into[pipelines.Library](t, api.call(http.MethodGet, "/pipes", nil), http.StatusOK)
	ids := []string{}
	for _, pipe := range library.Project {
		ids = append(ids, pipe.Ref)
	}
	assert.Contains(t, ids, "../../pipes/masker")
	api.save("masked", "spec: openflange.org/pipeline/v0.1\nnodes:\n  mask:\n    pipe: ./pipes/masker\n    inputs: {email: {from: inputs.emails}}\noutputs:\n  masked: {from: mask.outputs.email}\n")
	status := api.run("masked", map[string]any{"inputs": map[string]any{"emails": []any{"alice@example.com"}}})
	require.Equal(t, pipelines.StateCompleted, status.State, "%+v", status.Error)
	assert.EqualValues(t, 1, status.Outputs["masked"].Records)
	// A second import of the same id is refused unless it replaces.
	refused(t, api.call(http.MethodPost, "/pipes/import", map[string]any{"reference": "acme/mask-email", "as": "masker"}), http.StatusBadRequest, "INVALID_REQUEST")
	into[pipelines.ImportResult](t, api.call(http.MethodPost, "/pipes/import", map[string]any{"reference": "acme/mask-email", "as": "masker", "replace": true}), http.StatusOK)
}
