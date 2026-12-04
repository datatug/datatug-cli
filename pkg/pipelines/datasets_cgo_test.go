//go:build cgo

package pipelines

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/datatug/datatug-cli/pkg/pipedatasets"
	"github.com/openflange/openflange-go/adapter"
	"github.com/openflange/openflange-go/errs"
	"github.com/openflange/openflange-go/stream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const materialize = `spec: openflange.org/pipeline/v0.1
nodes:
  customers:
    pipe: builtin:datatug/query
    parameters: {query: customers}
  emails:
    pipe: std:map
    inputs: {in: {from: customers.outputs.records}}
    parameters: {expr: 'item["email"]'}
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

const orders = `spec: openflange.org/pipeline/v0.1
nodes:
  store:
    pipe: builtin:datatug/dataset
    inputs: {records: {from: inputs.orders}}
    parameters: {name: customer-orders}
`

const ranked = `spec: openflange.org/pipeline/v0.1
nodes:
  ranked:
    pipe: builtin:datatug/dataset-source
    parameters:
      datasets: [customers, customer-orders]
      sql: |
        SELECT c.name, o.total, row_number() OVER (PARTITION BY c.id ORDER BY o.total DESC) AS rank
        FROM customers c JOIN customer_orders o ON o.customer = c.id
        ORDER BY c.id, rank
  top:
    pipe: builtin:datatug/dataset
    inputs: {records: {from: ranked.outputs.records}}
    parameters: {name: ranked-orders}
  first:
    pipe: builtin:datatug/dataset-source
    parameters: {name: customers, limit: 1}
outputs:
  ranked: {from: ranked.outputs.records}
  first: {from: first.outputs.records}
`

func TestDatasetsAreMaterialisedJoinedAndRefreshed(t *testing.T) {
	k := newKit(t, Options{})
	saved := k.save("materialize", materialize)
	require.True(t, saved.Validation.OK, "%+v", saved.Validation.Errors)
	run, status := k.run("materialize", RunRequest{})
	require.Equal(t, StateCompleted, status.State, "%+v", status.Error)
	assert.Equal(t, []string{"customers", "masked-emails"}, status.Datasets)

	customers, err := k.w.Dataset(ctx, "customers")
	require.NoError(t, err)
	assert.Equal(t, int64(3), customers.Rows)
	assert.Equal(t, "materialize", customers.PipelineID)
	assert.Equal(t, "store", customers.Node)
	assert.Equal(t, run.ID(), customers.RunID)
	assert.Equal(t, saved.Hash, customers.PipelineHash)
	assert.Equal(t, "customers", customers.Table)
	assert.False(t, customers.Freshness.Stale)
	assert.Equal(t, []pipedatasets.Source{{Node: "customers", Kind: "query", QueryID: "customers", Environment: "dev", Connection: "crm"}}, customers.Sources)
	assert.Equal(t, []pipedatasets.Column{{Name: "id", Type: "BIGINT"}, {Name: "email", Type: "VARCHAR"}, {Name: "name", Type: "VARCHAR"}}, customers.Columns)

	masked, err := k.w.DatasetPreview(ctx, "masked-emails", 1)
	require.NoError(t, err)
	assert.Equal(t, []json.RawMessage{json.RawMessage(`"a***e@example.com"`)}, masked.Items, "values are read back as they were given")
	assert.True(t, masked.Truncated)
	assert.Equal(t, int64(2), masked.Rows)
	assert.Equal(t, 1, masked.Limit)
	wrapped, err := k.w.Dataset(ctx, "masked-emails")
	require.NoError(t, err)
	assert.True(t, wrapped.Wrapped)
	assert.Equal(t, "masked_emails", wrapped.Table)
	logs := run.Logs("masked", 0)
	require.Len(t, logs.Entries, 2)
	assert.Contains(t, logs.Entries[0].Message, `pipeline dataset "masked-emails": 2 rows, columns: value VARCHAR`)
	assert.Contains(t, logs.Entries[1].Message, "not objects")

	// A second source, then a join of the two with a window function.
	k.save("orders", orders)
	_, status = k.run("orders", RunRequest{Inputs: map[string][]json.RawMessage{"orders": rawItems(
		`{"customer":1,"total":10}`, `{"customer":1,"total":30}`, `{"customer":2,"total":5}`)}})
	require.Equal(t, StateCompleted, status.State, "%+v", status.Error)
	k.save("ranked", ranked)
	run, status = k.run("ranked", RunRequest{})
	require.Equal(t, StateCompleted, status.State, "%+v", status.Error)
	joined, err := run.Preview("", DirectionOutputs, "ranked")
	require.NoError(t, err)
	assert.Equal(t, []string{`{"name":"Alice","total":30,"rank":1}`, `{"name":"Alice","total":10,"rank":2}`, `{"name":"Bob","total":5,"rank":1}`}, strs(joined))
	first, err := run.Preview("", DirectionOutputs, "first")
	require.NoError(t, err)
	assert.Len(t, first.Items, 1)
	top, err := k.w.Dataset(ctx, "ranked-orders")
	require.NoError(t, err)
	require.Len(t, top.Sources, 1)
	assert.Equal(t, "dataset", top.Sources[0].Kind)
	assert.Equal(t, "customers,customer-orders", top.Sources[0].QueryID)
	assert.NotEmpty(t, top.Sources[0].TextHash)

	list, err := k.w.Datasets(ctx)
	require.NoError(t, err)
	names := []string{}
	for _, d := range list {
		names = append(names, d.Name)
	}
	assert.Equal(t, []string{"customer-orders", "customers", "masked-emails", "ranked-orders"}, names)
	full, err := k.w.DatasetPreview(ctx, "customers", MaxPreviewLimit+1)
	require.NoError(t, err)
	assert.Equal(t, MaxPreviewLimit, full.Limit)
	assert.False(t, full.Truncated)
	assert.Equal(t, "id", full.Columns[0].Name)
	defaulted, err := k.w.DatasetPreview(ctx, "customers", 0)
	require.NoError(t, err)
	assert.Equal(t, DefaultPreviewLimit, defaulted.Limit)

	// The pipeline changes: its datasets are stale until refreshed.
	k.save("materialize", strings.Replace(materialize, "query: customers", "query: customers, limit: 2", 1))
	stale, err := k.w.Dataset(ctx, "customers")
	require.NoError(t, err)
	assert.True(t, stale.Freshness.Stale)
	assert.Equal(t, pipedatasets.StalePipelineChanged, stale.Freshness.Reason)
	refresh, err := k.m.Refresh(ctx, k.w, "customers", RunRequest{})
	require.NoError(t, err)
	<-refresh.Done()
	require.Equal(t, StateCompleted, refresh.Status().State)
	fresh, err := k.w.Dataset(ctx, "customers")
	require.NoError(t, err)
	assert.False(t, fresh.Freshness.Stale)
	assert.Equal(t, int64(2), fresh.Rows)

	// Not found, deleted pipelines and deletion.
	_, err = k.w.Dataset(ctx, "custmers")
	require.Error(t, err)
	assert.True(t, IsNotFound(err))
	assert.Contains(t, errs.As(err, errs.Runtime).Hint, "customers")
	_, err = k.w.DatasetPreview(ctx, "nope", 1)
	assert.True(t, IsNotFound(err))
	_, err = k.m.Refresh(ctx, k.w, "nope", RunRequest{})
	assert.True(t, IsNotFound(err))
	require.NoError(t, k.w.DeletePipeline(ctx, "orders"))
	orphan, err := k.w.Dataset(ctx, "customer-orders")
	require.NoError(t, err)
	assert.Equal(t, pipedatasets.StalePipelineMissing, orphan.Freshness.Reason)
	_, err = k.m.Refresh(ctx, k.w, "customer-orders", RunRequest{})
	assert.ErrorContains(t, err, "no longer in the project")
	require.NoError(t, k.w.DeleteDataset("customer-orders"))
	assert.True(t, IsNotFound(k.w.DeleteDataset("customer-orders")))
}

func TestDatasetKeepsItsSnapshotWhenARunDoesNotDeliver(t *testing.T) {
	k := newKit(t, Options{})
	k.save("orders", orders)
	_, status := k.run("orders", RunRequest{Inputs: map[string][]json.RawMessage{"orders": rawItems(`{"customer":1}`)}})
	require.Equal(t, StateCompleted, status.State)

	// A failure upstream: the sink sees the stream fail and keeps what it had.
	k.save("failing", `spec: openflange.org/pipeline/v0.1
nodes:
  boom:
    pipe: std:map
    inputs: {in: {from: inputs.orders}}
    parameters: {expr: 'item["nope"]'}
  store:
    pipe: builtin:datatug/dataset
    inputs: {records: {from: boom.outputs.out}}
    parameters: {name: customer-orders}
`)
	_, status = k.run("failing", RunRequest{Inputs: map[string][]json.RawMessage{"orders": rawItems(`{"customer":2}`, `{"customer":3}`)}})
	assert.Equal(t, StateFailed, status.State)
	assert.Empty(t, status.Datasets)
	kept, err := k.w.DatasetPreview(ctx, "customer-orders", 10)
	require.NoError(t, err)
	assert.Equal(t, rawItems(`{"customer":1}`), kept.Items)

	// One writer at a time.
	writer, err := k.w.opts.Datasets.NewWriter("customer-orders")
	require.NoError(t, err)
	_, status = k.run("orders", RunRequest{Inputs: map[string][]json.RawMessage{"orders": rawItems(`{"customer":9}`)}})
	writer.Abort()
	assert.Equal(t, StateFailed, status.State)
	assert.Equal(t, "E_RESOURCE", status.Error.Code)

	// A store that loses its stage under the sink fails the commit; a dataset that is not there fails its reader.
	lost, err := pipedatasets.Open(t.TempDir(), "lost")
	require.NoError(t, err)
	k.open(Options{Datasets: lost, Queries: QueryRunnerFunc(func(c context.Context, _ QueryRequest, emit func([]string, []map[string]any) error) (QueryResult, error) {
		for {
			if staged, _ := filepath.Glob(filepath.Join(lost.Dir(), "*.ndjson")); len(staged) > 0 {
				break
			}
			time.Sleep(time.Millisecond)
		}
		_ = os.RemoveAll(lost.Dir())
		return QueryResult{}, emit([]string{"id"}, []map[string]any{{"id": 1}})
	})})
	k.save("lost", "spec: openflange.org/pipeline/v0.1\nnodes:\n  q:\n    pipe: builtin:datatug/query\n    parameters: {query: q}\n"+
		"  store:\n    pipe: builtin:datatug/dataset\n    inputs: {records: {from: q.outputs.records}}\n    parameters: {name: lost}\n")
	_, status = k.run("lost", RunRequest{})
	assert.Equal(t, StateFailed, status.State)
	assert.Equal(t, "store", status.Error.Node)
	k.save("missing", "spec: openflange.org/pipeline/v0.1\nnodes:\n  read:\n    pipe: builtin:datatug/dataset-source\n    parameters: {name: nope}\noutputs:\n  rows: {from: read.outputs.records}\n")
	_, status = k.run("missing", RunRequest{})
	assert.Equal(t, StateFailed, status.State)
	assert.Contains(t, status.Error.Hint, "datatug pipeline dataset refresh nope")

	// A sink over a store that is too small.
	small, err := pipedatasets.Open(t.TempDir(), "small")
	require.NoError(t, err)
	small.MaxBytes = 8
	k.open(Options{Queries: k.w.opts.Queries, Datasets: small})
	_, status = k.run("orders", RunRequest{Inputs: map[string][]json.RawMessage{"orders": rawItems(`{"customer":123456}`)}})
	assert.Equal(t, "E_RESOURCE", status.Error.Code)
}

// A dataset holds what its writer was allowed to read: another session does
// not get its rows, the owner of the project does.
func TestDatasetRowsAreReadOnlyUnderTheSessionThatWroteThem(t *testing.T) {
	alice := Access{Principal: "alice", Context: "ctx-alice"}
	k := newKit(t, Options{Access: alice})
	store, queries := k.w.opts.Datasets, k.w.opts.Queries
	k.save("orders", orders)
	k.save("read", "spec: openflange.org/pipeline/v0.1\nnodes:\n  read:\n    pipe: builtin:datatug/dataset-source\n    parameters: {name: customer-orders}\noutputs:\n  rows: {from: read.outputs.records}\n")
	k.save("join", "spec: openflange.org/pipeline/v0.1\nnodes:\n  read:\n    pipe: builtin:datatug/dataset-source\n    parameters: {datasets: [customer-orders, nope], sql: 'select count(*) as n from customer_orders'}\noutputs:\n  rows: {from: read.outputs.records}\n")
	input := RunRequest{Inputs: map[string][]json.RawMessage{"orders": rawItems(`{"customer":1,"total":5}`)}}
	_, status := k.run("orders", input)
	require.Equal(t, StateCompleted, status.State, "%+v", status.Error)

	written, err := k.w.Dataset(ctx, "customer-orders")
	require.NoError(t, err)
	assert.Equal(t, &pipedatasets.WrittenBy{Principal: "alice", Context: "ctx-alice"}, written.WrittenBy)
	assert.True(t, written.Readable)
	assert.Empty(t, written.Unreadable)
	_, err = k.w.DatasetPreview(ctx, "customer-orders", 1)
	require.NoError(t, err)

	// Another principal, other policies, or no session at all: no rows.
	for _, other := range []Access{{Principal: "bob", Context: "ctx-bob"}, {Principal: "alice", Context: "ctx-alice-narrower"}, {Principal: "nobody"}} {
		k.open(Options{Queries: queries, Datasets: store, Access: other})
		seen, err := k.w.Dataset(ctx, "customer-orders")
		require.NoError(t, err, "that it exists stays visible")
		listed, err := k.w.Datasets(ctx)
		require.NoError(t, err)
		require.Len(t, listed, 1)
		for _, d := range []Dataset{*seen, listed[0]} {
			assert.False(t, d.Readable)
			assert.Contains(t, d.Unreadable, "written under another principal or other policies")
			assert.Nil(t, d.WrittenBy, "nor who wrote it")
			assert.Zero(t, d.Rows, "nor how many rows it has")
			assert.Zero(t, d.Bytes)
			assert.Zero(t, d.FileBytes)
			assert.Empty(t, d.Columns, "nor its columns")
			assert.Empty(t, d.Sources, "nor where its rows came from")
			assert.Equal(t, "orders", d.PipelineID)
		}
		_, err = k.w.DatasetPreview(ctx, "customer-orders", 1)
		require.Error(t, err)
		assert.Equal(t, errs.Permission, errs.CodeOf(err))
		for _, pipeline := range []string{"read", "join"} {
			run, status := k.run(pipeline, RunRequest{})
			require.Equal(t, StateFailed, status.State, pipeline)
			assert.Equal(t, "E_PERMISSION", status.Error.Code)
			assert.Equal(t, "read", status.Error.Node)
			assert.Contains(t, status.Error.Hint, "the owner of the project")
			preview, err := run.Preview("", DirectionOutputs, "rows")
			require.NoError(t, err)
			assert.Empty(t, preview.Items, "not one row left the store")
		}
		// Nor does it delete the dataset, replace it or refresh it.
		assert.Equal(t, errs.Permission, errs.CodeOf(k.w.DeleteDataset("customer-orders")))
		_, status := k.run("orders", RunRequest{Inputs: map[string][]json.RawMessage{"orders": rawItems(`{"customer":2,"total":9}`)}})
		require.Equal(t, StateFailed, status.State)
		assert.Equal(t, "E_PERMISSION", status.Error.Code)
		assert.Equal(t, "store", status.Error.Node)
		_, err = k.m.Refresh(ctx, k.w, "customer-orders", input)
		assert.Equal(t, errs.Permission, errs.CodeOf(err))
	}
	k.open(Options{Queries: queries, Datasets: store, Access: alice})
	kept, err := k.w.DatasetPreview(ctx, "customer-orders", 10)
	require.NoError(t, err)
	assert.Equal(t, []json.RawMessage{json.RawMessage(`{"customer":1,"total":5}`)}, kept.Items, "alice's snapshot is intact")

	// The owner of the project reads every dataset; what the owner writes
	// without a session context is the owner's alone.
	k.open(Options{Queries: queries, Datasets: store, Access: Access{Operator: true}})
	_, err = k.w.DatasetPreview(ctx, "customer-orders", 1)
	require.NoError(t, err)
	_, status = k.run("read", RunRequest{})
	require.Equal(t, StateCompleted, status.State, "%+v", status.Error)
	_, status = k.run("orders", input)
	require.Equal(t, StateCompleted, status.State)
	k.open(Options{Queries: queries, Datasets: store, Access: alice})
	unrecorded, err := k.w.Dataset(ctx, "customer-orders")
	require.NoError(t, err)
	assert.Nil(t, unrecorded.WrittenBy)
	assert.Contains(t, unrecorded.Unreadable, "does not record the session that wrote it")
	_, err = k.w.DatasetPreview(ctx, "customer-orders", 1)
	assert.Equal(t, errs.Permission, errs.CodeOf(err))

	// Nor does this session write it again: the owner deletes it first.
	_, status = k.run("orders", input)
	require.Equal(t, StateFailed, status.State)
	assert.Equal(t, "E_PERMISSION", status.Error.Code)
	k.open(Options{Queries: queries, Datasets: store, Access: Access{Operator: true}})
	require.NoError(t, k.w.DeleteDataset("customer-orders"))
	k.open(Options{Queries: queries, Datasets: store, Access: alice})
	_, status = k.run("orders", input)
	require.Equal(t, StateCompleted, status.State)
	_, err = k.w.DatasetPreview(ctx, "customer-orders", 1)
	require.NoError(t, err)
	// The session that wrote it deletes it.
	require.NoError(t, k.w.DeleteDataset("customer-orders"))
}

// A dataset sink stops on an input that fails, and a store that cannot be
// listed or read is reported as it failed.
func TestDatasetStoreFailuresAreReported(t *testing.T) {
	k := newKit(t, Options{})
	in := adapter.NewIO("store", map[string][]stream.Reader{"records": {failingReader{}}}, nil)
	assert.ErrorIs(t, k.w.runDataset(ctx, &adapter.Node{ID: "store", Params: adapter.Params{"name": "customer-orders"}}, in), errStore)

	k.save("orders", orders)
	_, status := k.run("orders", RunRequest{Inputs: map[string][]json.RawMessage{"orders": rawItems(`{"customer":1}`)}})
	require.Equal(t, StateCompleted, status.State)
	dir := k.w.opts.Datasets.Dir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "customer-orders.duckdb"), []byte("not a database"), 0o600))
	_, err := k.w.DatasetPreview(ctx, "customer-orders", 10)
	assert.Error(t, err, "rows that cannot be read")
	require.NoError(t, os.RemoveAll(dir))
	require.NoError(t, os.WriteFile(dir, []byte("a file where the folder was"), 0o600))
	_, err = k.w.Datasets(ctx)
	assert.Error(t, err)
}
