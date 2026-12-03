//go:build cgo

package endpoints

import (
	"errors"
	"net/http"
	"testing"

	"github.com/datatug/datatug-cli/pkg/pipedatasets"
	"github.com/datatug/datatug-cli/pkg/pipelines"
	"github.com/julienschmidt/httprouter"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Two sources meet in DuckDB: customers read from the project's SQLite
// database through the policy path, and invoices that arrive as input
// records. A second pipeline joins them with a window function.
const serverLoadPipeline = `spec: openflange.org/pipeline/v0.1
nodes:
  customers:
    pipe: builtin:datatug/query
    parameters: {query: customers/all-customers, limit: 4}
  keep-customers:
    pipe: builtin:datatug/dataset
    inputs: {records: {from: customers.outputs.records}}
    parameters: {name: customers}
  keep-orders:
    pipe: builtin:datatug/dataset
    inputs: {records: {from: inputs.orders}}
    parameters: {name: web-orders}
`

const serverRankPipeline = `spec: openflange.org/pipeline/v0.1
nodes:
  ranked:
    pipe: builtin:datatug/dataset-source
    parameters:
      datasets: [customers, web-orders]
      sql: |
        SELECT c.FirstName AS name, o.total, row_number() OVER (PARTITION BY c.CustomerId ORDER BY o.total DESC) AS rank
        FROM customers c JOIN web_orders o ON o.customer = c.CustomerId
        ORDER BY c.CustomerId, rank
  keep:
    pipe: builtin:datatug/dataset
    inputs: {records: {from: ranked.outputs.records}}
    parameters: {name: ranked-orders}
outputs:
  ranked: {from: ranked.outputs.records}
`

func TestPipelinesAPI_DatasetsJoinTwoSourcesInDuckDB(t *testing.T) {
	api := newPipelinesAPI(t, Capabilities{AllowWrites: true})
	empty := into[pipelineDatasetsResponse](t, api.call(http.MethodGet, "/pipeline-datasets", nil), http.StatusOK)
	assert.True(t, empty.Available)
	assert.Empty(t, empty.Datasets)

	api.save("load", serverLoadPipeline)
	api.save("rank", serverRankPipeline)
	orders := []any{map[string]any{"customer": 1, "total": 10.5}, map[string]any{"customer": 1, "total": 99}, map[string]any{"customer": 2, "total": 7}}
	status := api.run("load", map[string]any{"inputs": map[string]any{"orders": orders}})
	require.Equal(t, pipelines.StateCompleted, status.State, "%+v", status.Error)
	assert.Equal(t, []string{"customers", "web-orders"}, status.Datasets)

	status = api.run("rank", nil)
	require.Equal(t, pipelines.StateCompleted, status.State, "%+v", status.Error)
	ranked := into[pipelines.Preview](t, api.call(http.MethodGet, "/pipelines/rank/runs/"+status.RunID+"/preview?port=ranked", nil), http.StatusOK)
	require.Len(t, ranked.Items, 3)
	assert.JSONEq(t, `{"name":"Luís","total":99,"rank":1}`, string(ranked.Items[0]))
	assert.JSONEq(t, `{"name":"Luís","total":10.5,"rank":2}`, string(ranked.Items[1]))

	// The datasets: contents, columns and where they came from.
	list := into[pipelineDatasetsResponse](t, api.call(http.MethodGet, "/pipeline-datasets", nil), http.StatusOK)
	require.Len(t, list.Datasets, 3)
	customers := into[pipelines.Dataset](t, api.call(http.MethodGet, "/pipeline-datasets/customers", nil), http.StatusOK)
	assert.EqualValues(t, 4, customers.Rows)
	assert.Equal(t, "load", customers.PipelineID)
	assert.Equal(t, "keep-customers", customers.Node)
	assert.Equal(t, "customers", customers.Table)
	require.Len(t, customers.Sources, 1)
	assert.Equal(t, "customers/all-customers", customers.Sources[0].QueryID)
	assert.Equal(t, "chinook", customers.Sources[0].Connection)
	assert.False(t, customers.Freshness.Stale)
	assert.True(t, customers.Readable)
	require.NotNil(t, customers.WrittenBy)
	assert.Equal(t, "alice", customers.WrittenBy.Principal)
	assert.NotEmpty(t, customers.WrittenBy.Context)
	rankedSet := into[pipelines.Dataset](t, api.call(http.MethodGet, "/pipeline-datasets/ranked-orders", nil), http.StatusOK)
	assert.Equal(t, "rank", rankedSet.PipelineID)
	assert.Equal(t, "ranked_orders", rankedSet.Table)

	rows := into[pipelines.DatasetPreview](t, api.call(http.MethodGet, "/pipeline-datasets/customers/rows?limit=2", nil), http.StatusOK)
	assert.Len(t, rows.Items, 2)
	assert.True(t, rows.Truncated)
	assert.EqualValues(t, 4, rows.Rows)
	assert.Contains(t, string(rows.Items[0]), `"Email"`)
	refused(t, api.call(http.MethodGet, "/pipeline-datasets/customers/rows?limit=x", nil), http.StatusBadRequest, "INVALID_REQUEST")
	refused(t, api.call(http.MethodGet, "/pipeline-datasets/nope", nil), http.StatusNotFound, "NOT_FOUND")
	refused(t, api.call(http.MethodGet, "/pipeline-datasets/nope/rows", nil), http.StatusNotFound, "NOT_FOUND")

	// An agent sees that a dataset exists, never its rows.
	api.agent = true
	refused(t, api.call(http.MethodGet, "/pipeline-datasets/customers/rows", nil), http.StatusForbidden, "FIELD_PROTECTION_RAW_REFUSED")
	assert.Equal(t, http.StatusOK, api.call(http.MethodGet, "/pipeline-datasets/customers", nil).Code)
	api.agent = false

	// The pipeline changes: stale, then refreshed by running it again.
	api.save("rank", serverRankPipeline+"  again: {from: ranked.outputs.records}\n")
	rankedSet = into[pipelines.Dataset](t, api.call(http.MethodGet, "/pipeline-datasets/ranked-orders", nil), http.StatusOK)
	assert.True(t, rankedSet.Freshness.Stale)
	assert.Equal(t, pipedatasets.StalePipelineChanged, rankedSet.Freshness.Reason)
	refresh := api.call(http.MethodPost, "/pipeline-datasets/ranked-orders/refresh", api.runBody(nil))
	refreshed := into[pipelines.RunStatus](t, refresh, http.StatusAccepted)
	assert.Equal(t, "/datatug/pipelines/rank/runs/"+refreshed.RunID, refresh.Header().Get("Location"))
	require.Equal(t, pipelines.StateCompleted, api.finish(refreshed).State)
	rankedSet = into[pipelines.Dataset](t, api.call(http.MethodGet, "/pipeline-datasets/ranked-orders", nil), http.StatusOK)
	assert.False(t, rankedSet.Freshness.Stale)
	refused(t, api.call(http.MethodPost, "/pipeline-datasets/nope/refresh", api.runBody(nil)), http.StatusNotFound, "NOT_FOUND")
	refused(t, api.call(http.MethodPost, "/pipeline-datasets/customers/refresh", map[string]any{}), http.StatusBadRequest, "MISSING_PARAMETER")

	// Deleting a dataset changes the project's data: --allow-writes, never an agent.
	writable := api.router
	api.router = httprouter.New()
	registerRoutes("", api.router, nil, false, Capabilities{})
	refused(t, api.call(http.MethodDelete, "/pipeline-datasets/web-orders", nil), http.StatusForbidden, "ACCESS_DENIED")
	api.router = writable
	api.agent = true
	refused(t, api.call(http.MethodDelete, "/pipeline-datasets/web-orders", nil), http.StatusForbidden, "ACCESS_DENIED")
	api.agent = false
	into[pipelineChangeResponse](t, api.call(http.MethodDelete, "/pipeline-datasets/web-orders", nil), http.StatusOK)
	refused(t, api.call(http.MethodDelete, "/pipeline-datasets/web-orders", nil), http.StatusNotFound, "NOT_FOUND")

	// Another principal under other rules: the dataset is listed with its
	// writer, and its rows stay with the session that was allowed to read them.
	api.scope = configureSemanticSession(t, api.dir, api.project, "bob", []string{"support"})
	denied := refused(t, api.call(http.MethodGet, "/pipeline-datasets/customers/rows", nil), http.StatusForbidden, "ACCESS_DENIED")
	assert.Contains(t, denied.Error.Message, "written under another principal or other policies")
	foreign := into[pipelines.Dataset](t, api.call(http.MethodGet, "/pipeline-datasets/customers", nil), http.StatusOK)
	assert.False(t, foreign.Readable)
	assert.NotEmpty(t, foreign.Unreadable)
	assert.Nil(t, foreign.WrittenBy, "who wrote it is not shown")
	assert.Zero(t, foreign.Rows)
	assert.Empty(t, foreign.Columns)
	refused(t, api.call(http.MethodDelete, "/pipeline-datasets/customers", nil), http.StatusForbidden, "ACCESS_DENIED")
	refused(t, api.call(http.MethodPost, "/pipeline-datasets/customers/refresh", api.runBody(nil)), http.StatusForbidden, "ACCESS_DENIED")
	status = api.run("rank", nil)
	require.Equal(t, pipelines.StateFailed, status.State)
	assert.Equal(t, "E_PERMISSION", status.Error.Code)
	// It neither reads alice's datasets nor writes over hers: whichever
	// node is refused first fails the run.
	assert.Contains(t, []string{"ranked", "keep"}, status.Error.Node)
	api.scope = configureSemanticSession(t, api.dir, api.project, "alice", []string{"admin"})
	assert.Equal(t, http.StatusOK, api.call(http.MethodGet, "/pipeline-datasets/customers/rows", nil).Code, "the same principal and policies, in a new session")

	// A store that cannot be opened: listed as unavailable, with no path.
	restore(t, &pipelineDatasetsStoreFor, func(string, string) (*pipedatasets.Store, error) {
		return nil, errors.New("/secret/place is not private")
	})
	gone := into[pipelineDatasetsResponse](t, api.call(http.MethodGet, "/pipeline-datasets", nil), http.StatusOK)
	assert.False(t, gone.Available)
	assert.NotEmpty(t, gone.Unavailable)
	assert.NotContains(t, gone.Unavailable, "/secret/place")
	sink := into[pipelines.PipeContract](t, api.call(http.MethodGet, "/pipes/contract?ref=builtin:datatug/dataset", nil), http.StatusOK)
	assert.False(t, sink.Supported)
	assert.NotContains(t, sink.Unsupported, "/secret/place")
	unsupported := api.call(http.MethodGet, "/pipeline-datasets/customers", nil)
	assert.Equal(t, http.StatusBadRequest, unsupported.Code, unsupported.Body.String())
}
