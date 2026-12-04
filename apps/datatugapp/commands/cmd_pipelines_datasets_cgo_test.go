//go:build cgo

package commands

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/datatug/datatug-cli/pkg/pipedatasets"
	"github.com/datatug/datatug-cli/pkg/pipelines"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const cliDatasetPipeline = `spec: openflange.org/pipeline/v0.1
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
  masked:
    pipe: builtin:datatug/dataset
    inputs: {records: {from: mask.outputs.email}}
    parameters: {name: masked-emails}
  store:
    pipe: builtin:datatug/dataset
    inputs: {records: {from: customers.outputs.records}}
    parameters: {name: customers}
`

func TestPipelineDatasetsFromTheCommandLine(t *testing.T) {
	dir := pipelinesProject(t, map[string]string{"customer-emails": cliDatasetPipeline})
	_, stderr, code := pipelinesCLI(t, "pipeline", "dataset", "list")
	require.Equal(t, 0, code, stderr)
	assert.Contains(t, stderr, "no pipeline datasets yet")

	_, stderr, code = pipelinesCLI(t, "pipeline", "run", "customer-emails")
	require.Equal(t, 0, code, stderr)
	assert.Contains(t, stderr, "pipeline datasets written: customers, masked-emails")
	assert.Contains(t, stderr, `info [store] pipeline dataset "customers": 5 rows, columns: CustomerId BIGINT, Email VARCHAR, FirstName VARCHAR`)
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	files, err := filepath.Glob(filepath.Join(home, ".datatug", "pipeline-datasets", "*", "customers.duckdb"))
	require.NoError(t, err)
	require.Len(t, files, 1, "the dataset is a DuckDB file below ~/.datatug, outside the project")
	assert.NotContains(t, files[0], dir)

	stdout, stderr, code := pipelinesCLI(t, "pipeline", "dataset", "list")
	require.Equal(t, 0, code, stderr)
	assert.Regexp(t, `customers\s+5\s+\d+s\s+fresh\s+customer-emails`, stdout)
	assert.Regexp(t, `masked-emails\s+5\s+\d+s\s+fresh\s+customer-emails`, stdout)
	stdout, _, code = pipelinesCLI(t, "pipeline", "dataset", "list", "--json")
	require.Equal(t, 0, code)
	var listed struct {
		Datasets []pipelines.Dataset `json:"datasets"`
	}
	require.NoError(t, json.Unmarshal([]byte(stdout), &listed))
	require.Len(t, listed.Datasets, 2)
	assert.Equal(t, "customers", listed.Datasets[0].Sources[0].QueryID)
	assert.Equal(t, "chinook", listed.Datasets[0].Sources[0].Connection)

	stdout, stderr, code = pipelinesCLI(t, "pipeline", "dataset", "show", "masked-emails", "--rows", "2")
	require.Equal(t, 0, code, stderr)
	rows := strings.Split(strings.TrimSpace(stdout), "\n")
	require.Len(t, rows, 2)
	assert.Regexp(t, `^".\*+.@`, rows[0])
	assert.Contains(t, stderr, "masked-emails: 5 rows, fresh, written ")
	assert.Contains(t, stderr, "written by pipelines/customer-emails, node masked, run run-")
	assert.Contains(t, stderr, "source: node customers, query customers")
	assert.Contains(t, stderr, "table in builtin:datatug/dataset-source: masked_emails")
	assert.Contains(t, stderr, "showing 2 of 5 rows")
	stdout, _, code = pipelinesCLI(t, "pipeline", "dataset", "show", "customers")
	require.Equal(t, 0, code)
	assert.Empty(t, stdout)
	stdout, _, code = pipelinesCLI(t, "pipeline", "dataset", "show", "customers", "--json", "--rows", "1")
	require.Equal(t, 0, code)
	assert.Contains(t, stdout, `"preview"`)
	assert.Contains(t, stdout, `"pipelineId": "customer-emails"`)
	stdout, _, code = pipelinesCLI(t, "pipeline", "dataset", "show", "customers", "--json")
	require.Equal(t, 0, code)
	assert.NotContains(t, stdout, `"preview"`)
	_, stderr, code = pipelinesCLI(t, "pipeline", "dataset", "show", "custmers")
	assert.Equal(t, exitCodeUsage, code)
	assert.Contains(t, stderr, "hint: did you mean `customers`?")

	// The person at the terminal owns the project: they read every dataset,
	// whatever principal they try a read as. The writer is recorded.
	stdout, stderr, code = pipelinesCLI(t, "pipeline", "dataset", "show", "customers", "--rows", "1", "--as", "mallory", "--role", "intern")
	require.Equal(t, 0, code, stderr)
	assert.Contains(t, stdout, `"Email"`)
	stdout, _, _ = pipelinesCLI(t, "pipeline", "dataset", "show", "customers", "--json")
	assert.Contains(t, stdout, `"writtenBy"`)
	assert.Contains(t, stdout, `"readable": true`)

	// The pipeline changes: stale until refreshed.
	pipelineFile := filepath.Join(dir, "pipelines", "customer-emails", "pipeline.yaml")
	require.NoError(t, os.WriteFile(pipelineFile, []byte(strings.Replace(cliDatasetPipeline, "{query: customers}", "{query: customers, limit: 3}", 1)), 0o644))
	stdout, _, code = pipelinesCLI(t, "pipeline", "dataset", "list")
	require.Equal(t, 0, code)
	assert.Regexp(t, `customers\s+5\s+\d+s\s+stale \(pipeline-changed\)`, stdout)
	_, stderr, code = pipelinesCLI(t, "pipeline", "dataset", "refresh", "customers")
	require.Equal(t, 0, code, stderr)
	assert.Contains(t, stderr, "of pipelines/customer-emails: completed in ")
	stdout, _, code = pipelinesCLI(t, "pipeline", "dataset", "list")
	require.Equal(t, 0, code)
	assert.Regexp(t, `customers\s+3\s+\d+s\s+fresh`, stdout)
	_, stderr, code = pipelinesCLI(t, "pipeline", "dataset", "refresh", "nope")
	assert.Equal(t, exitCodeUsage, code)
	assert.Contains(t, stderr, "E_REF")
	_, _, code = pipelinesCLI(t, "pipeline", "dataset", "refresh", "customers", "--param", "bad")
	assert.Equal(t, exitCodeUsage, code)
	for _, command := range [][]string{{"list"}, {"show", "x"}, {"refresh", "x"}} {
		_, _, code = runCLI(t, "", append(append([]string{"pipeline", "dataset"}, command...), "--project", "no-such-project")...)
		assert.Equal(t, exitCodeUsage, code, command)
	}

	// A store that cannot be opened: the dataset pipes are unsupported, with the reason.
	restoreVar(t, &pipelineDatasetsStore)
	pipelineDatasetsStore = func(string, string) (*pipedatasets.Store, error) {
		return nil, errors.New("the dataset folder is not private")
	}
	stdout, _, code = pipelinesCLI(t, "pipe", "show", "builtin:datatug/dataset")
	require.Equal(t, 0, code)
	assert.Contains(t, stdout, "cannot run here: the dataset folder is not private")
	_, stderr, code = pipelinesCLI(t, "pipeline", "validate", "customer-emails")
	assert.Equal(t, exitCodePipelineFailed, code)
	assert.Contains(t, stderr, "E_UNSUPPORTED")
	_, stderr, code = pipelinesCLI(t, "pipeline", "dataset", "show", "customers", "--rows", "1")
	assert.NotEqual(t, 0, code)
	assert.Contains(t, stderr, "not available")
}

func TestHumanAge(t *testing.T) {
	assert.Equal(t, "59s", humanAge(59))
	assert.Equal(t, "2m", humanAge(120))
	assert.Equal(t, "47h", humanAge(47*3600))
	assert.Equal(t, "3d", humanAge(3*86400))
}

// A quiet run shows no info lines; rows that cannot be read and a store that
// cannot be listed fail the commands that read them.
func TestPipelineDatasetsThatCannotBeRead(t *testing.T) {
	pipelinesProject(t, map[string]string{"customer-emails": cliDatasetPipeline})
	base := t.TempDir()
	restoreVar(t, &pipelineDatasetsStore)
	pipelineDatasetsStore = func(projectID, projectDir string) (*pipedatasets.Store, error) {
		return pipedatasets.Open(base, pipedatasets.ProjectKey(projectID, projectDir))
	}
	_, stderr, code := pipelinesCLI(t, "pipeline", "run", "customer-emails", "-q")
	require.Equal(t, 0, code, stderr)
	assert.NotContains(t, stderr, "info [")
	files, err := filepath.Glob(filepath.Join(base, "*", "customers.duckdb"))
	require.NoError(t, err)
	require.Len(t, files, 1)
	require.NoError(t, os.WriteFile(files[0], []byte("not a database"), 0o600))
	for _, args := range [][]string{{"pipeline", "dataset", "show", "customers", "--rows", "1"}, {"pipeline", "dataset", "show", "customers", "--rows", "1", "--json"}} {
		var out string
		out, stderr, code = pipelinesCLI(t, args...)
		assert.Equal(t, exitCodePipelineFailed, code, args)
		assert.Contains(t, out+stderr, "E_RUNTIME", args)
		assert.NotContains(t, out, `"preview"`, "no rows are shown")
	}
	// The folder goes away once the store is open: listing it fails.
	pipelineDatasetsStore = func(projectID, projectDir string) (*pipedatasets.Store, error) {
		opened, err := pipedatasets.Open(base, pipedatasets.ProjectKey(projectID, projectDir))
		require.NoError(t, err)
		require.NoError(t, os.RemoveAll(opened.Dir()))
		require.NoError(t, os.WriteFile(opened.Dir(), []byte("a file where the folder was"), 0o600))
		return opened, nil
	}
	_, stderr, code = pipelinesCLI(t, "pipeline", "dataset", "list")
	assert.Equal(t, exitCodePipelineFailed, code, stderr)
}
