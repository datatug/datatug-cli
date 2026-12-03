package pipelines

import (
	"context"
	"errors"
	"testing"

	"github.com/datatug/datatug-cli/pkg/pipedatasets"
	"github.com/datatug/datatug-core/pkg/storage/filestore"
	"github.com/openflange/openflange-go/adapter"
	"github.com/openflange/openflange-go/errs"
	"github.com/openflange/openflange-go/manifest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestQueryRequestKindsAndChecks(t *testing.T) {
	assert.Equal(t, QueryKindSaved, QueryRequest{QueryID: "q"}.Kind())
	assert.Equal(t, QueryKindSQL, QueryRequest{SQL: "select 1"}.Kind())
	assert.Equal(t, QueryKindTugQL, QueryRequest{TugQL: "from: x"}.Kind())

	check := func(params adapter.Params) error { return checkQuery(ctx, &adapter.Node{ID: "n", Params: params}) }
	assert.NoError(t, check(adapter.Params{"query": "customers"}))
	assert.NoError(t, check(adapter.Params{"sql": "select 1", "database": "crm"}))
	assert.ErrorContains(t, check(adapter.Params{}), "exactly one")
	assert.ErrorContains(t, check(adapter.Params{"query": "q", "sql": "select 1"}), "exactly one")
	assert.ErrorContains(t, check(adapter.Params{"tugql": "from: x"}), "inline `tugql` needs the parameter `database`")

	request := queryRequest(&adapter.Node{ID: "n", Params: adapter.Params{"query": "q", "environment": "dev", "variables": map[string]any{"a": 1}}})
	assert.Equal(t, QueryRequest{Node: "n", QueryID: "q", Environment: "dev", Variables: map[string]any{"a": 1}, Limit: DefaultQueryRows}, request)
}

func TestQueryNodeReportsLimitsAndPolicyEffects(t *testing.T) {
	var asked QueryRequest
	k := newKit(t, Options{Queries: QueryRunnerFunc(func(c context.Context, req QueryRequest, emit func([]string, []map[string]any) error) (QueryResult, error) {
		asked = req
		err := emit([]string{"id", "email"}, []map[string]any{{"id": 1, "email": "a@x.io", "hidden": true}, {"id": 2, "email": nil}, {"id": 3}})
		return QueryResult{QueryID: "sales/customers", Environment: "dev", Connection: "crm", Limitations: []string{"2 columns hidden by policy"}}, err
	})})
	k.save("limited", `spec: openflange.org/pipeline/v0.1
nodes:
  customers:
    pipe: builtin:datatug/query
    parameters: {tugql: "from: customers", database: crm, environment: dev, limit: 2, variables: {since: 2020}}
outputs:
  rows: {from: customers.outputs.records}
`)
	run, status := k.run("limited", RunRequest{})
	require.Equal(t, StateCompleted, status.State, "%+v", status.Error)
	assert.Equal(t, "from: customers", asked.TugQL)
	assert.Equal(t, 2, asked.Limit)
	assert.Equal(t, "crm", asked.Database)
	assert.Contains(t, asked.Variables, "since")
	rows, err := run.Preview("", DirectionOutputs, "rows")
	require.NoError(t, err)
	assert.Equal(t, []string{`{"id":1,"email":"a@x.io"}`, `{"id":2,"email":null}`}, strs(rows), "the columns of the result, in its order, and nothing else")
	logs := run.Logs("customers", 0)
	require.Len(t, logs.Entries, 2)
	assert.Equal(t, "policy: 2 columns hidden by policy", logs.Entries[0].Message)
	assert.Equal(t, "warn", logs.Entries[0].Level)
	assert.Contains(t, logs.Entries[1].Message, "cut at 2 rows")
	assert.Equal(t, true, status.Nodes[0].Usage["truncated"])
	assert.Equal(t, 2, status.Nodes[0].Logs)
	source := run.info.sources["customers"]
	assert.Equal(t, pipedatasets.Source{Node: "customers", Kind: QueryKindTugQL, QueryID: "sales/customers", Environment: "dev", Connection: "crm", TextHash: textHash("from: customers")}, source)
}

func TestQueryNodeFailures(t *testing.T) {
	denied := errs.New(errs.Permission, "the policy of this project refuses the query")
	k := newKit(t, Options{Queries: fakeQueries(nil, QueryResult{}, denied)})
	k.save("q", queryOnly)
	_, status := k.run("q", RunRequest{})
	assert.Equal(t, StateFailed, status.State)
	assert.Equal(t, "E_PERMISSION", status.Error.Code)
	assert.Equal(t, "customers", status.Error.Node)

	k.open(Options{Queries: QueryRunnerFunc(func(_ context.Context, _ QueryRequest, emit func([]string, []map[string]any) error) (QueryResult, error) {
		return QueryResult{}, emit([]string{"bad"}, []map[string]any{{"bad": make(chan int)}})
	})})
	_, status = k.run("q", RunRequest{})
	assert.Equal(t, "E_FORMAT", status.Error.Code)

	// A consumer that stops reading ends the source early, without a failure.
	k.open(Options{Queries: fakeQueries(customerRows, QueryResult{}, nil)})
	k.save("head", `spec: openflange.org/pipeline/v0.1
nodes:
  customers:
    pipe: builtin:datatug/query
    parameters: {query: customers}
  first:
    pipe: std:limit
    inputs: {in: {from: customers.outputs.records}}
    parameters: {count: 1}
outputs:
  rows: {from: first.outputs.out}
`)
	_, status = k.run("head", RunRequest{})
	assert.Equal(t, StateCompleted, status.State, "%+v", status.Error)
	assert.Equal(t, int64(1), status.Outputs["rows"].Records)
}

func TestDatasetSourceCheck(t *testing.T) {
	check := func(params adapter.Params) error {
		if _, ok := params["datasets"]; !ok {
			params["datasets"] = []any{}
		}
		return checkDatasetSource(ctx, &adapter.Node{ID: "n", Params: params})
	}
	assert.NoError(t, check(adapter.Params{"name": "customers"}))
	assert.NoError(t, check(adapter.Params{"sql": "select 1", "datasets": []any{"customers"}}))
	assert.ErrorContains(t, check(adapter.Params{}), "exactly one")
	assert.ErrorContains(t, check(adapter.Params{"name": "a", "sql": "select 1"}), "exactly one")
	assert.ErrorContains(t, check(adapter.Params{"name": "a", "datasets": "a"}), "is a list")
	assert.ErrorContains(t, check(adapter.Params{"sql": "select 1"}), "needs the parameter `datasets`")
	assert.ErrorContains(t, check(adapter.Params{"name": "a", "datasets": []any{"b"}}), "not with `name`")
	assert.ErrorContains(t, check(adapter.Params{"sql": "select 1", "datasets": []any{"Bad Name"}}), "not a pipeline dataset name")
}

func TestDatasetErrorsBecomeOpenFlangeErrors(t *testing.T) {
	for code, err := range map[errs.Code]error{
		errs.Resource:    pipedatasets.ErrBusy,
		errs.Unsupported: pipedatasets.ErrRequiresCGO,
		errs.Runtime:     pipedatasets.ErrNotFound,
		errs.Format:      errs.New(errs.Format, "kept"),
	} {
		assert.Equal(t, code, errs.CodeOf(datasetError(err, "d")), err)
	}
	assert.Equal(t, errs.Resource, errs.CodeOf(datasetError(pipedatasets.ErrTooLarge, "d")))
	assert.ErrorIs(t, datasetError(context.Canceled, "d"), context.Canceled)
	other := datasetError(errors.New("disk on fire"), "d")
	assert.Equal(t, errs.Runtime, errs.CodeOf(other))
	assert.ErrorContains(t, other, "disk on fire")
}

func TestRunInfoToleratesStandaloneNodes(t *testing.T) {
	var none *runInfo
	none.addSource(pipedatasets.Source{Node: "a"})
	none.addDataset("d")
	assert.Empty(t, none.lineage("a"))
	assert.Nil(t, runInfoOf(ctx))
	info := &runInfo{}
	info.addSource(pipedatasets.Source{Node: "a"})
	assert.Empty(t, info.lineage("b"), "without a plan nothing is known to be upstream")
}

func TestBuiltinManifestsAreEmbedded(t *testing.T) {
	_, err := builtinManifest("nope")
	assert.Error(t, err)
	dir := t.TempDir()
	project := Project{ID: "p", Dir: dir, Store: filestore.NewProjectStore("p", dir)}
	builtinManifest = func(string) (*manifest.Manifest, error) { return nil, errors.New("unreadable") }
	t.Cleanup(func() { builtinManifest = readBuiltinManifest })
	_, err = Open(project, Options{})
	assert.ErrorContains(t, err, "unreadable")
	builtinManifest = func(string) (*manifest.Manifest, error) { return readBuiltinManifest("dataset") }
	_, err = Open(project, Options{})
	assert.Error(t, err, "a contract that names another builtin is refused")
}
