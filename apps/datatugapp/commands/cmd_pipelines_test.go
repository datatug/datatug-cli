package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/datatug/datatug-cli/pkg/meaninglabelsfile"
	"github.com/datatug/datatug-cli/pkg/pipelines"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const cliEmailPipeline = `spec: openflange.org/pipeline/v0.1
nodes:
  customers:
    pipe: builtin:datatug/query
    parameters: {query: customers}
  emails:
    pipe: std:map
    inputs: {in: {from: customers.outputs.records}}
    parameters: {expr: 'item["Email"]'}
  lowercase:
    pipe: ./pipes/lowercase
    inputs: {text: {from: emails.outputs.out}}
  mask:
    pipe: ./pipes/mask-email
    inputs: {email: {from: lowercase.outputs.text}}
    outputs: {rejected: {discard: true}}
  gmail:
    pipe: std:filter
    inputs: {in: {from: customers.outputs.records}}
    parameters: {expr: '"gmail" in item["Email"]'}
outputs:
  masked: {from: mask.outputs.email}
  gmail: {from: gmail.outputs.out}
  others: {from: gmail.outputs.rejected}
`

// pipelinesProject is the demo project with the email example pipes, one
// saved query over its SQLite database and the pipelines given, by id.
func pipelinesProject(t *testing.T, pipelineFiles map[string]string) string {
	t.Helper()
	dir := demoForTest(t)
	require.NoError(t, os.RemoveAll(filepath.Join(dir, "policies")))
	require.NoError(t, os.Remove(filepath.Join(dir, meaninglabelsfile.FileName)))
	queries := filepath.Join(dir, "queries")
	require.NoError(t, os.MkdirAll(queries, 0o755))
	writeTargetedQuery(t, queries, "customers", "TugQL", "chinook",
		"from: {name: Customer}\ncolumns: [{field: CustomerId}, {field: Email}, {field: FirstName}]\norderBy: [{field: CustomerId}]\nlimit: 5\n")
	require.NoError(t, os.CopyFS(dir, os.DirFS(filepath.Join("..", "..", "..", "pkg", "pipelines", "testdata", "email"))))
	for id, text := range pipelineFiles {
		folder := filepath.Join(dir, "pipelines", id)
		require.NoError(t, os.MkdirAll(folder, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(folder, "pipeline.yaml"), []byte(text), 0o644))
	}
	restoreVar(t, &pipelineRuns)
	pipelineRuns = pipelines.NewManager()
	return dir
}

func pipelinesCLI(t *testing.T, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	return runCLI(t, "", append(args, "--project", "datatug-demo")...)
}

func TestPipelinesRunReadsTheProjectDatabaseThroughTheQueryPath(t *testing.T) {
	dir := pipelinesProject(t, map[string]string{"customer-emails": cliEmailPipeline})
	gmail := filepath.Join(t.TempDir(), "gmail.ndjson")
	stdout, stderr, code := pipelinesCLI(t, "pipeline", "run", "customer-emails", "--output", "masked=-", "--output", "gmail="+gmail)
	require.Equal(t, 0, code, stderr)
	masked := strings.Split(strings.TrimSpace(stdout), "\n")
	require.Len(t, masked, 5, stdout)
	for _, line := range masked {
		assert.Regexp(t, `^".\*+.@[a-z0-9.-]+"$`, line, "stdout holds the masked addresses and nothing else")
	}
	assert.Contains(t, stderr, "of pipelines/customer-emails: completed in ")
	assert.Regexp(t, `customers\s+completed\s+0\s+5\s`, stderr)
	assert.Regexp(t, `mask\s+completed\s+5\s+5\s`, stderr)
	assert.Contains(t, stderr, "warn [customers] policy: access: running without access policies", "what the read path says is a diagnostic of the node")
	assert.Contains(t, stderr, "Customer.Email")
	written, err := os.ReadFile(gmail)
	require.NoError(t, err)
	for _, line := range strings.Split(strings.TrimSpace(string(written)), "\n") {
		assert.Contains(t, line, "gmail")
	}
	assert.NoDirExists(t, filepath.Join(dir, ".openflange"))

	// --json: the final status is the one document on stdout.
	stdout, stderr, code = pipelinesCLI(t, "pipeline", "run", "customer-emails", "--json")
	require.Equal(t, 0, code, stderr)
	var status pipelines.RunStatus
	require.NoError(t, json.Unmarshal([]byte(stdout), &status), stdout)
	assert.Equal(t, pipelines.StateCompleted, status.State)
	assert.Equal(t, int64(5), status.Outputs["masked"].Records)
	assert.NotContains(t, stderr, "completed in")

	// --quiet keeps warnings and drops the summary.
	stdout, stderr, code = pipelinesCLI(t, "pipeline", "run", "customer-emails", "--quiet", "--output", "masked=-")
	require.Equal(t, 0, code, stderr)
	assert.NotContains(t, stderr, "completed in")
	assert.Contains(t, stderr, "warn [customers]")
	assert.NotEmpty(t, stdout)
}

func TestPipelinesRunOnATerminalShowsLiveStatus(t *testing.T) {
	pipelinesProject(t, map[string]string{"one": "spec: openflange.org/pipeline/v0.1\nnodes:\n  customers:\n    pipe: builtin:datatug/query\n    parameters: {query: customers, limit: 2}\n" +
		"outputs:\n  rows: {from: customers.outputs.records}\n"})
	restoreVar(t, &writerIsTerminal)
	writerIsTerminal = func(io.Writer) bool { return true }
	stdout, stderr, code := pipelinesCLI(t, "pipeline", "run", "one")
	require.Equal(t, 0, code, stderr)
	rows := strings.Split(strings.TrimSpace(stdout), "\n")
	require.Len(t, rows, 2, "a pipeline with one output writes it to stdout")
	assert.JSONEq(t, `{"CustomerId":1,"Email":"luisg@embraer.com.br","FirstName":"Luís"}`, rows[0])
	assert.Contains(t, stderr, "\r\033[K")
	assert.Contains(t, stderr, "cut at 2 rows")
	assert.Contains(t, liveStatusLine(pipelines.RunStatus{DurationMs: 1234, Nodes: []pipelines.NodeStatus{
		{ID: "a", State: pipelines.StateCompleted, RecordsOut: 3}, {ID: "b", State: pipelines.StateRunning, RecordsOut: 2}, {ID: "c", State: pipelines.StatePending}}}),
		"running 1.2s  1/3 nodes done  5 records  b 2")
}

func TestPipelinesValidateReportsEveryProblemWithItsLocation(t *testing.T) {
	broken := strings.Replace(cliEmailPipeline, "lowercase.outputs.text", "lowercase.outputs.txt", 1)
	pipelinesProject(t, map[string]string{"customer-emails": cliEmailPipeline, "broken": broken})

	stdout, stderr, code := pipelinesCLI(t, "pipeline", "validate", "broken")
	assert.Equal(t, exitCodePipelineFailed, code)
	assert.Empty(t, stdout)
	assert.Contains(t, stderr, `E_REF: node "lowercase" (pipe lowercase) has no output "txt" (pipelines/broken/pipeline.yaml:15:22, nodes.mask.inputs.email.from)`)
	assert.Contains(t, stderr, "  hint: did you mean `lowercase.outputs.text`?")
	assert.Contains(t, stderr, "E_UNCONNECTED: ")
	assert.Contains(t, stderr, "pipelines/broken: 2 errors\n")

	stdout, _, code = pipelinesCLI(t, "pipeline", "validate", "broken", "--json")
	assert.Equal(t, exitCodePipelineFailed, code)
	var validation pipelines.Validation
	require.NoError(t, json.Unmarshal([]byte(stdout), &validation), stdout)
	assert.False(t, validation.OK)
	assert.Equal(t, "nodes.mask.inputs.email.from", validation.Errors[0].Path)

	stdout, stderr, code = pipelinesCLI(t, "pipeline", "validate", "customer-emails", "--plan")
	require.Equal(t, 0, code, stderr)
	assert.Regexp(t, `customers\s+builtin:datatug/query\s+builtin\s+local-go`, stdout)
	assert.Contains(t, stdout, "customers.outputs.records -> emails.inputs.in  (application/x-ndjson)")
	assert.Contains(t, stderr, "pipelines/customer-emails: valid\n")
	stdout, _, code = pipelinesCLI(t, "pipeline", "validate", "customer-emails", "--json")
	require.Equal(t, 0, code)
	assert.NotContains(t, stdout, `"plan"`)
	stdout, _, code = pipelinesCLI(t, "pipeline", "validate", "customer-emails", "--json", "--plan")
	require.Equal(t, 0, code)
	assert.Contains(t, stdout, `"plan"`)

	_, stderr, code = pipelinesCLI(t, "pipeline", "validate", "customer-emails", "--param", "novalue")
	assert.Equal(t, exitCodeUsage, code)
	assert.Contains(t, stderr, "--param takes name=value")
	_, stderr, code = pipelinesCLI(t, "pipeline", "validate", "customer-emails", "--param", "nope=1")
	assert.Equal(t, exitCodePipelineFailed, code)
	assert.Contains(t, stderr, "E_PARAM")
	_, stderr, code = runCLI(t, "", "pipeline", "validate", "customer-emails", "--project", "no-such-project")
	assert.Equal(t, exitCodeUsage, code)
	assert.NotEmpty(t, stderr)
}

func TestPipelinesDefaultToCurrentFolder(t *testing.T) {
	dir := queriesProject(t)
	require.NoError(t, os.CopyFS(dir, os.DirFS(filepath.Join("..", "..", "..", "pkg", "pipelines", "testdata", "email"))))
	t.Chdir(dir)
	require.NoError(t, os.MkdirAll("pipelines/customer-emails", 0o755))
	require.NoError(t, os.WriteFile("pipelines/customer-emails/pipeline.yaml", []byte(cliEmailPipeline), 0o644))

	for _, tc := range []struct{ command, want string }{
		{"pipe", "mask-email"},
		{"pipeline", "customer-emails"},
	} {
		t.Run(tc.command, func(t *testing.T) {
			stdout, stderr, code := runCLI(t, "", tc.command, "list")
			require.Equal(t, 0, code, stderr)
			assert.Contains(t, stdout, tc.want)
		})
	}
}

func TestPipelinesListAndShow(t *testing.T) {
	dir := pipelinesProject(t, nil)
	_, stderr, code := pipelinesCLI(t, "pipeline", "list")
	require.Equal(t, 0, code, stderr)
	assert.Contains(t, stderr, "no pipelines yet")

	for id, text := range map[string]string{"customer-emails": cliEmailPipeline, "damaged": "nodes: ["} {
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "pipelines", id), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "pipelines", id, "pipeline.yaml"), []byte(text), 0o644))
	}
	stdout, stderr, code := pipelinesCLI(t, "pipeline", "list")
	require.Equal(t, 0, code, stderr)
	assert.Regexp(t, `customer-emails\s+5`, stdout)
	assert.Regexp(t, `damaged\s+invalid`, stdout)
	stdout, _, code = pipelinesCLI(t, "pipeline", "list", "--json")
	require.Equal(t, 0, code)
	assert.Contains(t, stdout, `"id": "customer-emails"`)

	stdout, stderr, code = pipelinesCLI(t, "pipeline", "show", "customer-emails")
	require.Equal(t, 0, code, stderr)
	assert.Regexp(t, `mask\s+\./pipes/mask-email\s+email <- lowercase\.outputs\.text`, stdout)
	assert.Contains(t, stdout, "output masked <- mask.outputs.email")
	assert.Contains(t, stderr, "pipelines/customer-emails: valid")
	stdout, _, code = pipelinesCLI(t, "pipeline", "show", "customer-emails", "--json")
	require.Equal(t, 0, code)
	var shown pipelines.Pipeline
	require.NoError(t, json.Unmarshal([]byte(stdout), &shown))
	assert.Len(t, shown.Document.Nodes, 5)
	_, stderr, code = pipelinesCLI(t, "pipeline", "show", "damaged")
	require.Equal(t, 0, code)
	assert.Contains(t, stderr, "E_MANIFEST")

	stdout, stderr, code = pipelinesCLI(t, "pipeline", "show", "customer-emials", "--json")
	assert.Equal(t, exitCodeUsage, code)
	assert.Contains(t, stderr, "hint: did you mean `customer-emails`?")
	assert.Contains(t, stdout, `"code": "E_REF"`)
	_, _, code = runCLI(t, "", "pipeline", "show", "x", "--project", "no-such-project")
	assert.Equal(t, exitCodeUsage, code)
	_, _, code = runCLI(t, "", "pipeline", "list", "--project", "no-such-project")
	assert.Equal(t, exitCodeUsage, code)
}

func TestPipelinesRunFailuresAndUsage(t *testing.T) {
	failing := strings.Replace(cliEmailPipeline, `'"gmail" in item["Email"]'`, `'item["nope"] > 1'`, 1)
	inline := "spec: openflange.org/pipeline/v0.1\nnodes:\n  one:\n    pipe: builtin:datatug/query\n    parameters: {sql: 'select 1 as n', database: chinook}\n" +
		"  two:\n    pipe: builtin:datatug/query\n    parameters: {tugql: \"from: {name: Genre}\\ncolumns: [{field: Name}]\\nlimit: 1\\n\", database: chinook}\n" +
		"outputs:\n  one: {from: one.outputs.records}\n  two: {from: two.outputs.records}\n"
	dir := pipelinesProject(t, map[string]string{"failing": failing, "inline": inline, "customer-emails": cliEmailPipeline,
		"echo": "spec: openflange.org/pipeline/v0.1\nnodes:\n  lower:\n    pipe: ./pipes/lowercase\n    inputs: {text: {from: inputs.text}}\noutputs:\n  text: {from: lower.outputs.text}\n"})

	stdout, stderr, code := pipelinesCLI(t, "pipeline", "run", "failing")
	assert.Equal(t, exitCodePipelineFailed, code)
	assert.Empty(t, stdout, "three outputs: none goes to stdout unasked")
	assert.Contains(t, stderr, "of pipelines/failing: failed in ")
	assert.Contains(t, stderr, "E_RUNTIME: ")
	assert.Contains(t, stderr, "node gmail")
	_, stderr, code = pipelinesCLI(t, "pipeline", "run", "failing", "--quiet")
	assert.Equal(t, exitCodePipelineFailed, code)
	assert.Contains(t, stderr, "E_RUNTIME: ")
	assert.NotContains(t, stderr, "failed in")

	// Inline SQL and inline TugQL go through the same read path as saved queries.
	one := filepath.Join(t.TempDir(), "one.ndjson")
	stdout, stderr, code = pipelinesCLI(t, "pipeline", "run", "inline", "--output", "one="+one, "--output", "two=-")
	require.Equal(t, 0, code, stderr)
	written, err := os.ReadFile(one)
	require.NoError(t, err)
	assert.Equal(t, "{\"n\":1}\n", string(written))
	assert.Contains(t, stdout, `{"Name":`)
	assert.Contains(t, stderr, "native SQL")

	_, stderr, code = pipelinesCLI(t, "pipeline", "run", "nope")
	assert.Equal(t, exitCodeUsage, code)
	assert.Contains(t, stderr, `E_REF: the project has no pipeline "nope"`)
	for _, args := range [][]string{{"--param", "=x"}, {"--input", "novalue"}, {"--output", "novalue"},
		{"--input", "text=" + filepath.Join(dir, "missing.ndjson")}, {"--output", "text=" + filepath.Join(dir, "no", "such", "dir", "out.ndjson")}} {
		_, stderr, code = pipelinesCLI(t, append([]string{"pipeline", "run", "echo"}, args...)...)
		assert.Equal(t, exitCodeUsage, code, "%v: %s", args, stderr)
	}
	_, _, code = runCLI(t, "", "pipeline", "run", "echo", "--project", "no-such-project")
	assert.Equal(t, exitCodeUsage, code)

	// Inputs from a file and from stdin.
	input := filepath.Join(t.TempDir(), "in.ndjson")
	require.NoError(t, os.WriteFile(input, []byte("\"ABC\"\n\"Def\"\n"), 0o600))
	stdout, stderr, code = pipelinesCLI(t, "pipeline", "run", "echo", "--input", "text="+input)
	require.Equal(t, 0, code, stderr)
	assert.Equal(t, "\"abc\"\n\"def\"\n", stdout)
	stdout, stderr, code = runCLI(t, "\"FROM STDIN\"\n", "pipeline", "run", "echo", "--input", "text=-", "--project", "datatug-demo")
	require.Equal(t, 0, code, stderr)
	assert.Equal(t, "\"from stdin\"\n", stdout)
}

func TestPipelinesRunStopsCleanlyOnInterrupt(t *testing.T) {
	pipelinesProject(t, map[string]string{"echo": "spec: openflange.org/pipeline/v0.1\nnodes:\n  lower:\n    pipe: ./pipes/lowercase\n    inputs: {text: {from: inputs.text}}\noutputs:\n  text: {from: lower.outputs.text}\n"})
	restoreVar(t, &interruptContext)
	interruptContext = func(parent context.Context) (context.Context, func() os.Signal, func()) {
		ctx, cancel := context.WithCancel(parent)
		cancel() // Ctrl-C arrives at once
		return ctx, func() os.Signal { return os.Interrupt }, func() {}
	}
	reader, writer := io.Pipe() // an input that never ends
	defer func() { _ = writer.Close() }()
	root := DatatugCommand()
	var out, errOut bytes.Buffer
	root.SetArgs([]string{"pipeline", "run", "echo", "--input", "text=-", "--project", "datatug-demo"})
	root.SetIn(reader)
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SilenceUsage, root.SilenceErrors = true, true
	err := root.Execute()
	var coder ExitCoder
	require.ErrorAs(t, err, &coder)
	assert.Equal(t, exitCodeInterrupted, coder.ExitCode())
	assert.True(t, IsReported(err))
	assert.Contains(t, errOut.String(), "of pipelines/echo: cancelled in ")
}

func TestPipesCommands(t *testing.T) {
	dir := pipelinesProject(t, nil)
	stdout, stderr, code := pipelinesCLI(t, "pipe", "list")
	require.Equal(t, 0, code, stderr)
	assert.Regexp(t, `\.\./\.\./pipes/mask-email\s+pipe\s+local-go`, stdout)
	assert.Regexp(t, `builtin:datatug/query\s+source\s+local-go`, stdout)
	assert.Contains(t, stdout, "std:filter")
	stdout, _, code = pipelinesCLI(t, "pipe", "list", "--source", "project")
	require.Equal(t, 0, code)
	assert.NotContains(t, stdout, "std:filter")
	stdout, _, code = pipelinesCLI(t, "pipe", "list", "--json")
	require.Equal(t, 0, code)
	var library pipelines.Library
	require.NoError(t, json.Unmarshal([]byte(stdout), &library))
	assert.Len(t, library.Project, 2)
	assert.NotEmpty(t, library.Adapters)
	_, stderr, code = pipelinesCLI(t, "pipe", "list", "--source", "elsewhere")
	assert.Equal(t, exitCodeUsage, code)
	assert.Contains(t, stderr, "--source is one of std, builtin, project")
	_, _, code = runCLI(t, "", "pipe", "list", "--project", "no-such-project")
	assert.Equal(t, exitCodeUsage, code)

	stdout, stderr, code = pipelinesCLI(t, "pipe", "show", "mask-email")
	require.Equal(t, 0, code, stderr)
	assert.Contains(t, stdout, "../../pipes/mask-email  (mask-email 0.1.0, pipe)")
	assert.Contains(t, stdout, "implementation: script starlark, runs local-go")
	assert.Regexp(t, `rejected\s+records, optional`, stdout)
	assert.Regexp(t, `character\s+string, default \*`, stdout)
	stdout, _, code = pipelinesCLI(t, "pipe", "show", "builtin:datatug/query")
	require.Equal(t, 0, code)
	assert.Regexp(t, `query\s+string\s+Id of a saved query`, stdout)
	stdout, _, code = pipelinesCLI(t, "pipe", "show", "std:merge")
	require.Equal(t, 0, code)
	assert.Contains(t, stdout, "variadic")
	stdout, _, code = pipelinesCLI(t, "pipe", "show", "std:filter", "--json")
	require.Equal(t, 0, code)
	assert.Contains(t, stdout, `"ref": "std:filter"`)
	_, stderr, code = pipelinesCLI(t, "pipe", "show", "std:fliter")
	assert.Equal(t, exitCodeUsage, code)
	assert.Contains(t, stderr, "hint: did you mean")
	_, _, code = runCLI(t, "", "pipe", "show", "x", "--project", "no-such-project")
	assert.Equal(t, exitCodeUsage, code)

	// validate and test: all pipes, one pipe, and what a failure looks like.
	_, stderr, code = pipelinesCLI(t, "pipe", "validate")
	require.Equal(t, 0, code, stderr)
	assert.Contains(t, stderr, "pipes/lowercase: valid\npipes/mask-email: valid\n")
	stdout, _, code = pipelinesCLI(t, "pipe", "validate", "lowercase", "--json")
	require.Equal(t, 0, code)
	assert.Contains(t, stdout, `"ok": true`)
	_, stderr, code = pipelinesCLI(t, "pipe", "test")
	require.Equal(t, 0, code, stderr)
	assert.Contains(t, stderr, "ok   pipes/lowercase/tests/lowercase.test.yaml: ")
	assert.Regexp(t, `\d+ passed, 0 failed in 2 files`, stderr)
	stdout, _, code = pipelinesCLI(t, "pipe", "test", "lowercase", "--json")
	require.Equal(t, 0, code)
	assert.Contains(t, stdout, `"failed": 0`)
	_, _, code = pipelinesCLI(t, "pipe", "test", "nope")
	assert.Equal(t, exitCodeUsage, code)
	// Grants come from --grant, never from a test file.
	_, stderr, code = pipelinesCLI(t, "pipe", "test", "lowercase", "--grant", "subprocess")
	require.Equal(t, 0, code, stderr)
	_, stderr, code = pipelinesCLI(t, "pipe", "test", "lowercase", "--grant", "nonsense=1")
	assert.Equal(t, exitCodeUsage, code, stderr)
	_, _, code = pipelinesCLI(t, "pipe", "validate", "nope")
	assert.Equal(t, exitCodeUsage, code)
	for _, command := range []string{"validate", "test"} {
		_, _, code = runCLI(t, "", "pipes", command, "--project", "no-such-project")
		assert.Equal(t, exitCodeUsage, code, command)
	}

	require.NoError(t, os.WriteFile(filepath.Join(dir, "pipes", "lowercase", "tests", "lowercase.test.yaml"),
		[]byte("spec: openflange.org/test/v0.1\npipe: ..\ntests:\n  - name: wrong\n    inputs:\n      text: {values: [\"A\"]}\n    expect:\n      outputs:\n        text: {values: [\"A\"]}\n"), 0o644))
	_, stderr, code = pipelinesCLI(t, "pipe", "test", "lowercase")
	assert.Equal(t, exitCodePipelineFailed, code)
	assert.Contains(t, stderr, "FAIL pipes/lowercase/tests/lowercase.test.yaml: wrong")
	assert.Contains(t, stderr, "0 passed, 1 failed in 1 file\n")
	stdout, _, code = pipelinesCLI(t, "pipe", "test", "lowercase", "--json")
	assert.Equal(t, exitCodePipelineFailed, code)
	assert.Contains(t, stdout, `"failed": 1`)

	require.NoError(t, os.WriteFile(filepath.Join(dir, "pipes", "mask-email", "mask.star"), []byte("def broken(:\n"), 0o644))
	_, stderr, code = pipelinesCLI(t, "pipe", "validate")
	assert.Equal(t, exitCodePipelineFailed, code)
	assert.Contains(t, stderr, "pipes/mask-email/mask.star")
	assert.Contains(t, stderr, "pipes/mask-email: 1 error\n")
	stdout, _, code = pipelinesCLI(t, "pipe", "validate", "--json")
	assert.Equal(t, exitCodePipelineFailed, code)
	assert.Contains(t, stdout, `"ok": false`)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "pipes", "mask-email", "OPENFLANGE.md"), []byte("---\nid: [\n---\n"), 0o644))
	stdout, _, code = pipelinesCLI(t, "pipe", "show", "mask-email")
	require.Equal(t, 0, code)
	assert.Contains(t, stdout, "cannot run here: the manifest is not valid")
	assert.Contains(t, stdout, "E_MANIFEST")
	_, stderr, code = pipelinesCLI(t, "pipe", "list")
	require.Equal(t, 0, code)
	assert.Contains(t, stderr, "../../pipes/mask-email cannot run here: the manifest is not valid")
}

func TestPipesSearchAndImport(t *testing.T) {
	dir := pipelinesProject(t, nil)
	source := filepath.Join(dir, "pipes", "lowercase", "OPENFLANGE.md")
	index := filepath.Join(t.TempDir(), "index.json")
	require.NoError(t, os.WriteFile(index, []byte(`{"spec":"openflange.org/registry/v0.1","generatedAt":"2026-12-03T12:00:00Z","pipes":[
{"id":"acme/lowercase","spec":"openflange.org/registry/v0.1","publisher":"acme","name":"lowercase","description":"Lower-cases strings","keywords":[],"languages":["starlark"],"runtimes":[],"mediaTypes":[],
 "distribution":{"type":"git","url":"https://example.invalid/acme/pipes","path":"pipes/lowercase"},"latest":"0.1.0","versions":[{"version":"0.1.0","manifest":"https://example.invalid/OPENFLANGE.md"}]},
{"id":"acme/old","spec":"openflange.org/registry/v0.1","publisher":"acme","name":"old","description":"A relic","deprecated":true,"keywords":[],"languages":[],"runtimes":[],"mediaTypes":[],
 "distribution":{"type":"git","url":"https://example.invalid/acme/pipes","path":"pipes/old"},"latest":"0.1.0","versions":[{"version":"0.1.0","manifest":"https://example.invalid/OPENFLANGE.md"}]}]}`), 0o600))
	_ = source

	stdout, stderr, code := pipelinesCLI(t, "pipe", "search", "lower", "--registry", index, "--offline")
	require.Equal(t, 0, code, stderr)
	assert.Regexp(t, `acme/lowercase\s+0\.1\.0\s+starlark\s+Lower-cases strings`, stdout)
	assert.Contains(t, stderr, "datatug pipe import <id>")
	stdout, _, code = pipelinesCLI(t, "pipe", "search", "--registry", index, "--offline", "--deprecated")
	require.Equal(t, 0, code)
	assert.Contains(t, stdout, "(deprecated) A relic")
	stdout, _, code = pipelinesCLI(t, "pipe", "search", "--registry", index, "--offline", "--json", "--language", "starlark")
	require.Equal(t, 0, code)
	assert.Contains(t, stdout, `"id": "acme/lowercase"`)
	_, stderr, code = pipelinesCLI(t, "pipe", "search", "nothing-like-this", "--registry", index, "--offline")
	require.Equal(t, 0, code)
	assert.Contains(t, stderr, "no pipe matches in "+index)
	_, stderr, code = pipelinesCLI(t, "pipe", "search", "--registry", filepath.Join(dir, "missing.json"), "--offline")
	assert.NotEqual(t, 0, code)
	assert.NotEmpty(t, stderr)
	_, _, code = runCLI(t, "", "pipe", "search", "--project", "no-such-project")
	assert.Equal(t, exitCodeUsage, code)

	// Offline, a pipe that is not cached cannot be fetched: nothing is written.
	_, stderr, code = pipelinesCLI(t, "pipe", "import", "acme/lowercase", "--registry", index, "--offline", "--as", "lower2")
	assert.NotEqual(t, 0, code)
	assert.NotEmpty(t, stderr)
	assert.NoDirExists(t, filepath.Join(dir, "pipes", "lower2"))
	assert.NoFileExists(t, filepath.Join(dir, "openflange.lock.yaml"))
	_, _, code = runCLI(t, "", "pipe", "import", "acme/lowercase", "--project", "no-such-project")
	assert.Equal(t, exitCodeUsage, code)
	assert.Equal(t, "x", lastSegment("x"))
}

// Ctrl+C stops `pipe test` through its own path, as `pipeline run`: the
// processes the tests started stop with them.
func TestPipeTestStopsOnInterrupt(t *testing.T) {
	pipelinesProject(t, nil)
	_, stopped := fakeInterrupt(t, os.Interrupt)
	_, stderr, code := pipelinesCLI(t, "pipe", "test", "lowercase", "--grant", "subprocess")
	assert.Equal(t, 0, code, stderr)
	assert.True(t, *stopped, "the tests ran under the interrupt context")
	assert.Equal(t, context.Background(), pipelinesContext(&cobra.Command{}))
}
