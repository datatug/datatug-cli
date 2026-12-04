package endpoints

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/datatug/datatug-cli/pkg/pipedatasets"
	"github.com/datatug/datatug-cli/pkg/pipelines"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/storage/filestore"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A project the server can open a store for but does not serve is unknown;
// one whose lockfile cannot be read is refused, not served half-open.
func TestPipelinesAPI_ProjectsThatCannotBeOpened(t *testing.T) {
	api := newPipelinesAPI(t, Capabilities{})
	restore(t, &execRunProjectStoreFor, func(id string) (datatug.ProjectStore, error) {
		return filestore.NewProjectStore(id, api.dir), nil
	})
	refused(t, api.call(http.MethodGet, "/pipes?project=not-served", nil), http.StatusNotFound, "NOT_FOUND")

	mustWriteFile(t, filepath.Join(api.dir, "openflange.lock.yaml"), "dependencies: [not, a, map\n")
	response := api.call(http.MethodGet, "/pipes", nil)
	refused(t, response, http.StatusBadRequest, "INVALID_REQUEST")
	assert.Contains(t, response.Body.String(), `"code":"E_LOCK"`)
	assert.Contains(t, response.Body.String(), `"file":"openflange.lock.yaml"`)
	assert.NotContains(t, response.Body.String(), api.dir, "no folder of the host")
	require.NoError(t, os.Remove(filepath.Join(api.dir, "openflange.lock.yaml")))
	assert.Equal(t, http.StatusOK, api.call(http.MethodGet, "/pipes", nil).Code)
}

// A build without cgo keeps no pipeline datasets and says so.
func TestPipelinesAPI_DatasetsOfABuildWithoutThem(t *testing.T) {
	api := newPipelinesAPI(t, Capabilities{})
	restore(t, &pipelineDatasetsAvailable, func() bool { return false })
	list := into[pipelineDatasetsResponse](t, api.call(http.MethodGet, "/pipeline-datasets", nil), http.StatusOK)
	assert.False(t, list.Available)
	assert.Equal(t, pipedatasets.ErrRequiresCGO.Error(), list.Unavailable)
}

// Validating several pipes stops at the first that cannot be validated.
func TestPipelinesAPI_ValidatePipesStopsAtTheFirstFailure(t *testing.T) {
	api := newPipelinesAPI(t, Capabilities{})
	refused(t, api.call(http.MethodPost, "/pipes/validate?id=nope&id=lowercase", nil), http.StatusNotFound, "NOT_FOUND")
}

// A query node whose rows cannot be delivered stops reading them.
func TestServerQueryRunnerStopsWhenRowsCannotBeDelivered(t *testing.T) {
	restore(t, &pipelineRunQuery, func(context.Context, apicontract.ExecutionRequest, runQueryOptions) (apicontract.Result, error) {
		return apicontract.Result{Recordset: apicontract.Recordset{Columns: []apicontract.Column{{Name: "id"}},
			Rows: [][]apicontract.TypedValue{{apicontract.NewIntegerValue("1")}}}}, nil
	})
	stop := errors.New("the consumer is gone")
	calls := 0
	_, err := serverQueryRunner{project: "p"}.RunQuery(context.Background(), pipelines.QueryRequest{QueryID: "q", Limit: 5},
		func([]string, []map[string]any) error { calls++; return stop })
	assert.ErrorIs(t, err, stop)
	assert.Equal(t, 1, calls)
}

// A cancel answers once the run has ended, or after a bounded wait, or when the request ends.
func TestAwaitRunEnd(t *testing.T) {
	ended := make(chan struct{})
	close(ended)
	awaitRunEnd(context.Background(), ended, time.Hour)
	never := make(chan struct{})
	started := time.Now()
	awaitRunEnd(context.Background(), never, time.Millisecond)
	assert.Less(t, time.Since(started), time.Minute)
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	awaitRunEnd(gone, never, time.Hour)
}
