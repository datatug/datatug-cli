package commands

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/datatug/datatug-cli/pkg/pipedatasets"
	"github.com/datatug/datatug-cli/pkg/pipelines"
	"github.com/datatug/datatug-cli/pkg/secureread"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/openflange/openflange-go/errs"
	"github.com/openflange/openflange-go/resolve"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The small renderers and error mappers of the pipeline commands.
func TestPipelinesCLIHelpers(t *testing.T) {
	assert.ErrorIs(t, pipelineQueryError(context.Canceled), context.Canceled, "a stopped run is not a failure of the query")
	assert.Equal(t, errs.Permission, errs.CodeOf(pipelineQueryError(Exit("denied", exitCodeAccessDenied))))
	assert.Equal(t, errs.Param, errs.CodeOf(pipelineQueryError(Exit("bad flag", exitCodeUsage))))
	assert.Equal(t, errs.Runtime, errs.CodeOf(pipelineQueryError(errors.New("the database is gone"))))

	assert.Equal(t, "E_REF: no such port (node mask, port txt)", problemLine(pipelines.Problem{Code: "E_REF", Message: "no such port", Node: "mask", Port: "txt"}))
	var out bytes.Buffer
	writeValidation(&out, "pipelines/x", &pipelines.Validation{OK: true, Warnings: []pipelines.Problem{{Code: "W_SCHEMA", Message: "maybe"}}})
	assert.Equal(t, "W_SCHEMA: maybe\npipelines/x: valid, 1 warning\n", out.String())

	cmd := &cobra.Command{}
	coded := Exit("already said", exitCodeUsage)
	assert.Same(t, coded, pipelinesFailure(cmd, coded))
	var exit *exitError
	require.ErrorAs(t, pipelinesFailure(cmd, errs.New(errs.Permission, "the pipe is not allowed")), &exit)
	assert.Equal(t, exitCodeAccessDenied, exit.code)
	require.ErrorAs(t, pipelinesFailure(cmd, errors.New("plain")), &exit)
	assert.Equal(t, exitCodePipelineFailed, exit.code)
	assert.Equal(t, "E_RUNTIME: plain", exit.Error())

	// A command that was not started by Execute has no context: a run still gets one.
	err := runPipelineCommand(&cobra.Command{}, func(ctx context.Context) (*pipelines.Run, error) {
		require.NotNil(t, ctx)
		return nil, errs.New(errs.Param, "no such parameter")
	})
	require.ErrorAs(t, err, &exit)
	assert.Equal(t, exitCodeUsage, exit.code)

	_, keyless := emitQueryResult(&preparedSavedQuery{}, secureread.Result{AnonymousRecordset: &apicontract.Recordset{}}, &bytes.Buffer{},
		func([]string, []map[string]any) error { t.Fatal("a keyless result emits nothing"); return nil })
	assert.Equal(t, errs.Unsupported, errs.CodeOf(keyless))
}

// The query runner of the command line: the environment of a node, inline
// SQL that fails when it runs, and a saved query that does not exist.
func TestCLIQueryRunnerFailures(t *testing.T) {
	pipelinesProject(t, nil)
	projectDir, _, projStore, err := resolveQueryProjectRef("datatug-demo")
	require.NoError(t, err)
	runner := &cliQueryRunner{projectDir: projectDir, projStore: projStore, base: queryOptions{project: "datatug-demo", quiet: true, format: "json"}}
	emit := func([]string, []map[string]any) error { return nil }

	_, err = runner.RunQuery(context.Background(), pipelines.QueryRequest{Node: "q", QueryID: "customers", Environment: "no-such-environment", Limit: 2}, emit)
	assert.Equal(t, errs.Runtime, errs.CodeOf(err))
	assert.Contains(t, err.Error(), `load environment "no-such-environment"`)
	_, err = runner.RunQuery(context.Background(), pipelines.QueryRequest{Node: "q", QueryID: "no-such-query", Limit: 2}, emit)
	assert.Equal(t, errs.Param, errs.CodeOf(err), "a usage error of the query path is a parameter error of the node")
	assert.Contains(t, err.Error(), `query not found: "no-such-query"`)
	_, err = runner.RunQuery(context.Background(), pipelines.QueryRequest{Node: "q", SQL: "SELECT no_such_column FROM no_such_table", Database: "chinook", Limit: 2}, emit)
	assert.Equal(t, errs.Runtime, errs.CodeOf(err), "SQL that the database refuses")
	assert.Contains(t, err.Error(), "no such table: no_such_table")
}

// A session that cannot be resolved reads no dataset rows; a project whose
// lockfile cannot be read is not opened; a build without cgo keeps no datasets.
func TestPipelinesWorkspaceOfTheCommandLine(t *testing.T) {
	dir := pipelinesProject(t, map[string]string{"emails": cliEmailPipeline})
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "policies"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "policies", "broken.yaml"), []byte("not: [a, policy"), 0o600))
	assert.Equal(t, pipelines.Access{}, pipelinesAccess(dir, queryOptions{}))
	require.NoError(t, os.RemoveAll(filepath.Join(dir, "policies")))

	restoreVar(t, &pipelineDatasetsAvailable)
	pipelineDatasetsAvailable = func() bool { return false }
	stdout, stderr, code := pipelinesCLI(t, "pipe", "show", "builtin:datatug/dataset")
	require.Equal(t, 0, code, stderr)
	assert.Contains(t, stdout, "cannot run here: "+pipedatasets.ErrRequiresCGO.Error())

	require.NoError(t, os.WriteFile(filepath.Join(dir, "openflange.lock.yaml"), []byte("dependencies: [not, a, map\n"), 0o600))
	_, stderr, code = pipelinesCLI(t, "pipeline", "list")
	assert.Equal(t, exitCodeUsage, code)
	assert.NotEmpty(t, stderr)
}

// A store that cannot be listed fails the commands that list it, and a
// draft is listed as one; `datatug validate` says which pipelines are drafts.
func TestPipelinesCommandsReportStoreFailuresAndDrafts(t *testing.T) {
	dir := pipelinesProject(t, map[string]string{"emails": cliEmailPipeline, "wip": "spec: openflange.org/pipeline/v0.1\nnodes:\n  m:\n    pipe: ./pipes/mask-email\n"})
	require.NoError(t, os.WriteFile(filepath.Join(dir, "pipelines", "wip", "pipeline.layout.yaml"), []byte("x-datatug-draft: true\nnodes: {}\n"), 0o644))
	stdout, stderr, code := pipelinesCLI(t, "pipeline", "list")
	require.Equal(t, 0, code, stderr)
	assert.Regexp(t, `wip\s+1 \(draft\)`, stdout)
	assert.NotRegexp(t, `emails\s+\d+ \(draft\)`, stdout)
	_, stderr, code = pipelinesCLI(t, "pipeline", "run", "wip")
	assert.Equal(t, exitCodePipelineFailed, code)
	assert.Contains(t, stderr, "pipelines/wip is a draft: it does not run")

	// The saved query of the fixture has no title, which `datatug validate` requires.
	require.NoError(t, os.Remove(filepath.Join(dir, "queries", "customers.query.json")))
	var logs bytes.Buffer
	saved := log.Writer()
	log.SetOutput(&logs)
	validateErr := validateProject(dir)
	log.SetOutput(saved)
	require.NoError(t, validateErr, "a draft is reported, it does not make the project invalid")
	assert.Contains(t, logs.String(), "WARNING: pipelines/wip is a draft: it does not run until it is saved again and validates (datatug pipeline validate wip)")
	assert.NotContains(t, logs.String(), "pipelines/emails is a draft")

	require.NoError(t, os.RemoveAll(filepath.Join(dir, "pipelines")))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "pipelines"), []byte("a file"), 0o644))
	_, stderr, code = pipelinesCLI(t, "pipeline", "list")
	assert.Equal(t, exitCodePipelineFailed, code)
	assert.Contains(t, stderr, "E_RUNTIME: failed to list pipelines")
	require.NoError(t, os.RemoveAll(filepath.Join(dir, "pipes")))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "pipes"), []byte("a file"), 0o644))
	for _, command := range [][]string{{"pipe", "list"}, {"pipe", "validate"}} {
		_, stderr, code = pipelinesCLI(t, command...)
		assert.Equal(t, exitCodePipelineFailed, code, command)
		assert.Contains(t, stderr, "E_RUNTIME: failed to list pipes", command)
	}
}

// shoutPipe is a project pipe in batch mode whose output reaches `lowercase`
// through a media-type conversion.
const shoutPipe = `---
spec: openflange.org/pipe/v0.1
id: shout
version: 0.1.0
description: Upper-cases every string of a stream.
license: Apache-2.0
batch: {maxItems: 64, maxWaitMs: 250}
inputs:
  text: {}
outputs:
  text: {mediaTypes: [application/jsonl]}
implementation: {type: script, language: starlark, path: shout.star}
---
Implements the [OpenFlange](https://openflange.org/) specification.
`

// What a run and a plan say about conversions, and what a run that failed
// midway says about the output it had delivered.
func TestPipelineRunReportsConversionsAndPartialOutput(t *testing.T) {
	dir := pipelinesProject(t, map[string]string{
		"loud": "spec: openflange.org/pipeline/v0.1\nnodes:\n  shout:\n    pipe: ./pipes/shout\n    inputs: {text: {from: inputs.text}}\n" +
			"  lower:\n    pipe: ./pipes/lowercase\n    inputs: {text: {from: shout.outputs.text}}\noutputs:\n  text: {from: lower.outputs.text}\n",
		"halfway": "spec: openflange.org/pipeline/v0.1\nnodes:\n  double:\n    pipe: std:map\n    inputs: {in: {from: inputs.numbers}}\n" +
			"    parameters: {expr: '(item * 2) // (1 if item < 20000 else 0)'}\noutputs:\n  doubled: {from: double.outputs.out}\n",
	})
	shout := filepath.Join(dir, "pipes", "shout")
	require.NoError(t, os.MkdirAll(shout, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(shout, "OPENFLANGE.md"), []byte(shoutPipe), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(shout, "shout.star"), []byte("def process_batch(items, params):\n    for item in items:\n        emit(\"text\", item.upper())\n"), 0o644))
	text := filepath.Join(t.TempDir(), "text.ndjson")
	require.NoError(t, os.WriteFile(text, []byte("\"Ab\"\n\"cD\"\n"), 0o600))

	stdout, stderr, code := pipelinesCLI(t, "pipeline", "run", "loud", "--input", "text="+text, "--output", "text=-")
	require.Equal(t, 0, code, stderr)
	assert.Equal(t, "\"ab\"\n\"cd\"\n", stdout)
	assert.Contains(t, stderr, "  converted ")
	stdout, stderr, code = pipelinesCLI(t, "pipeline", "validate", "loud", "--plan")
	require.Equal(t, 0, code, stderr)
	assert.Contains(t, stdout, "[converted: ")
	stdout, _, code = pipelinesCLI(t, "pipe", "show", "shout", "--json")
	require.Equal(t, 0, code)
	assert.Contains(t, stdout, `"batch": {`)

	var numbers strings.Builder
	for n := 1; n <= 20000; n++ {
		_, _ = fmt.Fprintf(&numbers, "%d\n", n)
	}
	input := filepath.Join(t.TempDir(), "numbers.ndjson")
	require.NoError(t, os.WriteFile(input, []byte(numbers.String()), 0o600))
	_, stderr, code = pipelinesCLI(t, "pipeline", "run", "halfway", "--input", "numbers="+input, "--output", "doubled="+filepath.Join(t.TempDir(), "out.ndjson"))
	assert.Equal(t, exitCodePipelineFailed, code)
	assert.Contains(t, stderr, "output was partly delivered before the run ended; treat it as incomplete")
}

// A --json answer that cannot be written fails the command.
func TestPipelinesJSONThatCannotBeWritten(t *testing.T) {
	pipelinesProject(t, map[string]string{"emails": cliEmailPipeline})
	for _, args := range [][]string{
		{"pipe", "validate", "lowercase", "--json"},
		{"pipe", "test", "lowercase", "--json"},
		{"pipeline", "validate", "emails", "--json"},
		{"pipeline", "run", "emails", "--json"},
	} {
		root := DatatugCommand()
		root.SetArgs(append(args, "--project", "datatug-demo"))
		root.SetOut(failWriter{})
		root.SetErr(&bytes.Buffer{})
		root.SilenceUsage, root.SilenceErrors = true, true
		err := root.Execute()
		require.Error(t, err, args)
		assert.Contains(t, err.Error(), "write failed", args)
	}
}

// A registry pipe is imported from a registry on this machine: no network.
func TestPipeImportFromALocalRegistry(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	dir := pipelinesProject(t, nil)
	repo := filepath.Join(t.TempDir(), "repo")
	require.NoError(t, os.CopyFS(filepath.Join(repo, "pipes", "lowercase"), os.DirFS(filepath.Join(dir, "pipes", "lowercase"))))
	git := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "init.defaultBranch=main", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Dir = repo
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
		return strings.TrimSpace(string(out))
	}
	git("init", "--quiet")
	git("add", ".")
	git("commit", "--quiet", "-m", "fixture")
	commit := git("rev-parse", "HEAD")
	manifest, err := os.ReadFile(filepath.Join(repo, "pipes", "lowercase", "OPENFLANGE.md"))
	require.NoError(t, err)
	index := filepath.Join(t.TempDir(), "index.json")
	require.NoError(t, os.WriteFile(index, []byte(fmt.Sprintf(`{"spec":"openflange.org/registry/v0.1","generatedAt":"2026-12-03T12:00:00Z","pipes":[
{"id":"acme/lowercase","spec":"openflange.org/registry/v0.1","publisher":"acme","name":"lowercase","description":"Lower-cases strings","deprecated":true,
 "keywords":[],"languages":["starlark"],"runtimes":[],"mediaTypes":[],"distribution":{"type":"git","url":%q,"path":"pipes/lowercase"},"latest":"0.1.0",
 "versions":[{"version":"0.1.0","manifest":"https://example.invalid/OPENFLANGE.md","revision":%q,"integrity":%q}]}]}`,
		"file://"+filepath.ToSlash(repo), commit, resolve.BytesIntegrity(manifest))), 0o600))
	restoreVar(t, &pipelinesAllowLocalGit)
	pipelinesAllowLocalGit = true
	t.Setenv("XDG_CACHE_HOME", t.TempDir())

	_, stderr, code := pipelinesCLI(t, "pipe", "import", "acme/lowercase", "--registry", index, "--as", "lower2")
	require.Equal(t, 0, code, stderr)
	assert.Contains(t, stderr, "warning: ")
	assert.Contains(t, stderr, "imported acme/lowercase 0.1.0 into pipes/lower2, pinned in openflange.lock.yaml")
	assert.Contains(t, stderr, "use it in a pipeline as: pipe: ../../pipes/lower2")
	assert.FileExists(t, filepath.Join(dir, "pipes", "lower2", "OPENFLANGE.md"))
	// One registry reference has one pin: importing it again replaces the pipe.
	stdout, stderr, code := pipelinesCLI(t, "pipe", "import", "acme/lowercase", "--registry", index, "--as", "lower2", "--replace", "--json")
	require.Equal(t, 0, code, stderr)
	assert.Contains(t, stdout, `"lockfile": "openflange.lock.yaml"`)

	stdout, _, code = pipelinesCLI(t, "pipe", "show", "lower2")
	require.Equal(t, 0, code)
	assert.Contains(t, stdout, "imported from acme/lowercase 0.1.0 (unchanged)")
	pinned := filepath.Join(dir, "pipes", "lower2", "OPENFLANGE.md")
	original, err := os.ReadFile(pinned)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(pinned, []byte(strings.Replace(string(original), "text.lower()", "text.upper()", 1)), 0o644))
	stdout, _, code = pipelinesCLI(t, "pipe", "show", "lower2")
	require.Equal(t, 0, code)
	assert.Contains(t, stdout, "imported from acme/lowercase 0.1.0 (MODIFIED since import)")
}
